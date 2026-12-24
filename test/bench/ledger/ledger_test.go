package ledger

import (
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
)

var now = time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)

func caused(ids ...string) []Caused {
	var out []Caused
	for _, id := range ids {
		out = append(out, Caused{ID: id, Time: now})
	}
	return out
}

func TestCompare(t *testing.T) {
	a, b := ID("t", 1), ID("t", 2)
	once := map[string]Written{a: {1, a + " x"}, b: {1, b + " y"}}
	rowA, rowB := Row{Raw: a + " x", Message: a + " x", Time: now}, Row{Raw: b + " y", Message: b + " y", Time: now}

	tests := []struct {
		name    string
		written map[string]Written
		rows    []Row
		opts    Options
		want    Result
	}{
		{"complete", once, []Row{rowA, rowB}, Options{}, Result{Caused: 2, Written: 2, Read: 2}},
		{"lost", once, []Row{rowA}, Options{}, Result{Caused: 2, Written: 2, Read: 1, Lost: 1}},
		{"doubled", once, []Row{rowA, rowB, rowB, rowB}, Options{}, Result{Caused: 2, Written: 2, Read: 4, Doubled: 2}},
		{"lost and doubled do not cancel out", once, []Row{rowB, rowB}, Options{}, Result{Caused: 2, Written: 2, Read: 2, Lost: 1, Doubled: 1}},
		{"never written is silent, not lost", map[string]Written{a: once[a]}, []Row{rowA}, Options{}, Result{Caused: 2, Written: 1, Read: 1, Silent: 1}},
		{"written twice, read twice", map[string]Written{a: {2, a}, b: once[b]}, []Row{rowA, rowA, rowB}, Options{}, Result{Caused: 2, Written: 3, Read: 3}},
		{"cut text", once, []Row{{Raw: a, Message: a, Time: now}, rowB}, Options{}, Result{Caused: 2, Written: 2, Read: 2, Damaged: 1}},
		{"wrong time", once, []Row{{Raw: a + " x", Message: a + " x", Time: now.Add(time.Hour)}, rowB}, Options{TimeTolerance: time.Second}, Result{Caused: 2, Written: 2, Read: 2, Damaged: 1}},
		{"row without an ID", once, []Row{rowA, rowB, {Raw: "#0 trace"}}, Options{}, Result{Caused: 2, Written: 2, Read: 2, Damaged: 1}},
		{"row with an ID nobody caused", once, []Row{rowA, rowB, {Raw: ID("t", 9)}}, Options{}, Result{Caused: 2, Written: 2, Read: 2, Damaged: 1}},
		{"background row allowed", once, []Row{rowA, rowB, {Raw: "notice"}}, Options{Background: true}, Result{Caused: 2, Written: 2, Read: 2}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := Compare(caused(a, b), tt.written, tt.rows, tt.opts)
			got.Example = ""
			if got != tt.want {
				t.Errorf("got %+v, want %+v", got, tt.want)
			}
		})
	}
}

