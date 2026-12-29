package agent

import (
	"encoding/json"
	"fmt"
	"os"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/good-yellow-bee/blazelog/internal/models"
	"github.com/good-yellow-bee/blazelog/internal/parser"
	"github.com/good-yellow-bee/blazelog/internal/privacy"
	"github.com/good-yellow-bee/blazelog/internal/tailer"
)

// Some share a field name with another, some match only part of a value.
var ownFormats = []parser.CustomParserConfig{
	{Name: "json", JSONMode: true, MessageField: "msg"},
	{Name: "json-user", JSONMode: true, MessageField: "remote_user"},
	{Name: "json-pin", JSONMode: true, MessageField: "password"},
	{Name: "user", Pattern: `"user":"(?P<remote_user>\w+)"`},
	{Name: "user-msg", Pattern: `"user":"(?P<msg>(?P<user>\w+))"`, MessageField: "msg"},
	{Name: "pin", Pattern: `^\{"pin":"(?P<password>\w+)",`},
	{Name: "login", Pattern: `^login (?P<remote_user>\S+) (?P<rest>.*)$`, MessageField: "rest"},
	{Name: "for", Pattern: `for (?P<remote_user>\S+)`},
	{Name: "a", Pattern: `a=(?P<msg>\w+:(?P<password>\w+))`, MessageField: "msg"},
	{Name: "b", Pattern: `b=(?P<msg>(?P<remote_user>\w+):\w+)`, MessageField: "msg"},
	{Name: "word", Pattern: `^(?P<msg>login password=(?P<password>\S+).*)$`, MessageField: "msg"},
	{Name: "nested", Pattern: `^(?P<msg>login (?P<remote_user>(?P<user>\w+)\S*).*)$`, MessageField: "msg"},
}

var ownLines = []string{
	`{"remote_user":"jsmith","user":"alice"}`,
	`{"remote_user":"-","user":"alice"}`,
	`{"remote_user":"","user":"alice"}`,
	`{"pin":"violet","remote_user":"jsmith","user":"alice"}`,
	`{"pin":"violet","msg":"jsmith","password":"violet","remote_user":"jsmith","user":"jsmith"}`,
	"{\n\"remote_user\":\"jsmith\",\n\"user\":\"alice\"\n}",
	"{\"pin\":\"violet\",\n\"remote_user\":\"jsmith\"}",
	"{\"pin\":\"violet\",\n\"remote_user\":\"-\",\"user\":\"alice\"}",
	"login jsmith for alice",
	"login jsmith for jsmith alice",
	"login jsmith for alice\n\"remote_user\":\"violet\"",
	"a=jsmith:violet b=jsmith:violet",
	"b=alice:violet a=jsmith:violet for alice",
	`login password="alice secret" for jsmith token`,
	"login password=violet for violet name",
}

// ownParser returns auto that knows only these formats, or the format itself if it is alone.
func ownParser(t testing.TB, formats ...parser.CustomParserConfig) parser.Parser {
	t.Helper()
	registry := parser.DefaultRegistry
	parser.DefaultRegistry = parser.NewRegistry()
	defer func() { parser.DefaultRegistry = registry }()
	if err := parser.RegisterCustomParsers(parser.DefaultRegistry, slices.Clone(formats)); err != nil {
		t.Fatal(err)
	}
	name := "auto"
	if len(formats) == 1 {
		name = formats[0].Name
	}
	p, _ := parser.New(name, parser.DefaultParserOptions())
	return p
}

// ownMasked returns the entry of text as the agent sends it.
func ownMasked(t testing.TB, text string, formats ...parser.CustomParserConfig) *models.LogEntry {
	t.Helper()
	return maskedLines(t, newJoiner(ownParser(t, formats...), privacy.Default()), strings.Split(text, "\n")...)
}

func maskedLines(t testing.TB, j *joiner, lines ...string) *models.LogEntry {
	t.Helper()
	var done []joined
	for _, line := range lines {
		done = append(done, j.add(&tailer.Line{Text: line})...)
	}
	done = append(done, j.closeAll()...)
	if len(done) == 0 {
		t.Fatalf("no entry of %q", lines)
	}
	// Lines that no format takes as a continuation are entries of their own.
	entry := done[0].entry
	for i, more := range done[1:] {
		entry.Raw += "\n" + more.entry.Raw
		entry.SetField(fmt.Sprint("entry ", i+2), fmt.Sprint(more.entry.Message, more.entry.Fields))
	}
	return entry
}

