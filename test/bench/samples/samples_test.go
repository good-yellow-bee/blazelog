// Package samples reads captured log files through the agent's own collector.
package samples

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/good-yellow-bee/blazelog/internal/agent"
	"github.com/good-yellow-bee/blazelog/internal/models"
	"github.com/good-yellow-bee/blazelog/test/bench/ledger"
)

// expected describes a sample: which lines form an entry and what the agent should make of it.
type expected struct {
	Type    string `json:"type"`           // source type in the agent's settings
	Zone    string `json:"zone,omitempty"` // zone of the program, when the log does not name it
	Entries []struct {
		Lines [2]int     `json:"lines"` // first and last line, from 1
		Time  *time.Time `json:"time,omitempty"`
		Level string     `json:"level,omitempty"`
		Class string     `json:"class,omitempty"` // of the outer exception
		File  string     `json:"file,omitempty"`
		Line  int        `json:"line,omitempty"`
	} `json:"entries"`
}

func TestSamples(t *testing.T) {
	files, err := filepath.Glob("*.txt")
	if err != nil {
		t.Fatal(err)
	}
	known, err := ledger.LoadKnown("known-failures.list")
	if err != nil {
		t.Fatal(err)
	}
	for name, words := range known {
		if len(words) > 0 {
			t.Fatalf("known-failures.list: unexpected text behind %s: %v", name, words)
		}
	}
	checks := 0
	for _, file := range files {
		name := strings.TrimSuffix(file, ".txt")
		for _, result := range checkSample(t, name) {
			checks++
			full := name + "/" + result.check
			_, listed := known[full]
			delete(known, full)
			t.Run(full, func(t *testing.T) {
				switch {
				case result.err == nil && listed:
					t.Error("passes now, take it off known-failures.list")
				case result.err != nil && listed:
					t.Skipf("known failure: %v", result.err)
				case result.err != nil:
					t.Error(result.err)
				}
			})
		}
	}
	if checks == 0 {
		t.Fatal("no samples found")
	}
	for name := range known {
		t.Errorf("known-failures.list names an unknown check: %s", name)
	}
}

type checkResult struct {
	check string
	err   error
}

func checkSample(t *testing.T, name string) []checkResult {
	t.Helper()
	text, err := os.ReadFile(name + ".txt")
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(name + ".json")
	if err != nil {
		t.Fatal(err)
	}
	var want expected
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&want); err != nil {
		t.Fatalf("%s.json: %v", name, err)
	}
	if len(want.Entries) == 0 {
		t.Fatalf("%s.json lists no entries", name)
	}

	got := collect(t, want.Type, want.Zone, name+".txt")
	lines := strings.Split(strings.ReplaceAll(string(text), "\r\n", "\n"), "\n")

	// One result per check, holding the first difference.
	names := []string{"entries"}
	errs := map[string]error{"entries": nil}
	compare := func(check string, wanted bool, ok bool, format string, args ...any) {
		if !wanted {
			return
		}
		if _, seen := errs[check]; !seen {
			names = append(names, check)
			errs[check] = nil
		}
		if errs[check] == nil && !ok {
			errs[check] = fmt.Errorf(format, args...)
		}
	}
	compare("entries", true, len(got) == len(want.Entries), "got %d entries, want %d", len(got), len(want.Entries))
	for _, w := range want.Entries {
		first := lines[w.Lines[0]-1]
		entry := take(&got, first)
		found := entry != nil
		if !found {
			entry = &models.LogEntry{}
		}
		text := strings.Join(lines[w.Lines[0]-1:w.Lines[1]], "\n")
		compare("entries", true, found && ledger.SameText(text, row(entry)), "lines %v: found %v, text %q", w.Lines, found, entry.Raw)
		if w.Time != nil {
			compare("time", true, found && entry.Timestamp.Truncate(time.Millisecond).Equal(w.Time.Truncate(time.Millisecond)),
				"line %d: got %s, want %s", w.Lines[0], entry.Timestamp.UTC(), w.Time)
		}
		compare("level", w.Level != "", string(entry.Level) == w.Level, "line %d: got %q, want %q", w.Lines[0], entry.Level, w.Level)
		origin := fmt.Sprint(entry.Fields["exception_class"], " ", entry.Fields["exception_file"], " ", entry.Fields["exception_line"])
		compare("origin", w.Class != "", origin == fmt.Sprint(w.Class, " ", w.File, " ", w.Line),
			"line %d: got %s, want %s %s:%d", w.Lines[0], origin, w.Class, w.File, w.Line)
	}

	var results []checkResult
	for _, check := range names {
		results = append(results, checkResult{check, errs[check]})
	}
	return results
}

// collect reads the whole file as the agent does with a source of this type.
func collect(t *testing.T, typ, zone, file string) []*models.LogEntry {
	t.Helper()
	path, err := filepath.Abs(file)
	if err != nil {
		t.Fatal(err)
	}
	location, err := time.LoadLocation(zone)
	if err != nil {
		t.Fatal(err)
	}
	masking := false // the samples are compared word for word
	c, err := agent.NewCollector(&agent.SourceConfig{Name: "sample", Type: typ, Path: path, Location: location, Masking: &masking}, nil, nil)
	if err != nil {
		t.Fatalf("%s: %v", file, err)
	}
	defer c.Stop()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := c.Start(ctx); err != nil {
		t.Fatalf("%s: %v", file, err)
	}
	var entries []*models.LogEntry
	for e := range c.Entries() {
		entries = append(entries, e)
	}
	if err := ctx.Err(); err != nil {
		t.Fatalf("%s: %v", file, err)
	}
	return entries
}

// take returns the first entry with this first line and removes it, so that repeated lines need as many entries.
func take(entries *[]*models.LogEntry, first string) *models.LogEntry {
	for i, e := range *entries {
		if head, _, _ := strings.Cut(e.Raw, "\n"); head == first {
			*entries = slices.Delete(*entries, i, i+1)
			return e
		}
	}
	return nil
}

func row(e *models.LogEntry) *ledger.Row {
	r := &ledger.Row{Raw: e.Raw, Message: e.Message}
	r.Trace, _ = e.Fields["stack_trace"].(string)
	for _, v := range e.Fields {
		if s, ok := v.(string); ok {
			r.Extra = append(r.Extra, s)
		}
	}
	return r
}