func TestSameText(t *testing.T) {
	long := strings.Repeat("a", 70_000)
	const mark = " [cut by blazelog: 10000 bytes left out]"
	const worker = "[22-Dec-2026 20:50:04] WARNING: [pool www] child 7 said into stderr: "
	const wrongMark = " [cut by blazelog: 7 bytes left out]"
	entry := "[1] main.ERROR: " + ID("t", 1) + " order 1234 failed [] []"
	message := ID("t", 1) + " order 1234 failed"
	const json = `{"message":"Za\u017c\u00f3\u0142\u0107 \ud83d\ude00 \"a\" b\/c","trace":"#0 a\n#1 b"}`

	tests := []struct {
		name    string
		written string
		row     Row
		want    bool
	}{
		{"trace in raw", "head\n#0 a\n\n#1 b", Row{Raw: "head\n#0 a\n\n#1 b", Message: "head"}, true},
		{"trace also in its field", "head\n#0 a\n#1 b", Row{Raw: "head\n#0 a\n#1 b", Message: "head", Trace: "#0 a\n#1 b"}, true},
		{"trace only in its field", "head\n#0 a", Row{Raw: "head", Message: "head", Trace: "#0 a"}, false},
		{"Apache codes", `[client 192.0.2.1:5] ` + ID("t", 1) + ` za\xc5\xbc "a\\b"\n#0 x\n#1 y`, Row{Raw: `[client 192.0.2.1:5] ` + ID("t", 1) + ` za\xc5\xbc "a\\b"\n#0 x\n#1 y`, Message: ID("t", 1) + ` zaż "a\b"`, Trace: "#0 x\n#1 y"}, true},
		{"Apache codes, trace cut", `[client 192.0.2.1:5] ` + ID("t", 1) + ` za\xc5\xbc\n#0 x\n#1 y`, Row{Raw: `[client 192.0.2.1:5] ` + ID("t", 1) + ` za\xc5\xbc\n#0 x\n#1 y`, Message: ID("t", 1) + " zaż", Trace: "#0 x"}, false},
		{"client taken out", "[pid 1] (13)Denied: [client 192.0.2.1:5] AH1: " + ID("t", 1), Row{Raw: "[pid 1] (13)Denied: [client 192.0.2.1:5] AH1: " + ID("t", 1), Message: "(13)Denied: AH1: " + ID("t", 1)}, true},
		{"wrapped by PHP-FPM", worker + `"PHP message: ` + ID("t", 1) + "\"\n" + worker + `"#0 a"`, Row{Raw: worker + `"PHP message: ` + ID("t", 1) + "\"\n" + worker + `"#0 a"`, Message: ID("t", 1), Trace: "#0 a"}, true},
		{"wrapped by PHP-FPM, foreign trace", worker + `"PHP message: ` + ID("t", 1) + "\"\n" + worker + `"#0 a"`, Row{Raw: worker + `"PHP message: ` + ID("t", 1) + "\"\n" + worker + `"#0 a"`, Message: ID("t", 1), Trace: "#0 b"}, false},
		{"HTML codes", "[1] x: " + ID("t", 1) + " Za&oacute;\nb&oacute;", Row{Raw: "[1] x: " + ID("t", 1) + " Za&oacute;\nb&oacute;", Message: ID("t", 1) + " Zaó", Trace: "bó"}, true},
		{"trace missing", "head\n#0 a", Row{Raw: "head", Message: "head"}, false},
		{"foreign line in raw", "head\n#0 a", Row{Raw: "head\n#0 a\n#0 other", Message: "head"}, false},
		{"foreign line in the trace", "head\n#0 a", Row{Raw: "head\n#0 a", Message: "head", Trace: "#0 a\n#0 other"}, false},
		{"trace in another order", "head\n#0 a\n#1 b", Row{Raw: "head\n#0 a\n#1 b", Message: "head", Trace: "#1 b\n#0 a"}, false},
		{"repeated line lost", "head\n#0 a\n#0 a", Row{Raw: "head\n#0 a", Message: "head"}, false},
		{"lines in another order", "head\n#0 a\n#1 b", Row{Raw: "head\n#1 b\n#0 a", Message: "head"}, false},
		{"text stored twice", "head\n#0 a", Row{Raw: "head\n#0 a\nhead\n#0 a", Message: "head"}, false},
		{"indentation lost", "head\n  #0 a", Row{Raw: "head\n#0 a", Message: "head"}, false},

		{"trace field cut after a frame", "head\n#0 a\n#1 b", Row{Raw: "head\n#0 a\n#1 b", Message: "head", Trace: "#0 a"}, false},
		{"trace field cut inside a frame", "head\n#0 abc", Row{Raw: "head\n#0 abc", Message: "head", Trace: "#0 a"}, false},
		{"trace field with a frame left out", "head\n#0 a\n#1 b\n#2 c", Row{Raw: "head\n#0 a\n#1 b\n#2 c", Message: "head", Trace: "#0 a\n#2 c"}, false},
		{"trace field without its first frame", "head\n#0 a\n#1 b", Row{Raw: "head\n#0 a\n#1 b", Message: "head", Trace: "#1 b"}, false},
		{"trace from an escaped line", `head\nStack trace:\n#0 a\n#1 b`, Row{Raw: `head\nStack trace:\n#0 a\n#1 b`, Message: `head\nStack trace:\n#0 a\n#1 b`, Trace: "#0 a\n#1 b"}, true},
		{"trace from a JSON list", `head {"backtrace":["#0 a","#1 b"]}`, Row{Raw: `head {"backtrace":["#0 a","#1 b"]}`, Message: "head", Trace: "#0 a\n#1 b"}, true},
		{"trace from an escaped line, without its first frame", `head\nStack trace:\n#0 abc\n#1 b`, Row{Raw: `head\nStack trace:\n#0 abc\n#1 b`, Message: `head\nStack trace:\n#0 abc\n#1 b`, Trace: "#1 b"}, false},
		{"trace from an escaped line, without its last frame", `head\nStack trace:\n#0 abc\n#1 b`, Row{Raw: `head\nStack trace:\n#0 abc\n#1 b`, Message: `head\nStack trace:\n#0 abc\n#1 b`, Trace: "#0 abc"}, false},
		{"trace from an escaped line, cut inside a frame", `head\nStack trace:\n#0 abc\n#1 b`, Row{Raw: `head\nStack trace:\n#0 abc\n#1 b`, Message: `head\nStack trace:\n#0 abc\n#1 b`, Trace: "#0 a"}, false},
		{"trace from a JSON list, without its first frame", `head {"backtrace":["#0 abc","#1 b"]}`, Row{Raw: `head {"backtrace":["#0 abc","#1 b"]}`, Message: `head {"backtrace":["#0 abc","#1 b"]}`, Trace: "#1 b"}, false},
		{"trace from a JSON list, without its last frame", `head {"backtrace":["#0 abc","#1 b"]}`, Row{Raw: `head {"backtrace":["#0 abc","#1 b"]}`, Message: `head {"backtrace":["#0 abc","#1 b"]}`, Trace: "#0 abc"}, false},
		{"trace from a JSON list, cut inside a frame", `head {"backtrace":["#0 abc","#1 b"]}`, Row{Raw: `head {"backtrace":["#0 abc","#1 b"]}`, Message: `head {"backtrace":["#0 abc","#1 b"]}`, Trace: "#0 a"}, false},
		{"trace from a JSON list with other lines", `head {"backtrace":["","#0 a","#1 {main}","thrown"]}`, Row{Raw: `head {"backtrace":["","#0 a","#1 {main}","thrown"]}`, Message: "head", Trace: "#0 a\n#1 {main}\nthrown"}, true},
		{"trace from a JSON text with indented frames", `{"m":"head","trace":"  #0 a\n  #1 b"}`, Row{Raw: `{"m":"head","trace":"  #0 a\n  #1 b"}`, Message: "head", Trace: "  #0 a\n  #1 b"}, true},
		{"trace line as message behind a colon", "head\nStack trace:\n#0 a", Row{Raw: "head\nStack trace:\n#0 a", Message: "#0 a"}, false},
		{"trace line as message", "head\n#0 a", Row{Raw: "head\n#0 a", Message: "#0 a"}, false},
		{"trace before a quotation mark", "head {\"x\n#0 a\n#1 b\"} []", Row{Raw: "head {\"x\n#0 a\n#1 b\"} []", Message: "head", Trace: "#0 a\n#1 b"}, true},

		{"whole message", entry, Row{Raw: entry, Message: message}, true},
		{"empty message", entry, Row{Raw: entry}, false},
		{"message of another entry", entry, Row{Raw: entry, Message: ID("t", 2) + " order 1234 failed"}, false},
		{"message without the ID", entry, Row{Raw: entry, Message: "order 1234 failed"}, false},
		{"message cut at a space", entry, Row{Raw: entry, Message: ID("t", 1) + " order"}, false},
		{"message cut inside digits", entry, Row{Raw: entry, Message: ID("t", 1) + " order 12"}, false},
		{"message stored twice", entry, Row{Raw: entry, Message: message + " " + message}, false},
		{"message with a word left out", entry, Row{Raw: entry, Message: ID("t", 1) + " failed"}, false},
		{"message without its start", "[1] main.ERROR: order 1234 failed [] []", Row{Raw: "[1] main.ERROR: order 1234 failed [] []", Message: "failed"}, false},
		{"context as message", "[1] main.ERROR: order 1234 failed [] []", Row{Raw: "[1] main.ERROR: order 1234 failed [] []", Message: "[]"}, false},
		{"unrelated message", "one two", Row{Raw: "one two", Message: "three"}, false},
		{"words of the entry, whole at the second place", "a b c: a b", Row{Raw: "a b c: a b", Message: "a b"}, true},
		{"message built by the parser", `192.0.2.4 "GET /a HTTP/1.1" 500 12`, Row{Raw: `192.0.2.4 "GET /a HTTP/1.1" 500 12`, Message: "GET /a 500"}, true},
		{"message built from a broken request", `192.0.2.4 - - [1] "GARBAGE" 400 527 "-" "-"`, Row{Raw: `192.0.2.4 - - [1] "GARBAGE" 400 527 "-" "-"`, Message: "GARBAGE 400"}, true},
		{"message built by the parser, status changed", `192.0.2.4 "GET /a HTTP/1.1" 500 12`, Row{Raw: `192.0.2.4 "GET /a HTTP/1.1" 500 12`, Message: "GET /a 12"}, false},
		{"message before the place in the code", "[1] boom in /a.php:3", Row{Raw: "[1] boom in /a.php:3", Message: "boom"}, true},
		{"message cut before a bracket", "[1] main.ERROR: stock of [sku-1] is low [] []", Row{Raw: "[1] main.ERROR: stock of [sku-1] is low [] []", Message: "stock of"}, false},
		{"message cut before a brace", `[1] main.ERROR: path {id} is bad {"a":1} []`, Row{Raw: `[1] main.ERROR: path {id} is bad {"a":1} []`, Message: "path"}, false},
		{"message before a context with line breaks", "[1] main.ERROR: boom {\"e\":\"a\nb\"} []", Row{Raw: "[1] main.ERROR: boom {\"e\":\"a\nb\"} []", Message: "boom"}, true},
		{"message from JSON", json, Row{Raw: json, Message: `Zażółć 😀 "a" b/c`, Trace: "#0 a\n#1 b"}, true},
		{"message from JSON, cut", json, Row{Raw: json, Message: "Zażółć"}, false},

		{"Polish text changed", "zażółć", Row{Raw: "zazolc", Message: "zazolc"}, false},
		{"cut inside a letter", "zażółć", Row{Raw: "za\xc5", Message: "za\xc5"}, false},
		{"only the message cut inside a letter", "zażółć", Row{Raw: "zażółć", Message: "za\xc5"}, false},
		{"only the message cut inside a word", "[1] zażółć []", Row{Raw: "[1] zażółć []", Message: "zażół"}, false},

		{"other encoding, converted", "za\xbf\xf3\xb3\xe6 end", Row{Raw: "zażółć end", Message: "zażółć end"}, true},
		{"other encoding, replaced", "za\xbf\xf3\xb3\xe6 end", Row{Raw: "za\uFFFD\uFFFD end", Message: "za\uFFFD\uFFFD end"}, true},
		{"other encoding, letters left out", "za\xbf\xf3\xb3\xe6 end", Row{Raw: "za end", Message: "za end"}, false},
		{"other encoding, cut", "za\xbf\xf3\xb3\xe6 end", Row{Raw: "za\uFFFD", Message: "za\uFFFD"}, false},

		{"cut with a mark", long, Row{Raw: long[:60_000] + mark, Message: long[:60_000] + mark}, true},
		{"cut with a mark, wrong number", long, Row{Raw: long[:60_000] + wrongMark, Message: long[:60_000] + wrongMark}, false},
		{"cut with a mark, much too early", long, Row{Raw: long[:1000] + " [cut by blazelog: 69000 bytes left out]", Message: long[:1000]}, false},
		{"cut with a mark, over the limit", long, Row{Raw: long + mark, Message: long + mark}, false},
		{"cut with a mark, other text", long, Row{Raw: "b" + long[:60_000] + mark, Message: long[:60_000] + mark}, false},
		{"cut without a mark", long, Row{Raw: long[:60_000], Message: long[:60_000]}, false},
		{"short text cut with a mark", "one two", Row{Raw: "one" + mark, Message: "one" + mark}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := SameText(tt.written, &tt.row); got != tt.want {
				t.Errorf("got %v, want %v", got, tt.want)
			}
		})
	}
}

