package agent

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/good-yellow-bee/blazelog/internal/parser"
	"github.com/good-yellow-bee/blazelog/internal/privacy"
)

func masked(t *testing.T, p parser.Parser, lines ...string) string {
	t.Helper()
	e := newJoiner(p, privacy.Default()).entry(&openEntry{lines: lines}).entry
	data, err := json.Marshal([]any{e.Raw, e.Message, e.Fields})
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestATraceKeepsOnlyWhatBothWaysMaskAlike(t *testing.T) {
	p := parser.NewWordPressParser(&parser.Options{IncludeRaw: true})
	e := newJoiner(p, privacy.Default()).entry(&openEntry{lines: []string{
		`[02-Jan-2026 15:04:05 UTC] PHP Fatal error: password="a`, `password="quartz`, `owl" b`, "#0 z",
	}}).entry
	if got := e.GetFieldString("stack_trace"); got != "#0 z" {
		t.Errorf("trace %q", got)
	}
}

func TestASecretStartedBeforeTheTraceStaysHiddenInIt(t *testing.T) {
	p := parser.NewMagentoParser(&parser.Options{IncludeRaw: true})
	got := masked(t, p, "[2026-01-02T15:04:05+00:00] main.ERROR: Request failed", `password="amber`,
		`#0 /app/a.php(12): foo(quartz-owl")`)
	if strings.Contains(got, "quartz-owl") {
		t.Error(got)
	}
}

func TestASecretStartedInTheFirstLineStaysHiddenInTheTrace(t *testing.T) {
	wordpress := parser.NewWordPressParser(&parser.Options{IncludeRaw: true})
	fpm := parser.NewPHPParser(&parser.Options{IncludeRaw: true})
	for name, test := range map[string]struct {
		parser parser.Parser
		lines  []string
		kept   string
	}{
		"quoted value": {wordpress, []string{
			`[02-Jan-2026 15:04:05 UTC] PHP Fatal error: login password="amber`, `quartz-owl" at /var/www/a.php`, "#0 save()",
		}, "#0 save()"},
		"rejected line": {wordpress, []string{`login password="amber`, `quartz-owl" done`}, "done"},
		"prefixed lines": {fpm, []string{
			`[02-Jan-2026 15:04:05] WARNING: [pool www] child 7 said into stderr: "NOTICE: PHP message: password='amber"`,
			`[02-Jan-2026 15:04:05] WARNING: [pool www] child 7 said into stderr: "quartz-owl'"`,
		}, "[secret]"},
	} {
		got := masked(t, test.parser, test.lines...)
		if strings.Contains(got, "quartz-owl") || !strings.Contains(got, test.kept) {
			t.Errorf("%s: %s", name, got)
		}
	}
}

func TestATraceWithoutASecretAcrossLinesStays(t *testing.T) {
	p := parser.NewWordPressParser(&parser.Options{IncludeRaw: true})
	got := masked(t, p, "[02-Jan-2026 15:04:05 UTC] PHP Fatal error: password=amber", "#0 /var/www/a.php(3): save()")
	if !strings.Contains(got, `"stack_trace":"#0 /var/www/a.php(3): save()"`) {
		t.Error(got)
	}
}
