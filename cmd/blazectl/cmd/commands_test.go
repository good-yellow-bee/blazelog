package cmd

import (
	"context"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/spf13/pflag"
)

// resetFlags gives the flags of a command their defaults back: they keep their
// values between runs of one process.
func resetFlags(args []string) {
	target, _, err := rootCmd.Find(args)
	if err != nil {
		return
	}
	target.Flags().VisitAll(func(f *pflag.Flag) {
		if f.Changed {
			if slice, ok := f.Value.(pflag.SliceValue); ok {
				_ = slice.Replace(nil) // Set would append to it
			} else {
				_ = f.Value.Set(f.DefValue)
			}
			f.Changed = false
		}
	})
}

// runCLI runs the command and returns what it printed to standard output.
func runCLI(t *testing.T, args ...string) (string, error) {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout := os.Stdout
	os.Stdout = w
	printed := make(chan string)
	go func() {
		data, _ := io.ReadAll(r)
		printed <- string(data)
	}()
	defer func() {
		rootCmd.SetArgs(nil)
		rootCmd.SetOut(nil)
		rootCmd.SetErr(nil)
		resetFlags(args)
	}()
	rootCmd.SetOut(io.Discard)
	rootCmd.SetErr(io.Discard)
	rootCmd.SetArgs(args)
	runErr := rootCmd.Execute()
	os.Stdout = stdout
	w.Close()
	return <-printed, runErr
}

func writeLog(t *testing.T, lines ...string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "access.log")
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func accessLine(path string) string {
	return `127.0.0.1 - - [10/Oct/2026:13:55:36 +0000] "GET ` + path + ` HTTP/1.1" 200 2326 "-" "curl/8.0"`
}

func TestParseRefusesFurtherFiles(t *testing.T) {
	file := writeLog(t, accessLine("/a"))
	if _, err := runCLI(t, "parse", "nginx", file, file); err == nil {
		t.Error("a second file was accepted")
	}
}

func TestParseRaw(t *testing.T) {
	line := accessLine("/" + strings.Repeat("a", 100))
	file := writeLog(t, line)
	for _, format := range []string{"table", "plain"} {
		out, err := runCLI(t, "parse", "nginx", file, "--raw", "-o", format)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(out, line) {
			t.Errorf("-o %s lacks the raw line: %q", format, out)
		}
	}
}

func TestParseLongLine(t *testing.T) {
	file := writeLog(t, accessLine("/"+strings.Repeat("a", 70_000)), accessLine("/after"))
	for _, logType := range []string{"nginx", "auto"} {
		out, err := runCLI(t, "parse", logType, file)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(out, "Total entries: 2") {
			t.Errorf("%s: %.300q", logType, out)
		}
	}
}

func TestAnalyzeLongLine(t *testing.T) {
	file := writeLog(t, accessLine("/"+strings.Repeat("a", 2<<20)), accessLine("/after"))
	for _, logType := range []string{"nginx", "auto"} {
		out, err := runCLI(t, "analyze", file, "--parser", logType, "-o", "json")
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(out, `"total_entries": 2`) {
			t.Errorf("%s: %.300q", logType, out)
		}
	}
}

func TestUnknownOutputFormatIsRefused(t *testing.T) {
	file := writeLog(t, accessLine("/a"))
	for _, args := range [][]string{{"parse", "nginx", file}, {"analyze", file}, {"version"}} {
		_, err := runCLI(t, append(args, "-o", "jsn")...)
		if err == nil || !strings.Contains(err.Error(), "table, json or plain") {
			t.Errorf("%v: error = %v", args[0], err)
		}
	}
}

func TestTailAlertFlags(t *testing.T) {
	file := writeLog(t, accessLine("/a"))
	slack := []string{"--notify-slack", "https://hooks.example.com/x"}
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"--alert-rules", "rules.yaml"}, "needs --parser"},
		{[]string{"--alert-rules", "rules.yaml", "--parser", "nginx"}, "needs --notify-email"},
		{slack, "need --alert-rules"},
	} {
		args := append([]string{"tail", file, "--follow=false"}, tc.args...)
		if _, err := runCLI(t, args...); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%v: error = %v, want %q", tc.args, err, tc.want)
		}
	}
}