func TestScanFile(t *testing.T) {
	a, b := ID("t", 1), ID("t", 2)
	path := filepath.Join(t.TempDir(), "x.txt")
	content := "[1] " + a + "\r\n#0 " + a + "\n[1] " + b // the last line has no line end
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}

	found := map[string]Written{}
	if err := ScanFile(path, regexp.MustCompile(`^\[`), found); err != nil {
		t.Fatal(err)
	}
	if got := found[a]; got.Count != 1 || got.Text != "[1] "+a+"\n#0 "+a {
		t.Errorf("multi-line entry: %+v", got)
	}
	if got := found[b]; got.Count != 1 {
		t.Errorf("last entry: %+v", got)
	}
}

func TestLoadKnown(t *testing.T) {
	path := filepath.Join(t.TempDir(), "known.txt")
	load := func(s string) (map[string][]string, error) {
		if err := os.WriteFile(path, []byte(s), 0o600); err != nil {
			t.Fatal(err)
		}
		return LoadKnown(path)
	}
	known, err := load("# comment\none lost\n\ntwo lost doubled # why\nthree\n")
	want := map[string][]string{"one": {"lost"}, "two": {"lost", "doubled"}, "three": {}}
	if err != nil || !maps.EqualFunc(known, want, slices.Equal) {
		t.Errorf("got %v, %v", known, err)
	}
	if _, err := load("one\none\n"); err == nil || !strings.Contains(err.Error(), "twice") {
		t.Errorf("a repeated name must be refused, got %v", err)
	}
}