var placeholderList = []string{privacy.Email, privacy.IP, privacy.Token, privacy.Secret, privacy.Card,
	privacy.Name, privacy.Address, privacy.Phone, privacy.Order, privacy.Query}

var placeholders = func() *strings.Replacer {
	pairs := make([]string, 0, 2*len(placeholderList))
	for _, p := range placeholderList {
		pairs = append(pairs, p, " ")
	}
	return strings.NewReplacer(pairs...)
}()

// readable counts the words of ownLines that each text of the entry still shows.
func readable(entry *models.LogEntry) map[string]int {
	texts := map[string]string{"raw": entry.Raw, "message": entry.Message}
	for key, value := range entry.Fields {
		texts["fields."+key] = fmt.Sprint(value)
	}
	shown := map[string]int{}
	for where, text := range texts {
		text = placeholders.Replace(text)
		for _, word := range []string{"jsmith", "alice", "violet", "secret", "token", "name"} {
			if n := strings.Count(strings.ReplaceAll(text, "remote_user", ""), word); n > 0 {
				shown[where+" "+word] = n
			}
		}
	}
	return shown
}

func eachOwnCase(visit func(formats string, line int, cfgs []parser.CustomParserConfig, text string)) {
	for _, first := range ownFormats {
		for _, second := range ownFormats {
			cfgs, name := []parser.CustomParserConfig{first, second}, first.Name+","+second.Name
			if first.Name == second.Name {
				cfgs, name = cfgs[:1], first.Name
			}
			for n, text := range ownLines {
				visit(name, n, cfgs, text)
			}
		}
	}
}

// The file holds the most that each text of an entry may show. Cases are numbers of sets in
// Shown, one per line of ownLines.
func TestOwnFormatsShowNothingThatWasHidden(t *testing.T) {
	data, err := os.ReadFile("testdata/named_values.json")
	if err != nil {
		t.Fatal(err)
	}
	var before struct {
		Shown []map[string]int
		Cases map[string][]int
	}
	if err := json.Unmarshal(data, &before); err != nil {
		t.Fatal(err)
	}
	eachOwnCase(func(formats string, line int, cfgs []parser.CustomParserConfig, text string) {
		if len(before.Cases[formats]) != len(ownLines) {
			t.Fatalf("%s: no expected values", formats)
		}
		allowed := before.Shown[before.Cases[formats][line]]
		for where, n := range readable(ownMasked(t, text, cfgs...)) {
			if n > allowed[where] {
				t.Errorf("%s, line %d: %s is readable", formats, line, where)
			}
		}
	})
}

