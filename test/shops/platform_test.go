package main

import (
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/good-yellow-bee/blazelog/internal/parser"
	"github.com/good-yellow-bee/blazelog/test/bench/ledger"
)

// Every platform folder must load and name types the agent knows.
func TestPlatforms(t *testing.T) {
	files, err := filepath.Glob("*/platform.yaml")
	nested, nestedErr := filepath.Glob("*/*/platform.yaml")
	if err != nil || nestedErr != nil || len(files) == 0 || len(nested) == 0 {
		t.Fatalf("no platforms: %v, %v", err, nestedErr)
	}
	files = append(files, nested...)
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

// PHP-FPM wraps each line of a message by itself.
func TestWrappedSource(t *testing.T) {
	p, err := loadPlatform("web/nginx")
	if err != nil {
		t.Fatal(err)
	}
	wrap := `[01-Jul-2026 12:00:00] WARNING: [pool quiet] child 7 said into stderr: "`
	text := wrap + `NOTICE: PHP message: PHP Fatal error:  Uncaught A: x"` + "\n" + wrap + `say "no""`
	want := `[01-Jul-2026 12:00:00] WARNING: [pool quiet] child 7 said into stderr: "NOTICE: PHP message: PHP Fatal error:  Uncaught A: x` +
		"\n" + `say "no"`
	if got, err := p.Sources["fpm"].unwrap(text); err != nil || got != want {
		t.Errorf("got %q, %v, want %q", got, err, want)
	}
	for _, other := range []string{strings.Replace(wrap, "child 7", "child 8", 1), strings.Replace(wrap, "12:00:00", "13:00:00", 1)} {
		if _, err := p.Sources["fpm"].unwrap(text + "\n" + other + `#1"`); err == nil {
			t.Errorf("a line after %q passed", other)
		}
	}
	levels := map[string]string{"fpm": "info"}
	if got := p.levels("text", "fpm"); !maps.Equal(got, levels) {
		t.Errorf("levels: got %v, want %v", got, levels)
	}
}

func TestNginxErrorLevelsAndExceptionPlace(t *testing.T) {
	dir := t.TempDir()
	doc := `
sources:
  sw:
    type: shopware
    path: /var/log/prod-*.log
    files: /var/log/prod-*.log*
    head: '^\[(?P<time>[^\]]+)\] [\w.-]+\.\w+: '
    layout: "2006-01-02T15:04:05.000000Z07:00"
    place: true
  ng:
    type: nginx-error
    path: /logs/nginx/error.log
    files: /logs/nginx/error.log*
    timezone: Europe/Warsaw
    head: '^(?P<time>\d{4}/\d{2}/\d{2} \d{2}:\d{2}:\d{2}) \[\w+\] \d+#\d+: (?:\*\d+ )?'
    layout: "2006/01/02 15:04:05"
    levels: {fatal: error}
outputs: {"": sw, nginx: ng}
kinds:
  exception: {output: fatal}
`
	if err := os.WriteFile(filepath.Join(dir, "platform.yaml"), []byte(doc), 0o600); err != nil {
		t.Fatal(err)
	}
	p, err := loadPlatform(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := p.levels("exception", "nginx"), map[string]string{"ng": "error"}; !maps.Equal(got, want) {
		t.Errorf("nginx levels: got %v, want %v", got, want)
	}
	at := time.Date(2026, 7, 1, 10, 0, 0, 0, time.UTC)
	text := `[2026-07-01T10:00:00.000000+00:00] request.CRITICAL: Uncaught RuntimeException: x {"exception":"[object] (RuntimeException(code: 0): x at /srv/a.php:7)"} []`
	row := &ledger.Row{
		Type:    "shopware",
		Level:   "fatal",
		Time:    at,
		Message: "Uncaught RuntimeException: x",
		Fields: map[string]any{
			"context":        map[string]any{"exception": "[object] (RuntimeException(code: 0): x at /srv/a.php:7)"},
			"exception_file": "/srv/a.php",
			"exception_line": float64(7),
		},
	}
	c := &run{driver: &driver{platform: p}}
	f := fact{Time: at.Unix(), Class: "RuntimeException", File: "/srv/a.php", Line: 7}
	if got := c.problem(p.Sources["sw"], "fatal", &request{fact: f}, text, row); got != "" {
		t.Errorf("unexpected problem: %s", got)
	}
	f.Line = 8
	if got := c.problem(p.Sources["sw"], "fatal", &request{fact: f}, text, row); got != "place /srv/a.php:7 instead of /srv/a.php:8" {
		t.Errorf("wrong place error: %q", got)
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

func TestPlatformHelpers(t *testing.T) {
	p := testPlatform(t)
	if got, want := p.outputKeys(), []string{"", "apache", "php"}; !slices.Equal(got, want) {
		t.Errorf("outputKeys: got %v, want %v", got, want)
	}
	if got, want := p.otherOutputs(), []string{"apache", "php"}; !slices.Equal(got, want) {
		t.Errorf("otherOutputs: got %v, want %v", got, want)
	}
	if got, want := p.rotateOutputs(), []string{"", "apache"}; !slices.Equal(got, want) {
		t.Errorf("rotateOutputs: got %v, want %v", got, want)
	}
	if src := p.halfSource(); src == nil || src.Path != p.Sources["debug"].Path {
		t.Errorf("halfSource: got %v, want debug", src)
	}
	if got, want := expandTemplate("/x/{id}?k={kind}&to={to}", "ID1", "exception", "apache"), "/x/ID1?k=exception&to=apache"; got != want {
		t.Errorf("expandTemplate: got %q, want %q", got, want)
	}
}

func TestValidateCasesErrors(t *testing.T) {
	base := `
sources:
  app:
    type: php
    path: /logs/app.log
    files: /logs/app.log*
    head: '^(?P<time>\S+) '
    layout: "2006-01-02T15:04:05Z07:00"
  glob:
    type: php
    path: /logs/*.log
    files: /logs/*.log*
    head: '^(?P<time>\S+) '
    layout: "2006-01-02T15:04:05Z07:00"
outputs: {"": app}
kinds:
  exception: {output: fatal}
`
	for _, tt := range []struct {
		name, doc, wantErr string
	}{
		{"missing default output", "sources:\n  app:\n    type: php\n    path: /a.log\n    head: '^(?P<time>\\S+) '\n    layout: '2006-01-02'\noutputs: {x: app}\nkinds:\n  exception: {output: fatal}\n", "default output"},
		{"unknown output source", "sources:\n  app:\n    type: php\n    path: /a.log\n    head: '^(?P<time>\\S+) '\n    layout: '2006-01-02'\noutputs: {\"\": missing}\nkinds:\n  exception: {output: fatal}\n", "unknown source"},
		{"missing exception kind", "sources:\n  app:\n    type: php\n    path: /a.log\n    head: '^(?P<time>\\S+) '\n    layout: '2006-01-02'\noutputs: {\"\": app}\nkinds:\n  warning: {output: warning}\n", "exception"},
		{"unknown t1 kind", base + "cases:\n  t1: [missing]\n", "unknown kind"},
		{"unknown t12_per_output kind", base + "cases:\n  t12_per_output: [missing]\n", "unknown kind"},
		{"unknown t12_extra kind", base + "cases:\n  t12_extra: [missing]\n", "unknown kind"},
		{"unknown t15 kind", base + "cases:\n  t15: [missing]\n", "unknown kind"},
		{"unknown t15 source", base + "cases:\n  t15_source: missing\n", "unknown source"},
		{"unknown daily source", base + "cases:\n  daily:\n    source: missing\n", "unknown source"},
		{"unknown daily extra_kind", base + "cases:\n  daily:\n    source: glob\n    extra_kind: missing\n", "unknown kind"},
		{"daily kinds without source", base + "cases:\n  daily:\n    extra_kind: exception\n", "daily.source"},
		{"daily after without chunk", base + "cases:\n  daily:\n    source: glob\n    after_kind: exception\n", "chunk_kind"},
		{"unknown stderr output", base + "cases:\n  stderr_output: apache\n", "unknown output"},
		{"untimed with a time", strings.Replace(base, "  glob:", "    untimed: true\n  glob:", 1), "is untimed"},
		{"unknown other output", base + "cases:\n  other_output: apache\n", "unknown output"},
		{"half with multiple sources", base + "  half: {app: fatal, glob: fatal}\n", "exactly one source"},
		{"half with glob path", base + "  half: {glob: fatal}\n", "fixed file path"},
		{"cli without trigger", base + "  cli: {output: fatal}\n", "trigger.cli"},
		{"cron without trigger", base + "  cron: {output: fatal}\n", "trigger.cron"},
		{"plain without trigger", base + "  plain: {output: fatal}\n", "trigger.plain"},
		{"unknown skip case", base + "skip:\n  T99: reason\n", "unknown case"},
		{"empty skip reason", base + "skip:\n  T7: \"  \"\n", "non-empty reason"},
		{"down without outage", base + "  down: {app: fatal}\n", "trigger.outage"},
		{"outage without start", base + "  down: {app: fatal}\ntrigger:\n  outage: {service: a, stop: [x]}\n", "trigger.outage"},
		{"bad wrapped", strings.Replace(base, "  glob:", "    wrapped: '('\n  glob:", 1), "wrapped of app"},
		{"wrapped without group", strings.Replace(base, "  glob:", "    wrapped: x\n  glob:", 1), "no group time"},
		{"unknown yaml key", base + "cases:\n  t_15: [exception]\n", "not found"},
		{"both layout and layouts", "sources:\n  app:\n    type: php\n    path: /a.log\n    head: '^(?P<time>\\S+) '\n    layout: '2006-01-02'\n    layouts: ['2006-01-02']\noutputs: {\"\": app}\nkinds:\n  exception: {output: fatal}\n", "both layout and layouts"},
		{"missing layout", "sources:\n  app:\n    type: php\n    path: /a.log\n    head: '^(?P<time>\\S+) '\noutputs: {\"\": app}\nkinds:\n  exception: {output: fatal}\n", "has no layout"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "platform.yaml"), []byte(tt.doc), 0o600); err != nil {
				t.Fatal(err)
			}
			_, err := loadPlatform(dir)
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Errorf("got err %v, want substring %q", err, tt.wantErr)
			}
		})
	}
}