func TestCAInitKeepsExistingCA(t *testing.T) {
	dir := t.TempDir()
	read := func() string {
		data, err := os.ReadFile(filepath.Join(dir, "ca.crt"))
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	if _, err := runCLI(t, "ca", "init", "--output-dir", dir); err != nil {
		t.Fatal(err)
	}
	first := read()
	if _, err := runCLI(t, "ca", "init", "--output-dir", dir); err == nil || !strings.Contains(err.Error(), "--force") {
		t.Errorf("second init: error = %v", err)
	}
	if read() != first {
		t.Error("the CA was overwritten")
	}
	if _, err := runCLI(t, "ca", "init", "--output-dir", dir, "--force"); err != nil {
		t.Fatal(err)
	}
	if read() == first {
		t.Error("--force did not overwrite the CA")
	}
}

func TestProjectCommandsNeedAnExistingDatabase(t *testing.T) {
	t.Setenv("BLAZELOG_DB_KEY", "database-key-32-bytes-long-test!")
	path := filepath.Join(t.TempDir(), "none.db")
	_, err := runCLI(t, "project", "list", "--db", path)
	if err == nil || !strings.Contains(err.Error(), "database file not found") {
		t.Errorf("error = %v", err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Errorf("a file was created: %v", err)
	}
}

func TestOutputFlagOnlyWhereUsed(t *testing.T) {
	want := map[string]bool{"analyze": true, "parse": true, "tail": true, "version": true}
	for _, path := range collectCommandPaths(rootCmd, nil) {
		target, _, err := rootCmd.Find(path)
		if err != nil {
			t.Fatal(err)
		}
		name := strings.Join(path, " ")
		if has := target.Flags().Lookup("output") != nil || target.InheritedFlags().Lookup("output") != nil; has != want[name] {
			t.Errorf("command %q: has --output = %v", name, has)
		}
	}
}

func TestTailWaitsForNotificationsBeforeItExits(t *testing.T) {
	var lc net.ListenConfig
	listener, err := lc.Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	connected := make(chan struct{})
	go func() {
		conn, err := listener.Accept()
		if err != nil {
			return
		}
		// The mail server answers late: tail has to wait for it.
		time.Sleep(100 * time.Millisecond)
		close(connected)
		conn.Close()
	}()
	_, port, _ := net.SplitHostPort(listener.Addr().String())

	rules := filepath.Join(t.TempDir(), "rules.yaml")
	if err := os.WriteFile(rules, []byte(`rules:
  - name: any-get
    type: pattern
    condition:
      pattern: GET
    notify: [email]
`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := runCLI(t, "tail", writeLog(t, accessLine("/a")), "--follow=false", "--parser", "nginx",
		"--alert-rules", rules, "--notify-email", "ops@example.com", "--smtp-host", "127.0.0.1",
		"--smtp-port", port, "--smtp-from", "blazelog@example.com"); err != nil {
		t.Fatal(err)
	}
	select {
	case <-connected:
	default:
		t.Error("tail ended before the notification was sent")
	}
}

func TestAnalyzeExportKeepsAnalyzedLogs(t *testing.T) {
	line := accessLine("/a")
	file := writeLog(t, line)
	dir := filepath.Dir(file)
	hard, soft := filepath.Join(dir, "hard"), filepath.Join(dir, "soft")
	if err := os.Link(file, hard); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(file, soft); err != nil {
		t.Fatal(err)
	}
	for _, target := range []string{file, hard, soft} {
		if _, err := runCLI(t, "analyze", filepath.Join(dir, "*.log"), "--export", "csv", "--export-to", target); err == nil {
			t.Errorf("export to %s was accepted", target)
		}
		if data, err := os.ReadFile(file); err != nil || string(data) != line+"\n" {
			t.Fatalf("the log was changed: %q, %v", data, err)
		}
	}
}

func TestAnalyzeExportReplacesAnotherFile(t *testing.T) {
	file := writeLog(t, accessLine("/a"))
	target := writeLog(t, "old report")
	if _, err := runCLI(t, "analyze", file, "--export", "csv", "--export-to", target); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(target); err != nil || !strings.HasPrefix(string(data), "# Summary") {
		t.Errorf("no report was written: %q, %v", data, err)
	}
}

func TestCertKeepsCertificateAuthority(t *testing.T) {
	dir := t.TempDir()
	if _, err := runCLI(t, "ca", "init", "--output-dir", dir); err != nil {
		t.Fatal(err)
	}
	for _, kind := range []string{"server", "agent"} {
		before := readCA(t, dir)
		if _, err := runCLI(t, "cert", kind, "--ca-dir", dir, "--name", "ca", "--out", dir+"/."); err == nil {
			t.Errorf("cert %s --name ca was accepted", kind)
		}
		if readCA(t, dir) != before {
			t.Fatalf("cert %s changed the CA", kind)
		}
	}
}

func readCA(t *testing.T, dir string) string {
	t.Helper()
	var all []byte
	for _, name := range []string{"ca.crt", "ca.key"} {
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		all = append(all, data...)
	}
	return string(all)
}
