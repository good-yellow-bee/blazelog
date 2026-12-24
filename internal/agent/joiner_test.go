package agent

import (
	"bytes"
	"context"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/good-yellow-bee/blazelog/internal/agent/buffer"
	"github.com/good-yellow-bee/blazelog/internal/models"
	"github.com/good-yellow-bee/blazelog/internal/parser"
	"github.com/good-yellow-bee/blazelog/internal/privacy"
)

const testTrace = "Stack trace:\n#0 /app/a.php(12): foo()\n\n#1 {main}"

// collect reads a file with the given content once and returns its entries.
func collect(t *testing.T, logType, content string) ([]*models.LogEntry, *Collector) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "x.log")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := NewCollector(&SourceConfig{Name: "shop", Type: logType, Path: path}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer c.Stop()
	var entries []*models.LogEntry
	for e := range c.Entries() {
		entries = append(entries, e)
	}
	return entries, c
}

// The registry is not safe for writes while other tests read it.
func init() {
	custom, err := parser.NewCustomParser(&parser.CustomParserConfig{
		Name: "joiner-custom", Pattern: `^(?P<timestamp>\S+) (?P<level>\w+) (?P<message>.*)$`,
		StartPattern: `^\d{4}-`, LevelField: "level", MessageField: "message",
	}, nil)
	if err != nil {
		panic(err)
	}
	parser.Register(custom)
}

func TestTraceBelongsToItsEntry(t *testing.T) {
	t.Parallel()
	for logType, start := range map[string]string{
		"magento":       "[2026-01-02T03:04:05.000000+00:00] main.CRITICAL: ",
		"prestashop":    "[2026-01-02 03:04:05] request.CRITICAL: ",
		"wordpress":     "[02-Jan-2026 03:04:05 UTC] PHP Fatal error:  ",
		"joiner-custom": "2026-01-02T03:04:05Z ERROR ",
	} {
		t.Run(logType, func(t *testing.T) {
			entries, c := collect(t, logType, start+"first\n"+testTrace+"\n"+start+"second\n"+start+"third\n"+testTrace)
			if len(entries) != 3 {
				t.Fatalf("got %d entries, want 3", len(entries))
			}
			for i, want := range []struct{ message, trace string }{{"first", testTrace}, {"second", ""}, {"third", testTrace}} {
				e := entries[i]
				if !strings.HasSuffix(e.Message, want.message) {
					t.Errorf("entry %d: message %q", i, e.Message)
				}
				if got := e.GetFieldString("stack_trace"); got != want.trace {
					t.Errorf("entry %d: trace %q", i, got)
				}
			}
			if p := c.Problems(); p != "" {
				t.Errorf("problems: %s", p)
			}
		})
	}
}

