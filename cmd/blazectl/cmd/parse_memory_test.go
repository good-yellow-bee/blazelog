package cmd

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/good-yellow-bee/blazelog/internal/models"
)

// Entries are printed while the file is read, not collected first.
func TestParsePrintsWhileReading(t *testing.T) {
	for _, format := range []string{"plain", "json"} {
		fifo := filepath.Join(t.TempDir(), "access.log")
		if err := syscall.Mkfifo(fifo, 0o600); err != nil {
			t.Skip(err)
		}
		r, w, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		old := os.Stdout
		os.Stdout = w
		done := make(chan struct{})
		go func() {
			defer close(done)
			rootCmd.SetArgs([]string{"parse", "nginx", fifo, "-o", format})
			defer rootCmd.SetArgs(nil)
			if err := rootCmd.Execute(); err != nil {
				t.Error(err)
			}
			w.Close()
		}()
		first := make(chan struct{})
		drained := make(chan struct{})
		go func() {
			defer close(drained)
			if _, err := r.Read(make([]byte, 1)); err == nil {
				close(first)
			}
			_, _ = io.Copy(io.Discard, r)
		}()

		input, err := os.OpenFile(fifo, os.O_WRONLY, 0)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := input.WriteString(strings.Repeat(accessLine("/a")+"\n", 2000)); err != nil {
			t.Fatal(err)
		}
		select {
		case <-first:
		case <-time.After(10 * time.Second):
			t.Errorf("%s: nothing printed while the file is still being written", format)
		}
		input.Close()
		<-done
		<-drained
		os.Stdout = old
	}
}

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
