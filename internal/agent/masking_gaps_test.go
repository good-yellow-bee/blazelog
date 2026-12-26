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
		"secret holding an address": {
			parser.CustomParserConfig{Pattern: `^pin (?P<password>\S+)$`},
			"pin violet!zelda@example.com", "violet", "pin [secret]",
		},
		"group inside a secret": {
			parser.CustomParserConfig{Pattern: `^pin (?P<password>(?P<prefix>\w+)-\w+)$`},
			"pin violet-amber", "violet", "pin [secret]",
		},
		"secret in brackets": {
			parser.CustomParserConfig{Pattern: `^pin \[(?P<password>\w+)\]$`},
			"pin [violet]", "violet", "pin [[secret]]",
		},
		"value that names what follows": {
			parser.CustomParserConfig{Pattern: `^auth (?P<authorization>\S+) (?P<rest>\S+)$`},
			"auth Bearer abcdefghijklmnop", "abcdefghijklmnop\"]", "[secret]",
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

// A group often holds only a part of a secret: what the text rules hide must stay hidden.
func TestGroupsDoNotTakeFromTheTextRules(t *testing.T) {
	const jwt = "eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxMjM0NTY3ODkwIn0.dozjgNryP4J3jVmNHl0w5N"
	for pattern, lines := range map[string][]string{
		`^(?P<msg>login password=(?P<password>\S+).*)$`:           {`login password="amber quartz-owl" ok`},
		`^(?P<msg>login password=(?P<password>\S+).*) *$`:         {`login password="amber`, `quartz-owl" ok`, "#0 x"},
		`^pin (?P<password>.*)$`:                                  {`pin password="amber`, `quartz-owl" ok`},
		`^auth (?P<token>[^.]+)\.(?P<rest>.*)$`:                   {"auth " + jwt},
		`^(?P<authorization>Authorization: Bearer) (?P<rest>.*)$`: {"Authorization: Bearer abcdefghijklmnop"},
		`^(?P<password>password=\w+)(?P<rest>.*)$`:                {"password=abc-violet-9 ok"},
		`^from (?P<firstname>\w+)(?P<rest>@.*)$`:                  {"from zelda@example.com ok"},
	} {
		p, err := parser.NewCustomParser(&parser.CustomParserConfig{Name: "own", Pattern: pattern}, &parser.Options{IncludeRaw: true})
		if err != nil {
			t.Fatal(err)
		}
		e := newJoiner(p, privacy.Default()).entry(&openEntry{lines: lines}).entry
		texts := e.Raw + "\n" + e.Message + "\n" + e.GetFieldString("stack_trace")
		for _, hidden := range []string{"quartz-owl", "eyJzdWIi", "abcdefghijklmnop", "violet", "example.com"} {
			if strings.Contains(texts, hidden) {
				t.Errorf("%s: %q", pattern, texts)
			}
		}
	}
}

// Neither a placeholder's word nor the start of the cut mark is let through as the agent's own.
func TestWordsOfTheLineAreNotTakenForTheAgentsOwn(t *testing.T) {
	p, err := parser.NewCustomParser(&parser.CustomParserConfig{Name: "own",
		Pattern: `^(?P<note>.*)auth (?P<authorization>Bearer) (?P<rest>\S+)$`}, &parser.Options{IncludeRaw: true})
	if err != nil {
		t.Fatal(err)
	}
	for line, hidden := range map[string]string{
		"auth Bearer secret-token":                               "secret-token",
		"note [cut by blazelog: x] auth Bearer abcdefghijklmnop": "abcdefghijklmnop",
	} {
		if raw := newJoiner(p, privacy.Default()).entry(&openEntry{lines: []string{line}}).entry.Raw; strings.Contains(raw, hidden) {
			t.Errorf("raw %q", raw)
		}
	}
}

func TestPaddedSecretsAreMasked(t *testing.T) {
	p, err := parser.NewCustomParser(&parser.CustomParserConfig{Name: "own", MessageField: "msg",
		Pattern: `^(?P<msg>pin (?P<password>\S+) done)$`}, &parser.Options{IncludeRaw: true})
	if err != nil {
		t.Fatal(err)
	}
	if got := masked(t, p, "pin dmlvbGV0MQ== done"); strings.Contains(got, "dmlvbGV0") {
		t.Error(got)
	}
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

func TestNamedValuesAreMaskedWithAutoDetection(t *testing.T) {
	// The registry is shared: these patterns fit no line of another test.
	err := parser.RegisterCustomParsers(parser.DefaultRegistry, []parser.CustomParserConfig{
		{Name: "gaps-pin", Pattern: `^pin (?P<password>\S+) in (?P<city>\S+)$`},
		{Name: "gaps-login", Pattern: `^login-gaps (?P<remote_user>\S+) (?P<rest>.*)$`},
	})
	if err != nil {
		t.Fatal(err)
	}
	auto, ok := parser.New("auto", parser.DefaultParserOptions())
	if !ok {
		t.Fatal("no auto parser")
	}
	got := masked(t, auto, "pin violet in Hyrule")
	if strings.Contains(got, "violet") || strings.Contains(got, "Hyrule") {
		t.Error(got)
	}
}

func TestAWordOfAPlaceholderAllowsNothing(t *testing.T) {
	p, err := parser.NewCustomParser(&parser.CustomParserConfig{Name: "own", MessageField: "msg",
		Pattern: `^(?P<msg>login password=(?P<password>\S+).*)$`}, &parser.Options{IncludeRaw: true})
	if err != nil {
		t.Fatal(err)
	}
	if got := masked(t, p, `login password="amber secret" ok`); strings.Contains(got, "amber") || strings.Contains(got, `secret\"`) {
		t.Error(got)
	}
}
