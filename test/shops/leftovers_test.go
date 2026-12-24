package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/good-yellow-bee/blazelog/test/bench/ledger"
)

func TestNextMidnightIsStillToCome(t *testing.T) {
	warsaw, err := time.LoadLocation("Europe/Warsaw")
	if err != nil {
		t.Fatal(err)
	}
	for _, now := range []time.Time{
		time.Date(2026, 12, 31, 0, 0, 0, 0, warsaw),
		time.Date(2026, 12, 31, 23, 59, 59, 0, warsaw),
		time.Date(2026, 12, 31, 22, 0, 0, 0, time.UTC), // 23:00 in Warsaw
	} {
		if got, want := nextMidnight(now, warsaw), time.Date(2027, 1, 1, 0, 0, 0, 0, warsaw); !got.Equal(want) {
			t.Errorf("after %s: got %s, want %s", now, got, want)
		}
	}
}

func TestUnknownLevelNames(t *testing.T) {
	const base = `
sources:
  app:
    type: php
    path: /logs/app.log
    files: /logs/app.log*
    head: '^(?P<time>\S+) '
    layout: "2006-01-02T15:04:05Z07:00"
    levels: {LEVELS}
outputs: {"": app}
kinds:
  exception: {output: KIND}
`
	for _, tt := range []struct{ levels, kind, want string }{
		{"fatal: error", "fatal", ""},
		{"fatl: error", "fatal", "levels of app"},
		{"fatal: eror", "fatal", "levels of app"},
		{"fatal: error", "critical", "kind exception"},
	} {
		dir := t.TempDir()
		doc := strings.NewReplacer("LEVELS", tt.levels, "KIND", tt.kind).Replace(base)
		if err := os.WriteFile(filepath.Join(dir, "platform.yaml"), []byte(doc), 0o600); err != nil {
			t.Fatal(err)
		}
		_, err := loadPlatform(dir)
		if (err == nil) != (tt.want == "") || err != nil && !strings.Contains(err.Error(), tt.want) {
			t.Errorf("%s, %s: got %v, want %q", tt.levels, tt.kind, err, tt.want)
		}
	}
}

func TestOutageStartsAfterAFailedStop(t *testing.T) {
	// A docker that fails to stop, as when PHP-FPM takes too long.
	calls := fakeDocker(t, "case \"$*\" in *' stop') exit 1 ;; esac")

	p := &platform{Trigger: triggerConfig{Outage: outage{Service: "fpm", Stop: []string{"fpm.sh", "stop"}, Start: []string{"fpm.sh", "start"}}}}
	c := &run{driver: &driver{platform: p, shop: &shop{}}}
	func() {
		defer func() {
			if recover() == nil {
				t.Error("the failed stop passed")
			}
		}()
		c.outage(1)
	}()
	if got := calls(); !strings.Contains(got, "fpm.sh start") {
		t.Errorf("not started again: %s", got)
	}
}

func TestBadGatewayFailsTheCase(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer server.Close()
	for _, tt := range []struct {
		kind       string
		unattended bool
		failed     bool
	}{
		{"exception", false, true},
		{"down", false, false},
		{"exception", true, false},
	} {
		c := &run{driver: &driver{shop: &shop{url: server.URL, client: server.Client()}}, unattended: tt.unattended}
		c.request(&request{kind: tt.kind}, "/")
		if c.failed != tt.failed {
			t.Errorf("%+v: failed %v", tt, c.failed)
		}
	}
}

func TestApacheGetsItsVersion(t *testing.T) {
	compose, err := os.ReadFile("web/apache/compose.yml")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(compose), "APACHE_VERSION: ${APACHE_VERSION:?}") {
		t.Error("start.sh asks for APACHE_VERSION, which the container does not get")
	}
}

