package agent

import (
	"strings"
	"testing"

	"github.com/good-yellow-bee/blazelog/internal/parser"
	"github.com/good-yellow-bee/blazelog/internal/privacy"
)

func TestAMarkWrittenInTheLineIsNotTheAgentsOwn(t *testing.T) {
	for name, test := range map[string]struct {
		cfg  parser.CustomParserConfig
		line string
	}{
		"pattern": {parser.CustomParserConfig{Pattern: `^.*user=(?P<remote_user>\w+)$`},
			"note [cut by blazelog: retry user=jsmith"},
		"json": {parser.CustomParserConfig{JSONMode: true},
			`{"remote_user":"a [cut by blazelog: jsmith"}`},
		"named group": {parser.CustomParserConfig{Pattern: `^(?P<ua>.*) pin (?P<password>\S+) end$`},
			"foo [cut by blazelog: pin jsmith end"},
	} {
		test.cfg.Name = "own"
		p, err := parser.NewCustomParser(&test.cfg, &parser.Options{IncludeRaw: true})
		if err != nil {
			t.Fatal(err)
		}
		if raw := newJoiner(p, privacy.Default()).entry(&openEntry{lines: []string{test.line}}).entry.Raw; strings.Contains(raw, "jsmith") {
			t.Errorf("%s: %q", name, raw)
		}
	}
}

func TestShowsOnlyOfACutText(t *testing.T) {
	for text, want := range map[string]bool{
		"alice [na":     true,
		"alice sec":     false,
		"alice bo":      true,
		"alice alice":   false,
		"alice [quartz": false,
		"alice bo.":     false,
	} {
		if got := showsOnly(text+cutMark(1), "alice [secret] bob"); got != want {
			t.Errorf("%q: %v", text, got)
		}
	}
}

func TestASignInNameCutAtTheEntryLimitIsMasked(t *testing.T) {
	// The name starts three bytes before the place the entry is cut.
	pad := func(before string) string {
		return strings.Repeat("x", MaxEntryBytes-cutMarkBytes-3-len(before))
	}
	rest := strings.Repeat("y", 200)
	for name, test := range map[string]struct {
		cfg  parser.CustomParserConfig
		line string
	}{
		"json": {parser.CustomParserConfig{JSONMode: true},
			`{"pad":"` + pad(`{"pad":"","remote_user":"`) + `","remote_user":"jsmith","rest":"` + rest + `"}`},
		"group inside a secret, name cut": {parser.CustomParserConfig{MessageField: "detail",
			Pattern: `^(?P<password>(?P<detail>vio)let) x+(?: user=(?P<remote_user>\S+) end)?.*$`},
			"violet " + pad("violet user=") + " user=jsmith end " + rest},
		"secret group reaching the cut": {parser.CustomParserConfig{
			Pattern: `^(?P<password>.*?)(?: user=(?P<remote_user>\S+) end y+)?$`},
			pad(" user=") + " user=jsmith end " + rest},
		"name cut after a secret": {parser.CustomParserConfig{MessageField: "msg",
			Pattern: `^(?P<msg>(?P<password>\S+) x+(?: user=(?P<remote_user>\S+) end)?.*)$`},
			"violet " + pad("violet  user=") + " user=jsmith end " + rest},
		"optional name": {parser.CustomParserConfig{Pattern: `^(?P<pad>x+)(?: user=(?P<remote_user>\S+) end)?.*$`},
			pad(" user=") + " user=jsmith end " + rest},
		"name before the cut, kept in the message": {parser.CustomParserConfig{MessageField: "msg",
			Pattern: `^at (?P<msg>login (?P<remote_user>\S+) .*)$`}, "at login jsmith " + pad("") + rest},
		"pattern": {parser.CustomParserConfig{Pattern: `^(?P<pad>x+) user=(?P<remote_user>\S+) end (?P<rest>y+)$`},
			pad(" user=") + " user=jsmith end " + rest},
	} {
		test.cfg.Name = "own"
		p, err := parser.NewCustomParser(&test.cfg, &parser.Options{IncludeRaw: true})
		if err != nil {
			t.Fatal(err)
		}
		e := newJoiner(p, privacy.Default()).entry(&openEntry{lines: []string{test.line}}).entry
		for _, text := range []string{e.Raw, e.Message} {
			if strings.Contains(text, "jsm") || strings.Contains(text, "violet") || text == "vio" {
				t.Errorf("%s: the name is left: %.100q", name, text[max(0, strings.Index(text, "jsm")-20):])
			}
		}
		if !strings.Contains(e.Raw, "bytes left out]") {
			t.Errorf("%s: no cut mark: %.80q ... %q", name, e.Raw, e.Raw[max(0, len(e.Raw)-100):])
		}
	}
}