func TestCheckKinds(t *testing.T) {
	for _, tt := range []struct {
		kinds []string
		ok    bool
	}{{[]string{"lost", "damaged"}, true}, {nil, false}, {[]string{"gone"}, false}} {
		if err := CheckKinds(map[string][]string{"one": tt.kinds}); (err == nil) != tt.ok {
			t.Errorf("%v: got %v", tt.kinds, err)
		}
	}
}

func TestVerdict(t *testing.T) {
	tests := []struct {
		name     string
		res      Result
		expected []string
		verdict  string
		red      bool
	}{
		{"complete", Result{}, nil, "ok", false},
		{"fails, not listed", Result{Lost: 1}, nil, "FAILED", true},
		{"fails as listed", Result{Lost: 1, Read: 1}, []string{"lost"}, "known failure", false},
		{"fails in one of the listed ways", Result{Doubled: 1}, []string{"lost", "doubled"}, "known failure", false},
		{"fails in another way than listed", Result{Doubled: 1}, []string{"lost"}, "FAILED", true},
		{"fails as listed and in another way", Result{Lost: 1, Read: 1, Damaged: 1}, []string{"lost"}, "FAILED", true},
		{"loses everything, listed as lost", Result{Lost: 1}, []string{"lost"}, "FAILED", true},
		{"loses everything as listed", Result{Lost: 1}, []string{"lost-all"}, "known failure", false},
		{"loses everything and stores something else", Result{Lost: 1, Damaged: 1}, []string{"lost-all"}, "FAILED", true},
		{"loses less than listed", Result{Lost: 1, Read: 1}, []string{"lost-all"}, "known failure", false},
		{"passes, but is listed", Result{}, []string{"lost"}, "PASSES, take it off the list", true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if verdict, red := Verdict(tt.res, tt.expected); verdict != tt.verdict || red != tt.red {
				t.Errorf("got %q, %v", verdict, red)
			}
		})
	}
}
