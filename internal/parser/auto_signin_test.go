package parser

import (
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/good-yellow-bee/blazelog/internal/models"
)

var signInFormats = map[string]CustomParserConfig{
	"json":  {JSONMode: true, MessageField: "msg"},
	"json2": {JSONMode: true, MessageField: "remote_user"},
	"user":  {Pattern: `"user":"(?P<remote_user>\w+)"`},
	"pin":   {Pattern: `^\{"pin":"(?P<password>\w+)",`},
	"login": {Pattern: `^login (?P<remote_user>\S+) (?P<rest>.*)$`, MessageField: "rest"},
	"for":   {Pattern: `for (?P<remote_user>\S+)`},
}

var signInLines = []string{
	`{"remote_user":"jsmith","user":"alice"}`,
	`{"remote_user":"-","user":"alice"}`,
	`{"remote_user":"","user":"alice"}`,
	`{"pin":"violet","remote_user":"jsmith","user":"alice"}`,
	"{\n\"remote_user\":\"jsmith\",\n\"user\":\"alice\"\n}",
	"{\"pin\":\"violet\",\n\"remote_user\":\"jsmith\"}",
	"{\"pin\":\"violet\",\n\"remote_user\":\"-\",\"user\":\"alice\"}",
	"login jsmith for alice",
	"login jsmith for alice\n\"remote_user\":\"violet\"",
}

// autoMasked masks the entry of text as the agent builds it, with these formats under auto.
func autoMasked(t *testing.T, text string, names ...string) *models.LogEntry {
	t.Helper()
	p := &autoParser{}
	for _, name := range names {
		cfg := signInFormats[name]
		cfg.Name = name
		member, err := NewCustomParser(&cfg, DefaultParserOptions())
		if err != nil {
			t.Fatal(err)
		}
		p.parsers = append(p.parsers, member)
	}
	lines := strings.Split(text, "\n")
	var entry *models.LogEntry
	var err error
	if len(lines) > 1 {
		entry, err = p.ParseMultiLine(lines)
	} else {
		entry, err = p.Parse(text)
	}
	if err != nil {
		entry = models.NewLogEntry()
		entry.Message = lines[0]
		if len(lines) > 1 {
			entry.SetField("stack_trace", strings.Join(lines[1:], "\n"))
		}
	}
	entry.Raw = text
	p.MaskSignIn(entry, text, "[name]")
	return entry
}

// visibleWords lists the names and secrets each text of the entry still shows.
func visibleWords(entry *models.LogEntry) []string {
	texts := map[string]string{"raw": entry.Raw, "message": entry.Message}
	for key, value := range entry.Fields {
		texts["field "+key] = fmt.Sprint(value)
	}
	var visible []string
	for where, text := range texts {
		for _, word := range []string{"jsmith", "alice", "violet"} {
			if strings.Contains(text, word) {
				visible = append(visible, where+": "+word)
			}
		}
	}
	slices.Sort(visible)
	return visible
}

// The file holds what stayed readable before the formats were combined; nothing else may.
func TestAutoShowsNothingThatWasHidden(t *testing.T) {
	data, err := os.ReadFile("testdata/auto_signin_visible.json")
	if err != nil {
		t.Fatal(err)
	}
	var allowed map[string][]string
	if err := json.Unmarshal(data, &allowed); err != nil {
		t.Fatal(err)
	}
	cases := 0
	for first := range signInFormats {
		for second := range signInFormats {
			if first == second {
				continue
			}
			for n, text := range signInLines {
				cases++
				name := fmt.Sprintf("%s,%s,%d", first, second, n)
				want, ok := allowed[name]
				if !ok {
					t.Fatalf("%s: no expected value", name)
				}
				for _, shown := range visibleWords(autoMasked(t, text, first, second)) {
					if !slices.Contains(want, shown) {
						t.Errorf("%s: %s is readable", name, shown)
					}
				}
			}
		}
	}
	if cases != len(allowed) {
		t.Errorf("%d cases, %d expected values", cases, len(allowed))
	}
}

func TestAutoAsksEveryMatchingFormat(t *testing.T) {
	for name, test := range map[string]struct {
		text    string
		formats []string
		hidden  []string
	}{
		"a format that finds an empty name does not end the search": {
			`{"remote_user":"-","user":"jsmith"}`, []string{"json", "user"}, []string{"jsmith"},
		},
		"the reading format masks beside a name on a later line": {
			"{\"pin\":\"violet\",\n\"remote_user\":\"jsmith\"}", []string{"pin", "json"}, []string{"violet", "jsmith"},
		},
		"a record over several lines": {
			"{\n\"msg\":\"hi\",\n\"remote_user\":\"jsmith\"\n}", []string{"json"}, []string{"jsmith"},
		},
	} {
		entry := autoMasked(t, test.text, test.formats...)
		// Fields under other keys keep what the record itself holds there.
		got := fmt.Sprint(entry.Raw, entry.Message, entry.Fields["stack_trace"])
		for _, hidden := range test.hidden {
			if strings.Contains(got, hidden) {
				t.Errorf("%s: %q", name, got)
			}
		}
	}
}
