package agent

import (
	"fmt"
	"strings"
	"testing"

	"github.com/good-yellow-bee/blazelog/internal/models"
	"github.com/good-yellow-bee/blazelog/internal/parser"
	"github.com/good-yellow-bee/blazelog/internal/privacy"
	"github.com/good-yellow-bee/blazelog/internal/tailer"
)

// joinAll feeds the lines to a joiner and returns the entries.
func joinAll(t *testing.T, p parser.Parser, lines ...tailer.Line) []joined {
	t.Helper()
	j := newJoiner(p, privacy.Default())
	var done []joined
	for _, line := range lines {
		done = append(done, j.add(&line)...)
	}
	return append(done, j.closeAll()...)
}

func rawOf(done []joined) string {
	var raw []string
	for _, d := range done {
		raw = append(raw, d.entry.Raw)
	}
	return strings.Join(raw, " | ")
}

func part(text string) tailer.Line { return tailer.Line{Text: text, Partial: true} }
func line(text string) tailer.Line { return tailer.Line{Text: text} }

func TestASecretCutByAPauseStaysHidden(t *testing.T) {
	nginx, ok := parser.New("nginx", parser.DefaultParserOptions())
	if !ok {
		t.Fatal("no parser")
	}
	for name, lines := range map[string][]tailer.Line{
		"key before the pause":   {part("login password="), line("quartz-owl done")},
		"pause inside the value": {part("login password=qua"), line("rtz-owl done")},
		"two pauses":             {part("login pass"), part("word="), line("quartz-owl done")},
		"only the value":         {part("login password=qua"), line("rtz-owl")},
	} {
		if got := rawOf(joinAll(t, nginx, lines...)); strings.Contains(got, "owl") || strings.Contains(got, "rtz") {
			t.Errorf("%s: %q", name, got)
		}
	}
	for name, lines := range map[string][]tailer.Line{
		"nothing crosses":      {part("GET /ind"), line("ex.php done")},
		"after a whole line":   {part("login password="), line(""), line("quartz-owl done")},
		"after an empty value": {line("login password="), line("quartz-owl done")},
	} {
		done := joinAll(t, nginx, lines...)
		if last := done[len(done)-1].entry.Raw; last != lines[len(lines)-1].Text {
			t.Errorf("%s: %q", name, last)
		}
	}
}

// What a format of the user finds by its place, a value over the next lines, and how
// lines are joined stay as without the pause.
func TestAPauseTakesNothingFromTheRestOfAnEntry(t *testing.T) {
	custom, err := parser.NewCustomParser(&parser.CustomParserConfig{Name: "own", Pattern: `^(?P<x>[\w-]+) login (?P<remote_user>\w+)$`},
		&parser.Options{IncludeRaw: true})
	if err != nil {
		t.Fatal(err)
	}
	got := rawOf(joinAll(t, custom, part("password=qua"), line("rtz-owl login jsmith")))
	if strings.Contains(got, "jsmith") || strings.Contains(got, "rtz") {
		t.Errorf("custom: %q", got)
	}

	part3, err := parser.NewCustomParser(&parser.CustomParserConfig{Name: "own", MessageField: "msg",
		Pattern: `^(?P<msg>\w{3})\w+ done$`}, &parser.Options{IncludeRaw: true})
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range joinAll(t, part3, part("password=qua"), line("rtzowl done")) {
		if strings.Contains(d.entry.Message, "rtz") {
			t.Errorf("part of a word: %q", d.entry.Message)
		}
	}

	const head = "[2026-12-26T10:00:00.000000+00:00] main.ERROR: boom [] []"
	magento, ok := parser.New("magento", parser.DefaultParserOptions())
	if !ok {
		t.Fatal("no parser")
	}
	got = rawOf(joinAll(t, magento, line(head), part("token=ab"), line(`cd password="quartz`), line(`owlfeather lamp"`)))
	if strings.Contains(got, "owlfeather") || strings.Contains(got, "quartz") {
		t.Errorf("value over lines: %q", got)
	}

	auto, ok := parser.New("auto", parser.DefaultParserOptions())
	if !ok {
		t.Fatal("no parser")
	}
	done := joinAll(t, auto, part("x password="), line(head), line("Stack trace:"), line("#0 a.php(1)"), line("#1 {main}"))
	if len(done) != 2 {
		t.Errorf("%d entries: %q", len(done), rawOf(done))
	}
}

