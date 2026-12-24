package agent

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/good-yellow-bee/blazelog/internal/models"
	"github.com/good-yellow-bee/blazelog/internal/position"
)

const originStart = "[2026-01-02T03:04:05.000000+00:00] main.CRITICAL: "

func frames(n int) string {
	return strings.Repeat("#1 /srv/vendor/magento/framework/Interception/Interceptor.php(58): deep()\n", n)
}

// magentoEntry is written as Magento writes it: the exception as text with its whole trace,
// then the context with the outer exception, its trace and the previous one.
func magentoEntry(n int) string {
	return originStart + "RuntimeException: outer in /srv/outer.php:12\nStack trace:\n" + frames(n) +
		`#2 {main} {"exception":"[object] (Vendor\\Module\\Outer(code: 0): outer at /srv/outer.php:12)` + "\n[stacktrace]\n" +
		frames(n) + "\n[previous exception] [object] (Vendor\\\\Inner(code: 0): inner at /srv/inner.php:34)\n[stacktrace]\n" +
		frames(n) + `","report_id":"abc"} []` + "\n"
}

func wantOrigin(t *testing.T, e *models.LogEntry, class string, file, line any) {
	t.Helper()
	for name, want := range map[string]any{"exception_class": class, "exception_file": file, "exception_line": line} {
		if got := e.Fields[name]; got != want {
			t.Errorf("%s = %v, want %v", name, got, want)
		}
	}
}

func TestCutEntryKeepsTheOuterException(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("x", 70*1024)
	header := `{"exception":"[object] (Boom(code: 0): `
	for name, test := range map[string]struct {
		content string
		class   string
		file    any
		line    any
	}{
		"long trace and a chain": {magentoEntry(3000), `Vendor\Module\Outer`, "/srv/outer.php", 12},
		"far over the limit":     {magentoEntry(40000), `Vendor\Module\Outer`, "/srv/outer.php", 12},
		"no trace in the context": {originStart + "one\n" + frames(1000) + header + `one at /srv/a.php:5)"} []` + "\n",
			"Boom", "/srv/a.php", 5},
		"a message of several lines that names another place": {originStart + frames(1000) + header +
			"failed at /srv/no.php:1)\nand then at /srv/a.php:5)\n[stacktrace]\n#0 {main}\n\"} []\n", "Boom", "/srv/a.php", 5},
		"previous exception of Monolog 1": {originStart + frames(1000) + header +
			`one at /srv/a.php:5, Inner(code: 0): x at /srv/b.php:6)"} []` + "\n", "Boom", "/srv/a.php", 5},
		"at in the message": {originStart + frames(1000) + header +
			`error at line 1, query was: x at /srv/a.php:5)"} []` + "\n", "Boom", "/srv/a.php", 5},
		"the exception has no end": {originStart + frames(1000) + header +
			"failed\nat /srv/no.php:1)\nand more at /srv/no.php:2)\n", "Boom", nil, nil},
		"the end of the line is left out": {originStart + frames(1000) + header + "at /srv/no.php:1)\n" + long +
			" at /srv/a.php:5)\n[stacktrace]\n#0 {main}\n\"} []\n", "Boom", nil, nil},
	} {
		entries, _ := collect(t, "magento", test.content+originStart+"next\n")
		if len(entries) != 2 {
			t.Fatalf("%s: %d entries", name, len(entries))
		}
		e := entries[0]
		if len(e.Message) > MaxEntryBytes || len(e.Raw) > MaxEntryBytes || !strings.Contains(e.Raw, "[cut by blazelog:") {
			t.Errorf("%s: message %d bytes, raw %d bytes", name, len(e.Message), len(e.Raw))
		}
		t.Run(name, func(t *testing.T) { wantOrigin(t, e, test.class, test.file, test.line) })
	}
}

func TestPlaceOfACutEntryIsMasked(t *testing.T) {
	t.Parallel()
	entries, _ := collect(t, "magento", originStart+frames(1000)+
		`{"exception":"[object] (Boom(code: 0): x at /srv/jan.kowalski@example.com/a.php:5)"} []`+"\n")
	if len(entries) != 1 {
		t.Fatalf("%d entries", len(entries))
	}
	if file, _ := entries[0].Fields["exception_file"].(string); file == "" || strings.Contains(file, "kowalski") {
		t.Errorf("exception_file = %q", file)
	}
}

func TestRestartInTheMiddleOfALongEntry(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "x.log")
	entry := magentoEntry(3000)
	half := strings.Index(entry, `{"exception"`) + 100
	if err := os.WriteFile(path, []byte(originStart+"before\n"+entry[:half]), 0o600); err != nil {
		t.Fatal(err)
	}
	start := func() *Collector {
		store, err := position.Open(filepath.Join(dir, "positions.json"))
		if err != nil {
			t.Fatal(err)
		}
		c, err := NewCollector(&SourceConfig{Name: "shop", Type: "magento", Path: path, Follow: true,
			StartAt: StartAtBeginning}, nil, store)
		if err != nil {
			t.Fatal(err)
		}
		if err := c.Start(context.Background()); err != nil {
			t.Fatal(err)
		}
		return c
	}

	// The first run stops after the entry before the long one, whose start it has read.
	first := start()
	select {
	case e := <-first.Entries():
		store, err := position.Open(filepath.Join(dir, "positions.json"))
		if err != nil {
			t.Fatal(err)
		}
		if err := store.Commit(*e.Position); err != nil {
			t.Fatal(err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("no first entry")
	}
	first.Stop()
	for e := range first.Entries() {
		t.Fatalf("an entry before its end: %.80s", e.Raw)
	}

	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteString(entry[half:] + originStart + "next\n"); err != nil {
		t.Fatal(err)
	}
	second := start()
	defer second.Stop()
	var got []*models.LogEntry
	for len(got) < 2 {
		select {
		case e := <-second.Entries():
			got = append(got, e)
		case <-time.After(10 * time.Second):
			t.Fatalf("%d entries", len(got))
		}
	}
	wantOrigin(t, got[0], `Vendor\Module\Outer`, "/srv/outer.php", 12)
	if got[1].Message != "next" {
		t.Errorf("message %q", got[1].Message)
	}
}
