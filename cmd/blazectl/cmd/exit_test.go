package cmd

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// runStderr runs the command and also returns what it printed to standard error.
func runStderr(t *testing.T, args ...string) (stdout, stderr string, err error) {
	t.Helper()
	r, w, pipeErr := os.Pipe()
	if pipeErr != nil {
		t.Fatal(pipeErr)
	}
	old := os.Stderr
	os.Stderr = w
	printed := make(chan string)
	go func() {
		data, _ := io.ReadAll(r)
		printed <- string(data)
	}()
	stdout, err = runCLI(t, args...)
	os.Stderr = old
	w.Close()
	return stdout, <-printed, err
}

func unreadableLog(t *testing.T) string {
	t.Helper()
	path := writeLog(t, accessLine("/a"))
	if err := os.Chmod(path, 0); err != nil {
		t.Fatal(err)
	}
	if f, err := os.Open(path); err == nil {
		f.Close()
		t.Skip("this user can read any file")
	}
	return path
}

func TestAnalyzeFailsWhenTheReportIsIncomplete(t *testing.T) {
	good := writeLog(t, accessLine("/a"))
	missing := filepath.Join(t.TempDir(), "gone.log")
	unknown := writeLog(t, "no known format")
	dangling := filepath.Join(filepath.Dir(good), "gone.log")
	if err := os.Symlink(missing, dangling); err != nil {
		t.Fatal(err)
	}
	tooLong := writeLog(t, accessLine("/a"), strings.Repeat("a", 17<<20))
	for name, args := range map[string]func(*testing.T) []string{
		"missing path":    func(*testing.T) []string { return []string{good, missing} },
		"dangling link":   func(*testing.T) []string { return []string{filepath.Join(filepath.Dir(good), "*.log")} },
		"unknown format":  func(*testing.T) []string { return []string{good, unknown} },
		"unknown parser":  func(*testing.T) []string { return []string{good, "--parser", "nope"} },
		"unreadable file": func(t *testing.T) []string { return []string{good, unreadableLog(t)} },
		"read error":      func(*testing.T) []string { return []string{good, tooLong} },
		"bad pattern":     func(*testing.T) []string { return []string{good, "["} },
	} {
		t.Run(name, func(t *testing.T) {
			files := args(t)
			for _, mode := range [][]string{{"-o", "plain"}, {"-o", "json"}, {"--export", "csv"}} {
				stdout, stderr, err := runStderr(t, append(append([]string{"analyze"}, files...), mode...)...)
				if err == nil || !strings.Contains(stderr, "Warning: ") || stdout == "" {
					t.Errorf("%v: err = %v, stderr = %q, stdout = %q", mode, err, stderr, stdout)
				}
				if name == "read error" && !strings.Contains(stderr, tooLong) {
					t.Errorf("%v: the file is not named: %q", mode, stderr)
				}
			}
		})
	}
}

