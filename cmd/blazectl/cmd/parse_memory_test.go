package cmd

import (
	"bufio"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"text/tabwriter"

	"github.com/good-yellow-bee/blazelog/internal/models"
)

// The JSON written entry by entry is the JSON of the whole list.
func TestParseJSONListIsUnchanged(t *testing.T) {
	file := writeLog(t, accessLine("/a"), accessLine("/<b>&c"))
	out, err := runCLI(t, "parse", "nginx", file, "-o", "json")
	if err != nil {
		t.Fatal(err)
	}
	var entries []*models.LogEntry
	if err := json.Unmarshal([]byte(out), &entries); err != nil || len(entries) != 2 {
		t.Fatal(err, out)
	}
	want, err := json.MarshalIndent(entries, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if out != string(want)+"\n" {
		t.Errorf("layout changed:\n%s\nwant:\n%s", out, want)
	}
}

func TestParseBoundsOneEntry(t *testing.T) {
	long := strings.Repeat("a", 1<<20)
	lines := []string{"[2026-01-02T15:04:05.000000+00:00] main.ERROR: boom [] []"}
	for range 20 {
		lines = append(lines, long)
	}
	lines = append(lines, "[2026-01-02T15:04:06.000000+00:00] main.INFO: next [] []")
	file := writeLog(t, lines...)
	out, stderr, err := runStderr(t, "parse", "magento", file, "-o", "json")
	if err != nil {
		t.Fatal(err)
	}
	var entries []*models.LogEntry
	if err := json.Unmarshal([]byte(out), &entries); err != nil || len(entries) != 2 {
		t.Fatal(err, len(entries))
	}
	if len(entries[0].Raw) > 16<<20 || entries[0].Fields["truncated"] != true || entries[1].Fields["truncated"] != nil {
		t.Errorf("%d bytes kept, truncated %v", len(entries[0].Raw), entries[0].Fields["truncated"])
	}
	if !strings.Contains(stderr, "line 1") {
		t.Errorf("no warning: %q", stderr)
	}
}

func TestParseWarnsOfATruncatedEntryThatDoesNotParse(t *testing.T) {
	lines := []string{"[99-Jan-2026 10:00:00 UTC] PHP Warning:  boom"}
	for range 20 {
		lines = append(lines, strings.Repeat("a", 1<<20))
	}
	out, stderr, err := runStderr(t, "parse", "php", writeLog(t, lines...), "-o", "json")
	if err != nil || out != "[]\n" || !strings.Contains(stderr, "line 1") {
		t.Errorf("%v: %q, %q", err, out, stderr)
	}
}

func TestAnalyzeBoundsOneEntry(t *testing.T) {
	long := strings.Repeat("a", 1<<20)
	lines := []string{"[2026-01-02T15:04:05.000000+00:00] main.ERROR: boom [] []"}
	for range 20 {
		lines = append(lines, long)
	}
	out, err := runCLI(t, "analyze", writeLog(t, lines...), "--parser", "magento", "-o", "plain")
	if err != nil || !strings.Contains(out, "Entries: 1 | Errors: 1") {
		t.Errorf("%v: %q", err, out)
	}
}

func TestParseLimit(t *testing.T) {
	file := writeLog(t, accessLine("/a"), accessLine("/b"), accessLine("/c"))
	for limit, want := range map[string]int{"2": 2, "0": 3, "-1": 3} {
		out, err := runCLI(t, "parse", "nginx", file, "--limit", limit, "-o", "plain")
		if err != nil || strings.Count(out, "\n") != want {
			t.Errorf("--limit %s: %v: %q", limit, err, out)
		}
	}
}

func TestOutputIntoTheParsedFileIsRecognized(t *testing.T) {
	path := writeLog(t, accessLine("/a"))
	open := func(path string) *os.File {
		f, err := os.OpenFile(path, os.O_APPEND|os.O_RDWR, 0)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { f.Close() })
		return f
	}
	if !writesInto(open(path), open(path)) || writesInto(open(writeLog(t, "other")), open(path)) {
		t.Error("the same file is not told apart from another")
	}
}

func TestParseReportsUnwrittenOutput(t *testing.T) {
	printer := newEntryPrinter()
	printer.out = bufio.NewWriterSize(fullDisk{}, 16)
	printer.table = tabwriter.NewWriter(printer.out, 0, 0, 2, ' ', 0)
	printer.print(models.NewLogEntry())
	if err := printer.finish(); err == nil || !printer.failed() {
		t.Errorf("finish() = %v, failed() = %v", err, printer.failed())
	}
}
