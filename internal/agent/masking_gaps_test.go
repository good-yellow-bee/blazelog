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

func TestNamedValuesOfACustomFormatAreMaskedInItsTexts(t *testing.T) {
	for name, test := range map[string]struct {
		cfg    parser.CustomParserConfig
		line   string
		hidden string
		kept   string
	}{
		"secret group": {
			parser.CustomParserConfig{Pattern: `^(?P<msg>checkout pin=(?P<password>\S+))$`, MessageField: "msg"},
			"checkout pin=violet", "violet", "checkout pin=[secret]",
		},
		"personal group": {
			parser.CustomParserConfig{Pattern: `^paid by (?P<firstname>\S+) in (?P<city>\S+)$`},
			"paid by Zelda in Hyrule", "Zelda", "paid by [name] in ",
		},
		"message is the secret": {
			parser.CustomParserConfig{Pattern: `^pin (?P<password>\S+)$`, MessageField: "password"},
			"pin violet", "violet", "pin [secret]",
		},
		"group inside the sign-in name": {
			parser.CustomParserConfig{Pattern: `^who=(?P<remote_user>(?P<account>[a-z]+)@corp) done$`},
			"who=jsmith@corp done", "jsmith", "who=[name] done",
		},
		"json message is the sign-in name": {
			parser.CustomParserConfig{JSONMode: true, MessageField: "remote_user"},
			`{"remote_user":"jsmith"}`, "jsmith", "[name]",
		},
		"json message is a secret": {
			parser.CustomParserConfig{JSONMode: true, MessageField: "password"},
			`{"password":"violet"}`, "violet", "[secret]",
		},
		"value that names what follows": {
			parser.CustomParserConfig{Pattern: `^auth (?P<authorization>\S+) (?P<rest>\S+)$`},
			"auth Bearer abcdefghijklmnop", "Bearer abc", "Bearer [token]",
		},
	} {
		test.cfg.Name = "own"
		p, err := parser.NewCustomParser(&test.cfg, &parser.Options{IncludeRaw: true})
		if err != nil {
			t.Fatal(err)
		}
		got := masked(t, p, test.line)
		if strings.Contains(got, test.hidden) || !strings.Contains(got, test.kept) {
			t.Errorf("%s: %s", name, got)
		}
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