func TestValuesOfNamedGroupsAreHiddenInEveryText(t *testing.T) {
	for name, test := range map[string]struct {
		formats      []parser.CustomParserConfig
		line         string
		raw, message string
		fields       map[string]string
	}{
		"group in the message": {
			[]parser.CustomParserConfig{{Pattern: `^(?P<msg>checkout pin=(?P<password>\S+) for .*)$`, MessageField: "msg"}},
			"checkout pin=violet for all", "checkout pin=[secret] for all", "checkout pin=[secret] for all",
			map[string]string{"password": "[secret]", "msg": "checkout pin=[secret] for all"},
		},
		"customer data": {
			[]parser.CustomParserConfig{{Pattern: `^saved (?P<firstname>\w+), (?P<msg>.*)$`, MessageField: "msg"}},
			"saved violet, done", "saved [name], done", "done", map[string]string{"firstname": "[name]"},
		},
		"group inside the name": {
			[]parser.CustomParserConfig{{Pattern: `^by (?P<remote_user>(?P<first>\w+)\.(?P<last>\w+))$`, MessageField: "last"}},
			"by john.smith", "by [name]", "[name]", map[string]string{"first": "[name]", "last": "[name]"},
		},
		"groups that share a name": {
			[]parser.CustomParserConfig{{Pattern: `^(?:pin (?P<password>\w+)|code (?P<password>\w+))$`}},
			"pin violet", "pin [secret]", "", nil,
		},
		"message taken from a key": {
			[]parser.CustomParserConfig{{JSONMode: true, MessageField: "remote_user"}},
			`{"remote_user":"jsmith"}`, `{"remote_user":"[name]"}`, "[name]", map[string]string{"remote_user": "[name]"},
		},
		"message taken from a secret key": {
			[]parser.CustomParserConfig{{JSONMode: true, MessageField: "password"}},
			`{"password":"violet"}`, `{"password":[secret]}`, "[secret]", nil,
		},
		"no name": {
			[]parser.CustomParserConfig{{Pattern: `^(?P<remote_user>\S+) (?P<password>\S+) (?P<msg>.*)$`, MessageField: "msg"}},
			"- - ok", "- - ok", "ok", nil,
		},
		"rules hide more than the group": {
			[]parser.CustomParserConfig{{Pattern: `^(?P<msg>login password=(?P<password>\S+).*)$`, MessageField: "msg"}},
			`login password="amber secret" ok`, "login password=[secret] ok", "login password=[secret] ok", nil,
		},
		"rules hide less than the group": {
			[]parser.CustomParserConfig{{Pattern: `^mail (?P<password>.*) end$`}},
			"mail violet jan@example.com amber end", "mail [email] end", "", nil,
		},
		"two formats that share a field": {
			[]parser.CustomParserConfig{
				{Name: "one", Pattern: `^a=(?P<msg>\w+:(?P<password>\w+))`, MessageField: "msg"},
				{Name: "two", Pattern: `b=(?P<msg>(?P<remote_user>\w+):\w+)`, MessageField: "msg"},
			},
			"a=jsmith:violet b=jsmith:violet", "a=jsmith:[secret] b=[name]:violet", "[name]:[secret]",
			map[string]string{"msg": "[name]:[secret]"},
		},
		"part of a JSON text": {
			[]parser.CustomParserConfig{
				{Name: "json", JSONMode: true, MessageField: "msg"},
				{Name: "pin", Pattern: `code (?P<password>\w+)`},
			},
			`{"msg":"code violet ok"}`, `{"msg":"code [secret] ok"}`, "code [secret] ok", map[string]string{"msg": "code [secret] ok"},
		},
		"part of a nested JSON text": {
			[]parser.CustomParserConfig{
				{Name: "json", JSONMode: true},
				{Name: "pin", Pattern: `code (?P<password>\w+)`},
			},
			`{"in":{"b":["code violet","x"]}}`, `{"in":{"b":["code [secret]","x"]}}`, "", map[string]string{"in": "map[b:[code [secret] x]]"},
		},
		"a JSON number": {
			[]parser.CustomParserConfig{
				{Name: "json", JSONMode: true},
				{Name: "pin", Pattern: `"in":(?P<password>\d+)`},
			},
			`{"in":1234,"n":5}`, `{"in":[secret],"n":5}`, "", map[string]string{"in": "[secret]", "n": "5"},
		},
		"a numeric name": {
			[]parser.CustomParserConfig{{JSONMode: true}},
			`{"at":"2026-12-26T10:01:00Z","remote_user":1,"status":201}`,
			`{"at":"2026-12-26T10:01:00Z","remote_user":"[name]","status":201}`, "", map[string]string{"status": "201"},
		},
		"a value in brackets": {
			[]parser.CustomParserConfig{
				{Name: "json", JSONMode: true},
				{Name: "pin", Pattern: `"x":"(?P<password>[^"]+)"`},
			},
			`{"x":"{violet}","y":""}`, `{"x":"[secret]","y":""}`, "", map[string]string{"x": "[secret]", "y": ""},
		},
		"a pattern beside a JSON format": {
			[]parser.CustomParserConfig{
				{Name: "json", JSONMode: true, MessageField: "msg"},
				{Name: "pin", Pattern: `"pin":"(?P<password>[^"]+)"`},
			},
			`{"pin":"a\/b","n":1}`, `{"pin":"[secret]","n":1}`, "", map[string]string{"pin": "[secret]"},
		},
		"a message that JSON escapes": {
			[]parser.CustomParserConfig{
				{Name: "json", JSONMode: true, MessageField: "msg"},
				{Name: "pin", Pattern: `pin (?P<password>[^" ]+)`},
			},
			`{"msg":"pin a\/b \"ok\""}`, `{"msg":"pin [secret] \"ok\""}`, `pin [secret] "ok"`, nil,
		},
		"JSON values taken with their quotes and brackets": {
			[]parser.CustomParserConfig{
				{Name: "json", JSONMode: true},
				{Name: "ship", Pattern: `"ship":(?P<shipping_address>.*\]),`},
			},
			`{"ship":["Jos\u00e9","violet","violet",{"no":4711}],"ok":true}`, `{"ship":[address],"ok":true}`, "",
			map[string]string{"ship": "[[address] [address] [address] map[no:[address]]]", "ok": "true"},
		},
		"part of an escaped JSON text": {
			[]parser.CustomParserConfig{
				{Name: "json", JSONMode: true, MessageField: "msg"},
				{Name: "pin", Pattern: `pin \W*(?P<password>\w+)`},
			},
			`{"msg":"zażółć\/ in pin \u017cab in","u":"in"}`, `{"msg":"zażółć\/ in pin \[secret] in","u":"in"}`,
			"zażółć/ in pin [secret] in", map[string]string{"u": "in"},
		},
		"a trace among the JSON keys": {
			[]parser.CustomParserConfig{
				{Name: "json", JSONMode: true},
				{Name: "pin", Pattern: `"stack_trace":"(?P<password>\w+)`},
			},
			`{"stack_trace":"violet"}`, `{"stack_trace":"[secret]"}`, "", map[string]string{"stack_trace": "[secret]"},
		},
		"keys masked to the same text": {
			[]parser.CustomParserConfig{
				{Name: "json", JSONMode: true},
				{Name: "pin", Pattern: `"(?P<password>violet)"`},
			},
			`{"a@example.com":["violet"],"b@example.com":["x","y"]}`, `{"[email]":["[secret]"],"[email]":["x","y"]}`, "", nil,
		},
		"a JSON line after a space of another kind": {
			[]parser.CustomParserConfig{
				{Name: "json", JSONMode: true, MessageField: "msg"},
				{Name: "pin", Pattern: `pin (?P<password>\w+)`},
			},
			"\u00a0{\"msg\":\"pin violet\"}", "\u00a0{\"msg\":\"pin [secret]\"}", "pin [secret]", map[string]string{"msg": "pin [secret]"},
		},
		"a trace in place of a JSON key": {
			[]parser.CustomParserConfig{
				{Name: "json", JSONMode: true, MessageField: "stack_trace"},
				{Name: "pin", Pattern: `pin (?P<password>\w+)`},
			},
			`{"stack_trace":"pin a\u0000"}` + "\n\"remote_user\":\"jsmith\"", `{"stack_trace":"pin [secret]\u0000"}` + "\n\"remote_user\":\"[name]\"",
			"pin [secret]", map[string]string{"stack_trace": `"remote_user":"[name]"`},
		},
		"a line that ends in the name": {
			[]parser.CustomParserConfig{{JSONMode: true}},
			`{"a":1,"remote_user":"jsmith`, `{"a":1,"remote_user":"[name]`, `{"a":1,"remote_user":"[name]`, nil,
		},
		"a name inside a value that the rules mask": {
			[]parser.CustomParserConfig{{Pattern: `password=\w+:(?P<remote_user>\w+)`}},
			"10:00 password=violet:jsmith opened", "10:00 password=[secret]] opened", "", nil,
		},
		"a line that looks cut": {
			[]parser.CustomParserConfig{{Pattern: `who=(?P<password>\w+)`}},
			"start [cut by blazelog: who=violet bytes left out]", "start [cut by blazelog: who=[secret] bytes left out]", "", nil,
		},
		"a field under a masked key": {
			[]parser.CustomParserConfig{
				{Name: "json", JSONMode: true},
				{Name: "pin", Pattern: `code (?P<password>\w+)`},
			},
			`{"jan@example.com":{"x":"code violet"}}`, `{"[email]":{"x":"code [secret]"}}`, "",
			map[string]string{"[email]": "map[x:code [secret]]"},
		},
	} {
		if test.formats[0].Name == "" {
			test.formats[0].Name = "own"
		}
		entry := ownMasked(t, test.line, test.formats...)
		if entry.Raw != test.raw || entry.Message != test.message {
			t.Errorf("%s: raw %q, message %q", name, entry.Raw, entry.Message)
		}
		for key, want := range test.fields {
			if got := fmt.Sprint(entry.Fields[key]); got != want {
				t.Errorf("%s: field %s = %q, want %q", name, key, got, want)
			}
		}
	}
}

