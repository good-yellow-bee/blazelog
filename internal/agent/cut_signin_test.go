package agent

import (
	"strings"
	"testing"

	"github.com/good-yellow-bee/blazelog/internal/parser"
	"github.com/good-yellow-bee/blazelog/internal/privacy"
)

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
			if strings.Contains(text, "jsm") {
				t.Errorf("%s: the name is left: %q", name, text[len(text)-100:])
			}
		}
		if !strings.Contains(e.Raw, "bytes left out]") {
			t.Errorf("%s: no cut mark: %.80q ... %q", name, e.Raw, e.Raw[max(0, len(e.Raw)-100):])
		}
	}
}