func TestPlatformDefaultsAndEdgeCases(t *testing.T) {
	dir := t.TempDir()
	doc := `
sources:
  glob:
    type: php
    path: /logs/*.log
    files: /logs/*.log*
    head: '^(?P<time>\S+) '
    layout: "2006-01-02T15:04:05Z07:00"
  fixed:
    type: php
    path: /logs/fixed.log
    files: /logs/fixed.log*
    head: '^(?P<time>\S+) '
    layout: "2006-01-02T15:04:05Z07:00"
outputs: {"": glob, other: fixed}
kinds:
  exception: {output: fatal}
  half: {fixed: fatal}
cases:
  other_output: other
skip:
  T7: "no daily log"
`
	if err := os.WriteFile(filepath.Join(dir, "platform.yaml"), []byte(doc), 0o600); err != nil {
		t.Fatal(err)
	}
	p, err := loadPlatform(dir)
	if err != nil {
		t.Fatalf("loadPlatform: %v", err)
	}
	if p.Trigger.Request != "/index.php/{id}?blz={kind}&to={to}" {
		t.Errorf("default Trigger.Request = %q", p.Trigger.Request)
	}
	if got, want := p.rotateOutputs(), []string{"other"}; !slices.Equal(got, want) {
		t.Errorf("rotateOutputs: got %v, want %v", got, want)
	}
	if src := p.halfSource(); src != p.Sources["fixed"] {
		t.Errorf("halfSource: got %v, want fixed", src)
	}
	c := &run{driver: &driver{platform: p}}
	if !c.matchesT15Source("stats for source fixed: ok") {
		t.Error("matchesT15Source should match any source when t15_source is empty")
	}
	p.Cases.T15Source = "glob"
	if c.matchesT15Source("stats for source fixed: ok") || !c.matchesT15Source("stats for source glob: ok") {
		t.Error("matchesT15Source should match only t15_source when set")
	}
}