func TestATraceThatReplacesAJSONKeyIsMasked(t *testing.T) {
	formats := []parser.CustomParserConfig{
		{Name: "json", JSONMode: true, MessageField: "msg"},
		{Name: "pin", Pattern: `pin (?P<password>\w+)`},
	}
	const more = "\n\"remote_user\":\"jsmith"
	for name, test := range map[string]struct{ line, raw, trace string }{
		"text":        {"\u00a0{\"stack_trace\":\"ordinary\",\"msg\":\"pin violet\"}" + more, "\u00a0{\"stack_trace\":\"ordinary\",\"msg\":\"pin [secret]\"}\n\"remote_user\":\"[name]", `"remote_user":"[name]`},
		"list":        {`{"stack_trace":["pin violet"],"msg":"x"}` + more, "{\"stack_trace\":[\"pin [secret]\"],\"msg\":\"x\"}\n\"remote_user\":\"[name]", `"remote_user":"[name]`},
		"number":      {`{"stack_trace":7,"msg":"pin violet"}` + more, "{\"stack_trace\":7,\"msg\":\"pin [secret]\"}\n\"remote_user\":\"[name]", `"remote_user":"[name]`},
		"single line": {`{"stack_trace":"at pin violet","msg":"x"}`, `{"stack_trace":"at pin [secret]","msg":"x"}`, "at pin [secret]"},
		"single list": {`{"stack_trace":["pin violet","y"],"msg":"x"}`, `{"stack_trace":["pin [secret]","y"],"msg":"x"}`, "[pin [secret] y]"},
	} {
		entry := ownMasked(t, test.line, formats...)
		if trace := fmt.Sprint(entry.Fields["stack_trace"]); entry.Raw != test.raw || trace != test.trace {
			t.Errorf("%s: raw %q, trace %q", name, entry.Raw, trace)
		}
	}
}