func TestLinesNotUnderstoodAreKept(t *testing.T) {
	t.Parallel()
	entries, c := collect(t, "nginx", "what is this\n\nzam\xf3wienie\n")
	if len(entries) != 2 {
		t.Fatalf("got %d entries, want 2", len(entries))
	}
	for i, want := range []string{"what is this", "zam\uFFFDwienie"} {
		e := entries[i]
		if e.Level != models.LevelUnknown || e.Type != models.LogTypeNginx || e.Raw != want || e.Message != want || e.Timestamp.IsZero() {
			t.Errorf("entry %d: %+v", i, e)
		}
	}
	if p := c.Problems(); !strings.HasPrefix(p, "shop: 2 entries not understood") {
		t.Errorf("Problems() = %q", p)
	}

	buf, err := buffer.NewDiskBuffer(buffer.Config{Dir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer buf.Close()
	a := &Agent{collectors: []*Collector{c}, lanes: []*lane{{buffer: buf}}}
	if status := a.buildStatus(); len(status.Errors) != 1 || status.Errors[0] != c.Problems() {
		t.Errorf("status errors: %v", status.Errors)
	}
}

func TestEntryThatStartsWellButIsNotUnderstoodKeepsItsTrace(t *testing.T) {
	t.Parallel()
	entries, _ := collect(t, "magento", "[2026-01-02T03:04:05+00:00] no level\n"+testTrace+"\n")
	if len(entries) != 1 {
		t.Fatalf("got %d entries, want 1", len(entries))
	}
	e := entries[0]
	if e.Level != models.LevelUnknown || e.GetFieldString("stack_trace") != testTrace || !strings.HasSuffix(e.Raw, testTrace) {
		t.Errorf("got %+v", e)
	}
}

func TestLongTextIsCutAtACharacter(t *testing.T) {
	t.Parallel()
	start := "[2026-01-02T03:04:05+00:00] main.ERROR: "
	long := strings.Repeat("ż", 5<<20)
	frame := "#1 /app/ż.php\n"
	entries, _ := collect(t, "magento", start+long+"\n"+start+"traced\n"+strings.Repeat(frame, 10000)+start+"short\n")
	if len(entries) != 3 {
		t.Fatalf("got %d entries, want 3", len(entries))
	}
	for i, text := range []string{entries[0].Message, entries[1].GetFieldString("stack_trace")} {
		raw := entries[i].Raw
		if len(raw) > MaxEntryBytes || len(raw) < MaxEntryBytes-100 || !utf8.ValidString(raw) || strings.Contains(raw, "\uFFFD") {
			t.Errorf("entry %d: raw has %d bytes, valid %v", i, len(raw), utf8.ValidString(raw))
		}
		if !strings.HasSuffix(text, "bytes left out]") || !strings.HasSuffix(raw, "bytes left out]") {
			t.Errorf("entry %d: no mark on the cut text", i)
		}
	}
	if entries[1].Message != "traced" || entries[2].Message != "short" {
		t.Errorf("neighbors harmed: %q, %q", entries[1].Message, entries[2].Message)
	}
}

func TestLastEntryArrivesWhileFollowing(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	c, err := NewCollector(&SourceConfig{Name: "shop", Type: "magento", Path: filepath.Join(dir, "*.log"), Follow: true}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer c.Stop()

	// Two files are written in turns: their traces must not mix.
	files := map[string]*os.File{}
	for _, name := range []string{"a", "b"} {
		f, err := os.Create(filepath.Join(dir, name+".log"))
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		files[name] = f
	}
	for _, line := range []string{"[2026-01-02T03:04:05+00:00] main.ERROR: from %", "#0 % one", "#1 % two"} {
		for name, f := range files {
			if _, err := f.WriteString(strings.ReplaceAll(line, "%", name) + "\n"); err != nil {
				t.Fatal(err)
			}
		}
		time.Sleep(300 * time.Millisecond)
	}
	for range files {
		select {
		case e := <-c.Entries():
			name := strings.TrimPrefix(e.Message, "from ")
			if want := "#0 " + name + " one\n#1 " + name + " two"; files[name] == nil || e.GetFieldString("stack_trace") != want {
				t.Errorf("entry %q has trace %q", e.Message, e.GetFieldString("stack_trace"))
			}
		case <-time.After(5 * time.Second):
			t.Fatal("the last entry did not arrive")
		}
	}
}

func TestSourceLocationAppliesToTimesWithoutZone(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "error.log")
	if err := os.WriteFile(path, []byte("2026/12/22 20:50:04 [error] 24#24: *1 boom\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := NewCollector(&SourceConfig{Name: "web", Type: "nginx-error", Path: path, Location: time.FixedZone("", 3600)}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer c.Stop()
	want := time.Date(2026, 12, 22, 19, 50, 4, 0, time.UTC)
	if e := <-c.Entries(); e == nil || !e.Timestamp.Equal(want) {
		t.Errorf("got %v, want time %v", e, want)
	}
}

func TestAccessLogSignInNameIsMasked(t *testing.T) {
	const tail = ` [23/Dec/2026:10:00:00 +0100] "GET /jsmith HTTP/1.1" 200 5 "-" "curl"`
	for name, line := range map[string]string{
		"nginx":   "203.0.113.7 - jsmith" + tail,
		"apache":  "203.0.113.7 ident1 jsmith" + tail,
		"php-fpm": `203.0.113.7 - jsmith 23/Dec/2026:10:00:00 +0100 "GET /jsmith" 200`,
	} {
		entry := models.NewLogEntry()
		entry.Raw, entry.Message = line, line
		entry.SetField("remote_user", "jsmith")
		maskEntry(privacy.Default(), entry, 0)
		if entry.Fields["remote_user"] != privacy.Name || entry.Message != entry.Raw ||
			!strings.Contains(entry.Raw, " [name] ") || !strings.Contains(entry.Raw, "GET /jsmith") {
			t.Errorf("%s: %v, %q, %q", name, entry.Fields, entry.Raw, entry.Message)
		}
	}
}

func TestSignInNameIsMaskedInAccessLinesTheParserRejects(t *testing.T) {
	const when = "23/Dec/2026:10:00:00 +0100"
	for typ, line := range map[string]string{
		"nginx":  "203.0.113.7 - jsmith [" + when + `] shop.example.com "GET / HTTP/1.1" 200 5`,
		"apache": "shop.example.com 203.0.113.7 - jsmith [" + when + `] "GET / HTTP/1.1" 200 5 1234`,
		"php":    "203.0.113.7 - jan jsmith " + when + ` "GET /index.php" 200`,
		"auto":   "203.0.113.7 - jsmith [" + when + `] "GET / HTTP/1.1`,
	} {
		entries := collectWithConfig(t, SourceConfig{Name: "web", Type: typ}, line+"\n")
		if len(entries) != 1 || strings.Contains(entries[0].Raw+entries[0].Message, "jsmith") {
			t.Errorf("%s: %+v", typ, entries)
		}
	}
	for typ, line := range map[string]string{
		"nginx": "203.0.113.7 - jsmith [" + when + `] "GET / HTTP/1.1" 200 5 "-" "curl"`,
		"php":   "203.0.113.7 - jsmith " + when + ` "GET /index.php" 200`,
	} {
		entries := collectWithConfig(t, SourceConfig{Name: "web", Type: typ}, line+"\n")
		if len(entries) != 1 || entries[0].Fields["remote_user"] != privacy.Name || strings.Contains(entries[0].Raw+entries[0].Message, "jsmith") {
			t.Errorf("%s: %+v", typ, entries)
		}
	}
}

func TestSignInNameIsMaskedInTheTextOfACustomFormat(t *testing.T) {
	for name, test := range map[string]struct {
		cfg                 parser.CustomParserConfig
		line, want, message string
	}{
		"regex": {
			parser.CustomParserConfig{Pattern: `^user=(?P<remote_user>\S+) (?P<msg>.*)$`, MessageField: "msg"},
			"user=jsmith opened /home", "user=[name] opened /home", "opened /home",
		},
		"message holds the name": {
			parser.CustomParserConfig{Pattern: `^(?P<msg>as (?P<remote_user>\S+): .*)$`, MessageField: "msg"},
			"as jsmith: saved", "as [name]: saved", "as [name]: saved",
		},
		"nobody signed in": {
			parser.CustomParserConfig{Pattern: `^user=(?P<remote_user>\S+) .*$`},
			"user=- opened /home", "user=- opened /home", "",
		},
		"nested json": {
			parser.CustomParserConfig{JSONMode: true},
			`{"ctx":{"remote_user":"jsmith"}}`, `{"ctx":{"remote_user":"[name]"}}`, "",
		},
		"json over several lines": {
			parser.CustomParserConfig{JSONMode: true},
			"{\n\"remote_user\": \"jsmith\"\n}", "{\n\"remote_user\": \"[name]\"\n}", "{",
		},
		"json": {
			parser.CustomParserConfig{JSONMode: true, MessageField: "msg"},
			`{"remote_user" : "j\"smith","msg":"saved"}`, `{"remote_user" : "[name]","msg":"saved"}`, "saved",
		},
		"several lines": {
			parser.CustomParserConfig{Pattern: `^user=(?P<remote_user>\S+) (?P<msg>.*)$`, MessageField: "msg"},
			"user=jsmith failed\n  at save()", "user=[name] failed\n  at save()", "failed",
		},
		"time that cannot be read": {
			parser.CustomParserConfig{Pattern: `^(?P<timestamp>\S+) user=(?P<remote_user>\S+) .*$`},
			"yesterday user=jsmith saved", "yesterday user=[name] saved", "yesterday user=[name] saved",
		},
		"rejected line with a trace": {
			parser.CustomParserConfig{Pattern: `^(?P<timestamp>\S+) user=(?P<remote_user>\S+) .*$`},
			"yesterday user=jsmith saved\n  at save()", "yesterday user=[name] saved\n  at save()", "yesterday user=[name] saved",
		},
		"number in json": {
			parser.CustomParserConfig{JSONMode: true, MessageField: "msg"},
			`{"remote_user":900142,"msg":"saved"}`, `{"remote_user":"[name]","msg":"saved"}`, "saved",
		},
	} {
		test.cfg.Name = "own"
		p, err := parser.NewCustomParser(&test.cfg, &parser.Options{IncludeRaw: true})
		if err != nil {
			t.Fatal(err)
		}
		e := newJoiner(p, privacy.Default()).entry(&openEntry{lines: []string{test.line}}).entry
		if strings.Contains(fmt.Sprint(e.Fields), "smith") || strings.Contains(fmt.Sprint(e.Fields), "900142") {
			t.Errorf("%s: fields = %v", name, e.Fields)
		}
		if e.Raw != test.want {
			t.Errorf("%s: raw = %q, want %q", name, e.Raw, test.want)
		}
		if e.Message != test.message {
			t.Errorf("%s: message = %q, want %q", name, e.Message, test.message)
		}
	}
}

func TestSignInNameOfACustomFormatIsMaskedWithAutoDetection(t *testing.T) {
	configs := []parser.CustomParserConfig{
		{Name: "own-auto-json", JSONMode: true}, // claims every line that starts with "{"
		{Name: "own-auto", Pattern: `^\{app\} login=(?P<remote_user>\S+) done$`},
	}
	if err := parser.RegisterCustomParsers(parser.DefaultRegistry, configs); err != nil {
		t.Fatal(err)
	}
	p, ok := parser.New("auto", parser.DefaultParserOptions())
	if !ok {
		t.Fatal("no auto parser")
	}
	e := newJoiner(p, privacy.Default()).entry(&openEntry{lines: []string{"{app} login=jsmith done"}}).entry
	if e.Raw != "{app} login=[name] done" {
		t.Errorf("raw = %q", e.Raw)
	}
}

// The format that reads a line masks it, also when one before it rejects its time.
func TestSignInNameIsMaskedByTheFormatThatReadsTheLine(t *testing.T) {
	configs := []parser.CustomParserConfig{
		{Name: "own-iso", Pattern: `^(?P<timestamp>\S+) op=(?P<remote_user>\S+) .*$`},
		{Name: "own-dotted", Pattern: `^(?P<timestamp>\S+) (?P<text>op=(?P<remote_user>\S+) .*)$`, TimestampFormat: "02.01.2006", MessageField: "text"},
	}
	if err := parser.RegisterCustomParsers(parser.DefaultRegistry, configs); err != nil {
		t.Fatal(err)
	}
	p, ok := parser.New("auto", parser.DefaultParserOptions())
	if !ok {
		t.Fatal("no auto parser")
	}
	for trace, lines := range map[string][]string{
		"":            {"24.12.2026 op=jsmith saved"},
		"  at save()": {"24.12.2026 op=jsmith saved", "  at save()"},
	} {
		got := newJoiner(p, privacy.Default()).entry(&openEntry{lines: lines})
		e, raw := got.entry, "24.12.2026 op=[name] saved"
		if trace != "" {
			raw += "\n" + trace
		}
		if got.unparsed || e.Raw != raw || e.Message != "op=[name] saved" || strings.Contains(fmt.Sprint(e.Fields), "smith") {
			t.Errorf("unparsed %v, raw = %q, message = %q, fields = %v", got.unparsed, e.Raw, e.Message, e.Fields)
		}
	}
}

func TestWrongTimestampFormatIsNamedOnce(t *testing.T) {
	var logged bytes.Buffer
	log.SetOutput(&logged)
	defer log.SetOutput(os.Stderr)

	for _, typ := range []string{"joiner-custom", "auto"} {
		for name, content := range map[string]string{
			"lines":   "yesterday ERROR hidden\nyesterday ERROR hidden\n",
			"a trace": "2026-13-45 ERROR hidden\n  at hidden()\n",
		} {
			logged.Reset()
			collect(t, typ, content)
			out := logged.String()
			if strings.Count(out, `source shop: invalid log format: parser "joiner-custom": the time of a line does not fit timestamp_format`) != 1 ||
				strings.Contains(out, "hidden") {
				t.Errorf("%s, %s: %s", typ, name, out)
			}
		}
	}
}