func TestAnalyzeFailsOnUnreadableDirectoryUnderWildcard(t *testing.T) {
	root := t.TempDir()
	for _, dir := range []string{"open", "closed"} {
		if err := os.Mkdir(filepath.Join(root, dir), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, dir, "access.log"), []byte(accessLine("/a")+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	closed := filepath.Join(root, "closed")
	if err := os.Chmod(closed, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(closed, 0o700) })
	if _, err := os.ReadDir(closed); err == nil {
		t.Skip("this user can read any directory")
	}
	for _, name := range []string{"access.log", "*.log"} {
		_, stderr, err := runStderr(t, "analyze", filepath.Join(root, "*", name), "-o", "plain")
		if err == nil || !strings.Contains(stderr, closed) {
			t.Errorf("%s: err = %v, stderr = %q", name, err, stderr)
		}
	}
}

func TestAnalyzeFailsOnUnreadableDirectoryFurtherUp(t *testing.T) {
	root := t.TempDir()
	for _, dir := range []string{"open/logs", "closed/logs"} {
		if err := os.MkdirAll(filepath.Join(root, dir), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, dir, "access.log"), []byte(accessLine("/a")+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	closed := filepath.Join(root, "closed")
	if err := os.Chmod(closed, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(closed, 0o700) })
	if _, err := os.ReadDir(closed); err == nil {
		t.Skip("this user can read any directory")
	}
	_, stderr, err := runStderr(t, "analyze", filepath.Join(root, "*", "*", "access.log"), "-o", "plain")
	if err == nil || !strings.Contains(stderr, closed) {
		t.Errorf("err = %v, stderr = %q", err, stderr)
	}
}

func TestAnalyzeAcceptsEmptyFiles(t *testing.T) {
	good := writeLog(t, accessLine("/a"))
	for _, content := range []string{"", "\n\n"} {
		empty := filepath.Join(t.TempDir(), "rotated.log")
		if err := os.WriteFile(empty, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, stderr, err := runStderr(t, "analyze", good, empty, "-o", "plain"); err != nil || !strings.Contains(stderr, "file is empty") {
			t.Errorf("%q: err = %v, stderr = %q", content, err, stderr)
		}
	}
}

func TestInterruptedAnalysisFails(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	analyzeCmd.SetContext(ctx)
	t.Cleanup(func() { analyzeCmd.SetContext(context.Background()) })
	_, err := runCLI(t, "analyze", writeLog(t, accessLine("/a")))
	if err == nil || !strings.Contains(err.Error(), "interrupted") {
		t.Errorf("err = %v", err)
	}
}

func TestTailWithoutFollowFailsOnUnreadableFile(t *testing.T) {
	good := writeLog(t, accessLine("/a"))
	bad := unreadableLog(t)
	stdout, stderr, err := runStderr(t, "tail", good, bad, "--follow=false")
	if err == nil || !strings.Contains(stderr, bad) || !strings.Contains(stdout, "GET /a") {
		t.Errorf("err = %v, stderr = %q, stdout = %q", err, stderr, stdout)
	}
}

func TestTailReadsNamedFileInUnlistableDirectory(t *testing.T) {
	good := writeLog(t, accessLine("/a"))
	dir := filepath.Dir(good)
	if err := os.Chmod(dir, 0o100); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	stdout, stderr, err := runStderr(t, "tail", good, "--follow=false")
	if err != nil || !strings.Contains(stdout, "GET /a") {
		t.Errorf("err = %v, stderr = %q, stdout = %q", err, stderr, stdout)
	}
}

func TestParseJSONIsAlwaysJSON(t *testing.T) {
	for name, c := range map[string]struct {
		line    string
		entries int
	}{"entries": {accessLine("/a"), 1}, "no entries": {"no known format", 0}} {
		stdout, _, err := runStderr(t, "parse", "nginx", writeLog(t, c.line), "-o", "json", "-v")
		var entries []any
		if jsonErr := json.Unmarshal([]byte(stdout), &entries); err != nil || jsonErr != nil || entries == nil || len(entries) != c.entries {
			t.Errorf("%s: %v, %v: %q", name, err, jsonErr, stdout)
		}
	}
}

func TestParseAutoEndsLikeOtherFormatsOnAnEmptyFile(t *testing.T) {
	for _, content := range []string{"", "\n\n"} {
		empty := filepath.Join(t.TempDir(), "rotated.log")
		if err := os.WriteFile(empty, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		for _, mode := range [][]string{{"-o", "table"}, {"-o", "json"}, {"-o", "plain"}} {
			want, _, err := runStderr(t, append([]string{"parse", "nginx", empty}, mode...)...)
			if err != nil {
				t.Fatal(err)
			}
			got, stderr, err := runStderr(t, append([]string{"parse", "auto", empty}, mode...)...)
			if err != nil || got != want || stderr != "" {
				t.Errorf("%q %v: %v, %q, stderr %q; want %q", content, mode, err, got, stderr, want)
			}
		}
	}
}

func TestAnalyzeSaysWhyNoFileCanBeRead(t *testing.T) {
	root := t.TempDir()
	closed := filepath.Join(root, "closed")
	if err := os.MkdirAll(filepath.Join(closed, "logs"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(closed, "access.log"), []byte(accessLine("/a")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	dangling := filepath.Join(root, "dangling.log")
	if err := os.Symlink(filepath.Join(root, "gone.log"), dangling); err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]string{
		root:                             "no file to analyze: " + root + " is a directory",
		dangling:                         "no such file",
		filepath.Join(root, "none.log"):  "no files match: " + filepath.Join(root, "none.log"),
		filepath.Join(root, "none*.log"): "no files match: ",
	} {
		if _, err := runCLI(t, "analyze", path); err == nil || !strings.Contains(err.Error(), want) || strings.Contains(err.Error(), ";") {
			t.Errorf("%s: %v, want %q", path, err, want)
		}
	}

	if err := os.Chmod(closed, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(closed, 0o700) })
	if _, err := os.ReadDir(closed); err == nil {
		t.Skip("this user can read any directory")
	}
	for _, name := range []string{"access.log", "*.log", "logs/access.log", "logs/*.log"} {
		if _, err := runCLI(t, "analyze", filepath.Join(closed, name)); err == nil || !strings.Contains(err.Error(), "permission denied") {
			t.Errorf("%s: %v", name, err)
		}
	}
}