func TestValuesAreHiddenInWhatABuiltInParserReads(t *testing.T) {
	registry := parser.DefaultRegistry
	parser.DefaultRegistry = parser.NewRegistry()
	defer func() { parser.DefaultRegistry = registry }()
	parser.Register(parser.NewNginxAccessParser(nil))
	if err := parser.RegisterCustomParsers(parser.DefaultRegistry, []parser.CustomParserConfig{{Name: "own", Pattern: `/reset/(?P<code_token>\w+)`}}); err != nil {
		t.Fatal(err)
	}
	p, _ := parser.New("auto", parser.DefaultParserOptions())
	entry := maskedLines(t, newJoiner(p, privacy.Default()), `192.0.2.1 - - [26/Dec/2026:10:00:00 +0000] "GET /reset/violet HTTP/1.1" 200 12 "-" "check"`)
	if got := fmt.Sprint(entry.Raw, entry.Message, entry.Fields); entry.Type != models.LogTypeNginx || strings.Contains(got, "violet") {
		t.Errorf("%s: %s", entry.Type, got)
	}
}

func TestARepetitiveLineTakesLittleTimeAndMemory(t *testing.T) {
	for name, test := range map[string]struct {
		cfg  parser.CustomParserConfig
		line string
	}{
		"one long value": {parser.CustomParserConfig{Pattern: `^(?P<password>.*)$`}, strings.Repeat("a@b.co x ", MaxEntryBytes/9)},
		"many values":    {parser.CustomParserConfig{JSONMode: true}, "{\"a\":[" + strings.Repeat(`{"remote_user":"jsmith"},`, 2500) + `"pin violet"]}`},
		"many places":    {parser.CustomParserConfig{JSONMode: true}, `{"u":"pin a","msg":"\n` + strings.Repeat("a@b.co a ", 2000) + strings.Repeat(" a", 9000) + `"}`},
	} {
		test.cfg.Name = "own"
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		start := time.Now()
		ownMasked(t, test.line, test.cfg, parser.CustomParserConfig{Name: "pin", Pattern: `pin (?P<password>\w+)`})
		took := time.Since(start)
		runtime.ReadMemStats(&after)
		if used := (after.TotalAlloc - before.TotalAlloc) >> 20; used > 200 || took > 2*time.Second {
			t.Errorf("%s: %d MB, %v", name, used, took)
		}
	}
}