func TestWhatCrossesIsHiddenInNestedValuesAndWithinTheLimit(t *testing.T) {
	entry := &models.LogEntry{Raw: strings.Repeat("x ", MaxEntryBytes/2), Fields: map[string]any{
		"meta": map[string]any{"list": []any{"quartz-owl done"}},
	}}
	if !hideCrossed(entry, []string{"x "}, 0) || len(entry.Raw) > MaxEntryBytes {
		t.Errorf("raw has %d bytes", len(entry.Raw))
	}
	hideCrossed(entry, []string{"quartz-owl"}, 0)
	got := entry.Fields["meta"].(map[string]any)["list"].([]any)[0]
	if got != "[secret] done" {
		t.Errorf("nested value %q", got)
	}
}

func TestAutoHidesACrossedEntryInEveryForm(t *testing.T) {
	auto, ok := parser.New("auto", parser.DefaultParserOptions())
	if !ok {
		t.Fatal("no parser")
	}
	for name, rest := range map[string]string{
		"decoded json":   `{"message":"qu\u0061rtz","context":{"pin":918273},"level_name":"ERROR","datetime":"2026-12-26T10:00:00+00:00","channel":"app"}`,
		"over the limit": strings.Repeat("q", MaxEntryBytes+1),
	} {
		done := joinAll(t, auto, part("login password="), line(rest))
		if len(done) == 0 {
			t.Fatalf("%s: no entry", name)
		}
		last := done[len(done)-1].entry
		got := fmt.Sprint(last.Raw, last.Message, last.Fields)
		for _, hidden := range []string{"quartz", "918273", "qqqq"} {
			if strings.Contains(got, hidden) {
				t.Errorf("%s: %q is left", name, hidden)
			}
		}
	}
}

func TestContinuationLimits(t *testing.T) {
	const record = `{"message":"qu\u0061rtz","context":{"pin":918273},"level_name":"ERROR","datetime":"2026-12-26T10:00:00+00:00","channel":"app"}`
	for _, tc := range []struct{ format, first, rest string }{
		{"nginx", "password=" + strings.Repeat("x", halfBytes+1), "quartz done"},
		{"nginx", "password=", strings.Repeat("q", MaxEntryBytes+1)},
		{"magento", "password=", record},
		{"prestashop", "password=", record},
		{"shopware", "password=", record},
		{"woocommerce", "password=\"", `2026-12-26T10:00:00Z ERROR quartz CONTEXT: {"pin":918273}`},
	} {
		t.Run(tc.format, func(t *testing.T) {
			p, ok := parser.New(tc.format, parser.DefaultParserOptions())
			if !ok {
				t.Fatal("no parser")
			}
			done := joinAll(t, p, part(tc.first), line(tc.rest))
			if len(done) != 2 {
				t.Fatalf("got %d entries", len(done))
			}
			last := done[1].entry
			got := fmt.Sprint(last.Raw, last.Message, last.Fields)
			for _, word := range []string{"quartz", "918273", "qqqq"} {
				if strings.Contains(got, word) {
					t.Errorf("unexpected %q", word)
				}
			}
		})
	}
}

func TestPartialLineLifetime(t *testing.T) {
	p, ok := parser.New("nginx", parser.DefaultParserOptions())
	if !ok {
		t.Fatal("no parser")
	}
	j := newJoiner(p, privacy.Default())
	for i := range 256 {
		first := part("password=")
		first.Position.File.Inode = uint64(i)
		j.add(&first)
		quiet := tailer.Line{Quiet: true, Position: first.Position}
		j.add(&quiet)
		if len(j.half) != 1 {
			t.Fatal("lost partial line on quiet")
		}
		quiet.Retired = true
		j.add(&quiet)
		if len(j.half) != 0 {
			t.Fatal("kept retired line")
		}
	}
	for _, l := range []tailer.Line{{Text: "quartz", Continued: true, Partial: true}, line("owl")} {
		if got := rawOf(j.add(&l)); got != privacy.Secret {
			t.Fatalf("continued: %q", got)
		}
	}
	next := line("ordinary")
	if got := rawOf(j.add(&next)); got != next.Text {
		t.Fatalf("next: %q", got)
	}
}
