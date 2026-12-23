package main

import (
	"maps"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/good-yellow-bee/blazelog/internal/parser"
	"github.com/good-yellow-bee/blazelog/test/bench/ledger"
)

// Every platform folder must load and name types the agent knows.
func TestPlatforms(t *testing.T) {
	files, err := filepath.Glob("*/platform.yaml")
	if err != nil || len(files) == 0 {
		t.Fatalf("no platforms: %v", err)
	}
	for _, file := range files {
		p, err := loadPlatform(filepath.Dir(file))
		if err != nil {
			t.Errorf("%s: %v", file, err)
			continue
		}
		for name, src := range p.Sources {
			if _, ok := parser.New(src.Type, nil); !ok {
				t.Errorf("%s: source %s has the unknown type %s", file, name, src.Type)
			}
		}
		for to, name := range p.Outputs {
			if p.Sources[name] == nil {
				t.Errorf("%s: output %q names the unknown source %s", file, to, name)
			}
		}
		if _, err := os.Stat(filepath.Join(p.dir, "compose.yml")); err != nil {
			t.Error(err)
		}
	}
}

func testPlatform(t *testing.T) *platform {
	t.Helper()
	p, err := loadPlatform("woocommerce")
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestLevels(t *testing.T) {
	p := testPlatform(t)
	for _, tt := range []struct {
		kind, to string
		want     map[string]string
	}{
		{"exception", "", map[string]string{"debug": "fatal", "woocommerce": "fatal"}},
		{"exception", "apache", map[string]string{"apache-error": "error", "woocommerce": "fatal"}},
		{"payment", "php", map[string]string{"woocommerce": "error"}},
	} {
		if got := p.levels(tt.kind, tt.to); !maps.Equal(got, tt.want) {
			t.Errorf("%s to %q: got %v, want %v", tt.kind, tt.to, got, tt.want)
		}
	}
}

func TestProblem(t *testing.T) {
	p := testPlatform(t)
	at := time.Date(2026, 7, 1, 10, 0, 0, 0, time.UTC)
	const text = "[01-Jul-2026 12:00:00 Europe/Warsaw] PHP Fatal error:  Uncaught A: x in /srv/a.php:3\nStack trace:\n#0 {main}"
	whole := func() *ledger.Row {
		return &ledger.Row{Message: "Uncaught A: x in /srv/a.php:3", Trace: "Stack trace:\n#0 {main}", Time: at, Level: "fatal", Type: "php",
			Fields: map[string]any{"php_file": "/srv/a.php", "php_line": "3"}}
	}
	for _, tt := range []struct {
		name   string
		change func(row *ledger.Row, f *fact)
		want   string
	}{
		{"whole", func(*ledger.Row, *fact) {}, ""},
		{"level", func(row *ledger.Row, _ *fact) { row.Level = "error" }, "level error instead of fatal"},
		{"type", func(row *ledger.Row, _ *fact) { row.Type = "wordpress" }, "type wordpress instead of php"},
		{"time", func(row *ledger.Row, _ *fact) { row.Time = at.Add(2 * time.Hour) }, "time 2h0m0s off"},
		{"zone", func(_ *ledger.Row, f *fact) { f.Time -= 3600 }, "time 1h0m0s from when it happened"},
		{"class", func(_ *ledger.Row, f *fact) { f.Class = "B" }, "the class is not in the message"},
		{"line", func(row *ledger.Row, _ *fact) { row.Fields["php_line"] = "4" }, "place /srv/a.php:4 instead of /srv/a.php:3"},
		{"text", func(row *ledger.Row, _ *fact) { row.Trace = "" }, `left out: "\nStack trace:\n#0 {main}"`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			row, f := whole(), fact{Time: at.Unix(), Class: "A", File: "/srv/a.php", Line: 3}
			tt.change(row, &f)
			c := &run{driver: &driver{platform: p}}
			if got := c.problem(p.Sources["php"], "fatal", &request{fact: f}, text, row); got != tt.want {
				t.Errorf("got %q, want %q", got, tt.want)
			}
		})
	}
}