func TestANameCutAtTheEntryLimitIsHidden(t *testing.T) {
	pad := func(before string) string { // the value starts three bytes before the cut
		return strings.Repeat("x", MaxEntryBytes-cutMarkBytes-3-len(before))
	}
	rest := strings.Repeat("y", 200)
	for name, test := range map[string]struct {
		cfg  parser.CustomParserConfig
		line string
	}{
		"json": {parser.CustomParserConfig{JSONMode: true},
			`{"pad":"` + pad(`{"pad":"","remote_user":"`) + `","remote_user":"jsmith","rest":"` + rest + `"}`},
		"pattern that needs the rest": {parser.CustomParserConfig{Pattern: `^x+ user=(?P<remote_user>\S+) end y+$`},
			pad(" user=") + " user=jsmith end " + rest},
		"optional name": {parser.CustomParserConfig{Pattern: `^x+(?: user=(?P<remote_user>\S+) end)?.*$`},
			pad(" user=") + " user=jsmith end " + rest},
		"end just after the cut": {parser.CustomParserConfig{Pattern: `^user=(?P<remote_user>\S+) x+ end`},
			"user=jsmith " + strings.Repeat("x", MaxEntryBytes) + " end "},
		"name far before the cut": {parser.CustomParserConfig{Pattern: `^user=(?P<remote_user>\S+) x+ end y+$`},
			"user=jsmith " + pad("") + " end " + rest},
	} {
		test.cfg.Name = "own"
		cut := tailer.Line{Text: test.line + strings.Repeat("y", maxLineBytes-len(test.line)), Cut: 5}
		for kind, line := range map[string]tailer.Line{"whole line": {Text: test.line}, "cut line": cut} {
			if kind == "cut line" && name == "json" {
				line.Text = test.line[:len(test.line)-2] + strings.Repeat("y", maxLineBytes-len(test.line)+2)
			}
			for _, cfgs := range [][]parser.CustomParserConfig{{test.cfg}, {{Name: "other", Pattern: `^other$`}, test.cfg}} {
				j := newJoiner(ownParser(t, cfgs...), privacy.Default())
				entry := append(j.add(&line), j.closeAll()...)[0].entry
				if strings.Contains(fmt.Sprint(entry.Raw, entry.Message, entry.Fields), "jsm") {
					t.Errorf("%s, %s, %d formats: the name is left", name, kind, len(cfgs))
				}
				if !strings.HasSuffix(entry.Raw, cutMarkEnd) || len(entry.Raw) > MaxEntryBytes {
					t.Errorf("%s, %s: %d bytes, ends with %q", name, kind, len(entry.Raw), entry.Raw[len(entry.Raw)-50:])
				}
			}
		}
	}
}

func TestANameCutOnALaterLineIsHidden(t *testing.T) {
	name := `"remote_user":"`
	line := strings.Repeat(" ", MaxEntryBytes-cutMarkBytes-3-len(name)-len("{\n")) + name + "jsmith\"" + strings.Repeat(" ", cutMargin+cutMarkBytes)
	entry := ownMasked(t, "{\n"+line, parser.CustomParserConfig{Name: "own", JSONMode: true})
	trace := fmt.Sprint(entry.Fields["stack_trace"])
	if strings.Contains(entry.Raw+trace, "jsm") || !strings.HasSuffix(entry.Raw, cutMarkEnd) || !strings.HasSuffix(trace, cutMarkEnd) {
		t.Errorf("raw ends with %q, trace with %q", entry.Raw[len(entry.Raw)-80:], trace[max(0, len(trace)-80):])
	}
}

