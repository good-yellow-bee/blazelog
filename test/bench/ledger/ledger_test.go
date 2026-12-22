package ledger

import (
	"os"
	"path/filepath"
	"regexp"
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
	rowA, rowB := Row{Raw: a + " x", Time: now}, Row{Raw: b + " y", Time: now}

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
		{"cut text", once, []Row{{Raw: a, Time: now}, rowB}, Options{}, Result{Caused: 2, Written: 2, Read: 2, Damaged: 1}},
		{"wrong time", once, []Row{{Raw: a + " x", Time: now.Add(time.Hour)}, rowB}, Options{TimeTolerance: time.Second}, Result{Caused: 2, Written: 2, Read: 2, Damaged: 1}},
		{"row without an ID", once, []Row{rowA, rowB, {Raw: "#0 trace"}}, Options{}, Result{Caused: 2, Written: 2, Read: 2, Damaged: 1}},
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
	mark := " [cut by blazelog: 69000 bytes left out]"
	tests := []struct {
		name    string
		written string
		row     Row
		want    bool
	}{
		{"trace in raw", "head\n#0 a\n\n#1 b", Row{Raw: "head\n#0 a\n\n#1 b"}, true},
		{"trace in a field", "head\n#0 a", Row{Raw: "head", Extra: []string{"#0 a"}}, true},
		{"trace missing", "head\n#0 a", Row{Raw: "head"}, false},
		{"trace of another entry", "head\n#0 a", Row{Raw: "head\n#0 a\n#0 other"}, false},
		{"Polish text", "zażółć", Row{Raw: "zażółć"}, true},
		{"Polish text changed", "zażółć", Row{Raw: "zazolc"}, false},
		{"cut inside a letter", "zażółć", Row{Raw: "za\xc5"}, false},
		{"only the message cut inside a letter", "zażółć", Row{Raw: "zażółć", Message: "za\xc5"}, false},
		{"only the message cut inside a word", "[1] zażółć []", Row{Raw: "[1] zażółć []", Message: "zażół"}, false},
		{"whole message", "[1] zażółć []", Row{Raw: "[1] zażółć []", Message: "zażółć"}, true},
		{"other encoding, converted", "za\xbf\xf3\xb3\xe6 end", Row{Raw: "zażółć end"}, true},
		{"other encoding, replaced", "za\xbf\xf3\xb3\xe6 end", Row{Raw: "za\uFFFD\uFFFD end"}, true},
		{"cut with a mark", long, Row{Raw: long[:1000] + mark, Message: long[:900] + mark}, true},
		{"cut with a mark, other text", long, Row{Raw: "b" + long[:1000] + mark}, false},
		{"short text cut with a mark", "one two", Row{Raw: "one" + mark}, false},
		{"other encoding, cut", "za\xbf\xf3\xb3\xe6 end", Row{Raw: "za"}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := SameText(tt.written, tt.row); got != tt.want {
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
	write := func(s string) {
		if err := os.WriteFile(path, []byte(s), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("# comment\none\n\ntwo # why\n")
	known, err := LoadKnown(path)
	if err != nil || len(known) != 2 || !known["one"] || !known["two"] {
		t.Errorf("got %v, %v", known, err)
	}
	write("one\none\n")
	if _, err := LoadKnown(path); err == nil || !strings.Contains(err.Error(), "twice") {
		t.Errorf("a repeated name must be refused, got %v", err)
	}
}