// fakeDocker puts a docker on PATH that writes down what it is asked and runs a line of shell.
func fakeDocker(t *testing.T, then string) (calls func() string) {
	t.Helper()
	bin := t.TempDir()
	file := filepath.Join(bin, "calls")
	script := "#!/bin/sh\necho \"$*\" >> '" + file + "'\n" + then + "\n"
	if err := os.WriteFile(filepath.Join(bin, "docker"), []byte(script), 0o700); err != nil { // #nosec G306 -- a test's own program
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	return func() string {
		got, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		return string(got)
	}
}

func TestRotationLeavesTheStderrFile(t *testing.T) {
	p, err := loadPlatform("web/nginx")
	if err != nil {
		t.Fatal(err)
	}
	calls := fakeDocker(t, "")
	c := &run{driver: &driver{platform: p, shop: &shop{}}}
	c.rotate(copyScript, "")
	if got := calls(); !strings.Contains(got, "/logs/fpm/php-fpm.log") || strings.Contains(got, "stderr.log") {
		t.Errorf("rotated: %s", got)
	}
}

// T17 has an output of its own, which the other cases leave alone.
func TestStderrOutput(t *testing.T) {
	p, err := loadPlatform("web/nginx")
	if err != nil {
		t.Fatal(err)
	}
	if got, want := p.outputKeys(), []string{"", "fpm", "php"}; !slices.Equal(got, want) {
		t.Errorf("shared outputs: got %v, want %v", got, want)
	}
	src := p.Sources["stderr"]
	// The master's own lines have a time of the container, and each is an entry.
	if src.zone.String() != "Europe/Warsaw" {
		t.Errorf("zone %s", src.zone)
	}
	for _, level := range []string{"NOTICE", "WARNING", "ERROR", "ALERT"} {
		if line := "[01-Jul-2026 12:00:00] " + level + ": x"; !src.start.MatchString(line) {
			t.Errorf("no entry begins at %q", line)
		}
	}
	at := time.Date(2026, 7, 1, 10, 0, 0, 0, time.UTC)
	const text = "NOTICE: PHP message: PHP Warning:  Undefined array key \"x\" in /www/index.php on line 32"
	row := &ledger.Row{Message: `Undefined array key "x" in /www/index.php on line 32`, Time: at, Level: "warning", Type: "php",
		Fields: map[string]any{"php_file": "/www/index.php", "php_line": "32"}}
	c := &run{driver: &driver{platform: p}}
	f := fact{Time: at.Unix(), File: "/www/index.php", Line: 32}
	if got := c.problem(src, "warning", &request{fact: f}, text, row); got != "" {
		t.Errorf("an entry without a time: %s", got)
	}
	f.Time -= 3600
	if got := c.problem(src, "warning", &request{fact: f}, text, row); got == "" {
		t.Error("a time an hour off passed")
	}
}

// Lines as PHP-FPM writes them: wrapped, cut off at the end of a pipe, and its own warnings.
func TestFPMLines(t *testing.T) {
	p, err := loadPlatform("web/nginx")
	if err != nil {
		t.Fatal(err)
	}
	src := p.Sources["fpm"]
	const wrap = `[01-Jul-2026 12:00:00] WARNING: [pool quiet] child 7 said into stderr: "`
	text := wrap + `NOTICE: PHP message: PHP Fatal error:  Uncaught A: x in /www/a.php:3", pipe is closed` + "\n" +
		wrap + `Stack trace:"` + "\n" + wrap + `#0 {main}", pipe is closed`
	at := time.Date(2026, 7, 1, 10, 0, 0, 0, time.UTC) // noon in Warsaw
	row := &ledger.Row{Message: "Uncaught A: x in /www/a.php:3", Trace: "Stack trace:\n#0 {main}", Time: at, Level: "fatal", Type: "php",
		Fields: map[string]any{"php_file": "/www/a.php", "php_line": "3"}}
	c := &run{driver: &driver{platform: p}}
	f := fact{Time: at.Unix(), Class: "A", File: "/www/a.php", Line: 3}
	if got := c.problem(src, "fatal", &request{fact: f}, text, row); got != "" {
		t.Errorf("a wrapped entry: %s", got)
	}
	for _, line := range []string{
		"[01-Jul-2026 12:00:00] WARNING: [pool www] server reached pm.max_children setting (8), consider raising it",
		"[01-Jul-2026 12:00:00] WARNING: [pool www] seems busy (you may need to increase pm.start_servers)",
		"[01-Jul-2026 12:00:00] WARNING: [pool www] child 7 exited on signal 9 (SIGKILL) after 1.5 seconds from start",
		"[01-Jul-2026 12:00:00] WARNING: [pool www] child 7, script '/www/index.php' executing too slow (1.2 sec), logging",
	} {
		if !src.start.MatchString(line) {
			t.Errorf("no entry begins at %q", line)
		}
	}
}