func TestNamedValueCutOnALaterLineIsHidden(t *testing.T) {
	const header = "2026-12-26 ERROR failed"
	const second = "  at step one"
	prefixLen := len(header) + 1 + len(second) + 1
	pad := func(before string) string { // the value starts three bytes before the cut
		return strings.Repeat("x", MaxEntryBytes-cutMarkBytes-prefixLen-3-len(before))
	}
	rest := strings.Repeat("y", 200)

	for name, test := range map[string]struct {
		cfg  parser.CustomParserConfig
		line string
		want string // substring that must not remain readable
	}{
		"pattern that needs the rest": {
			cfg:  parser.CustomParserConfig{Pattern: `^x+ user=(?P<remote_user>\S+) end y+$`, StartPattern: `^\d{4}-\d{2}-\d{2}`},
			line: pad(" user=") + " user=jsmith end " + rest,
			want: "jsm",
		},
		"optional name": {
			cfg:  parser.CustomParserConfig{Pattern: `^x+(?: user=(?P<remote_user>\S+) end)?.*$`, StartPattern: `^\d{4}-\d{2}-\d{2}`},
			line: pad(" user=") + " user=jsmith end " + rest,
			want: "jsm",
		},
		"value before cut, end after cut": {
			cfg:  parser.CustomParserConfig{Pattern: `^pin=(?P<password>\S+) x+ end y+$`, StartPattern: `^\d{4}-\d{2}-\d{2}`},
			line: "pin=violet " + pad("pin=violet ") + " end " + rest,
			want: "violet",
		},
		"end in cutMargin of cut line": {
			cfg:  parser.CustomParserConfig{Pattern: `^user=(?P<remote_user>\S+) x+ end y*$`, StartPattern: `^\d{4}-\d{2}-\d{2}`},
			line: "user=jsmith " + strings.Repeat("x", MaxEntryBytes) + " end ",
			want: "jsm",
		},
	} {
		test.cfg.Name = "own"
		tailPad := max(0, maxLineBytes-len(test.line))
		cut := tailer.Line{Text: test.line + strings.Repeat("y", tailPad), Cut: 5}
		for kind, later := range map[string]tailer.Line{"whole line": {Text: test.line}, "cut line": cut} {
			for _, cfgs := range [][]parser.CustomParserConfig{
				{test.cfg},
				{{Name: "header", Pattern: `^\d{4}-\d{2}-\d{2} (?P<level>\w+) (?P<msg>.*)$`, StartPattern: `^\d{4}-\d{2}-\d{2}`}, test.cfg},
			} {
				j := newJoiner(ownParser(t, cfgs...), privacy.Default())
				var done []joined
				done = append(done, j.add(&tailer.Line{Text: header})...)
				done = append(done, j.add(&tailer.Line{Text: second})...)
				done = append(done, j.add(&later)...)
				done = append(done, j.closeAll()...)
				if len(done) != 1 {
					t.Fatalf("%s, %s, %d formats: got %d entries, want 1", name, kind, len(cfgs), len(done))
				}
				entry := done[0].entry
				if strings.Contains(fmt.Sprint(entry.Raw, entry.Message, entry.Fields), test.want) {
					t.Errorf("%s, %s, %d formats: %q is still readable", name, kind, len(cfgs), test.want)
				}
				if !strings.HasSuffix(entry.Raw, cutMarkEnd) || len(entry.Raw) > MaxEntryBytes {
					t.Errorf("%s, %s: %d bytes, ends with %q", name, kind, len(entry.Raw), entry.Raw[max(0, len(entry.Raw)-50):])
				}
			}
		}
	}
}

func TestEarlierCutLaterLineBeforeTrailingLineIsHidden(t *testing.T) {
	// A later line with line.Cut > 0 shrunk by SafeCut in joiner.add leaves room for another line.
	m, err := privacy.New([]privacy.CustomPattern{{Name: "big", Pattern: `BEGIN.+END`, Replacement: "[secret]"}})
	if err != nil {
		t.Fatal(err)
	}
	cfg := parser.CustomParserConfig{
		Name:         "own",
		Pattern:      `^user=(?P<remote_user>\S+) BEGIN.+END$`,
		StartPattern: `^\d{4}-\d{2}-\d{2}`,
	}
	j := newJoiner(ownParser(t, cfg), m)
	cutLine := "user=jsmith BEGIN" + strings.Repeat("x", MaxEntryBytes) + "END"
	j.add(&tailer.Line{Text: "2026-12-26 ERROR failed"})
	j.add(&tailer.Line{Text: cutLine, Cut: 5})
	j.add(&tailer.Line{Text: "  trailing line"})
	done := j.closeAll()
	if len(done) != 1 {
		t.Fatalf("got %d entries, want 1", len(done))
	}
	entry := done[0].entry
	if strings.Contains(fmt.Sprint(entry.Raw, entry.Message, entry.Fields), "jsmith") {
		t.Errorf("jsmith is still readable: raw=%q fields=%v", entry.Raw, entry.Fields)
	}
}