func TestRunCaseSkipAndNA(t *testing.T) {
	p := testPlatform(t)
	p.Skip = map[string]string{"T7": "no daily log"}
	d := &driver{platform: p}
	called := false
	d.runCase(testCase{name: "T7", what: "daily", run: func(*run) { called = true }})
	if called {
		t.Fatal("skipped case should not execute")
	}
	if len(d.results) != 1 || !d.results[0].NA || !d.results[0].ok() {
		t.Fatalf("unexpected skip result: %+v", d.results)
	}

	d.runCase(testCase{name: "T15", what: "noise", run: func(c *run) { c.na("no noise kinds") }})
	if len(d.results) != 2 || !d.results[1].NA || d.results[1].Notes[0] != "no noise kinds" {
		t.Fatalf("unexpected na result: %+v", d.results)
	}

	if (&result{Case: "T1", NA: true, Failed: true}).ok() {
		t.Error("result with NA and Failed must not be ok")
	}
}

func TestWrittenTimeMultipleLayouts(t *testing.T) {
	p, err := loadPlatform("prestashop")
	if err != nil {
		t.Fatal(err)
	}
	prod := p.Sources["prod"]
	for _, tt := range []struct {
		name string
		line string
		want time.Time
	}{
		{"monolog3", "[2026-12-23T11:16:49.568461+01:00] console.CRITICAL: fail", time.Date(2026, 12, 23, 10, 16, 49, 568461000, time.UTC)},
		{"monolog1", "[2026-12-23 11:16:49] console.CRITICAL: fail", time.Date(2026, 12, 23, 10, 16, 49, 0, time.UTC)},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got, err := prod.writtenTime(tt.line)
			if err != nil {
				t.Fatalf("writtenTime: %v", err)
			}
			if !got.Equal(tt.want) {
				t.Errorf("got %s, want %s", got.UTC(), tt.want)
			}
		})
	}
}

func TestReportNA(t *testing.T) {
	dir := t.TempDir()
	d := &driver{
		work: dir,
		results: []*result{
			{Case: "T1", Source: "app", Result: ledger.Result{Caused: 10, Written: 10, Read: 10}},
			{Case: "T7", NA: true, Notes: []string{"no daily log file"}},
		},
	}
	ok, err := d.report("demo 1.0")
	if err != nil {
		t.Fatal(err)
	}
	if !ok {
		t.Error("report should pass when a case is n/a")
	}
	data, err := os.ReadFile(filepath.Join(dir, "report.md"))
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	if !strings.Contains(text, "| T7 | | | | | | | | n/a: no daily log file |") {
		t.Errorf("report missing n/a line:\n%s", text)
	}
	if strings.Contains(text, "- T7: no daily log file") {
		t.Errorf("report should not duplicate n/a reason in notes:\n%s", text)
	}
}