func TestTwoCutLaterLinesFailClosed(t *testing.T) {
	m, err := privacy.New([]privacy.CustomPattern{{Name: "big", Pattern: `BEGIN.+END`, Replacement: "[secret]"}})
	if err != nil {
		t.Fatal(err)
	}
	cfg := parser.CustomParserConfig{
		Name:         "own",
		Pattern:      `^user=(?P<remote_user>\S+) BEGIN.+END$`,
		StartPattern: `^\d{4}-\d{2}-\d{2}`,
	}
	j := newJoiner(ownParser(t, cfg), m)
	cutLine1 := "user=jsmith BEGIN" + strings.Repeat("x", MaxEntryBytes) + "END"
	cutLine2 := "user=alice BEGIN" + strings.Repeat("x", MaxEntryBytes) + "END"
	j.add(&tailer.Line{Text: "2026-12-26 ERROR failed"})
	j.add(&tailer.Line{Text: cutLine1, Cut: 5})
	j.add(&tailer.Line{Text: cutLine2, Cut: 5})
	done := j.closeAll()
	if len(done) != 1 {
		t.Fatalf("got %d entries, want 1", len(done))
	}
	entry := done[0].entry
	if entry.Raw != privacy.Secret || entry.Message != privacy.Secret || len(entry.Fields) != 0 {
		t.Errorf("expected whole entry hidden, got raw=%q msg=%q fields=%v", entry.Raw, entry.Message, entry.Fields)
	}
}

func TestJoinerKeepsNoCutLineWithoutNamedGroups(t *testing.T) {
	longLine := strings.Repeat("x", maxLineBytes)
	tests := []struct {
		name   string
		p      parser.Parser
		masker *privacy.Masker
		want   bool
	}{
		{
			name:   "json only",
			p:      ownParser(t, parser.CustomParserConfig{Name: "json", JSONMode: true}),
			masker: privacy.Default(),
			want:   false,
		},
		{
			name:   "regex without named groups",
			p:      ownParser(t, parser.CustomParserConfig{Name: "plain", Pattern: `^msg=(?P<msg>\w+)$`, StartPattern: `^start`}),
			masker: privacy.Default(),
			want:   false,
		},
		{
			name:   "masking disabled",
			p:      ownParser(t, parser.CustomParserConfig{Name: "pin", Pattern: `pin (?P<password>\w+)`, StartPattern: `^start`}),
			masker: nil,
			want:   false,
		},
		{
			name:   "regex with named group",
			p:      ownParser(t, parser.CustomParserConfig{Name: "pin", Pattern: `pin (?P<password>\w+)`, StartPattern: `^start`}),
			masker: privacy.Default(),
			want:   true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			j := newJoiner(tt.p, tt.masker)
			j.add(&tailer.Line{Text: "start"})
			j.add(&tailer.Line{Text: longLine, Cut: 10})
			var kept bool
			for _, open := range j.open {
				kept = open.cutLine != ""
			}
			if kept != tt.want {
				t.Errorf("cutLine kept = %v, want %v", kept, tt.want)
			}
		})
	}
}

func TestHiddenValuesDoNotOutgrowTheLimit(t *testing.T) {
	line := "pin 1 " + strings.Repeat("x", MaxEntryBytes-len("pin 1 "))
	entry := ownMasked(t, line, parser.CustomParserConfig{Name: "own", Pattern: `^pin (?P<password>\d) .*$`})
	if len(entry.Raw) > MaxEntryBytes || strings.Contains(entry.Raw, "1") {
		t.Errorf("%d bytes: %.20q", len(entry.Raw), entry.Raw)
	}
}
