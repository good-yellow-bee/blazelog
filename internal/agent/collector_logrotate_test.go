package agent

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestCollectorLogrotate rotates with the real logrotate, where it is installed.
func TestCollectorLogrotate(t *testing.T) {
	logrotate, err := exec.LookPath("logrotate")
	if err != nil {
		logrotate = "/usr/sbin/logrotate" // often not in the PATH of users
		if _, err := os.Stat(logrotate); err != nil {
			t.Skip("logrotate is not installed")
		}
	}
	for name, options := range map[string]string{
		"rename":                      "create",
		"rename compress":             "create\ncompress",
		"rename delaycompress":        "create\ncompress\ndelaycompress",
		"rename date":                 "create\ndateext\ndateformat -%Y%m%d-%s",
		"copytruncate":                "copytruncate",
		"copytruncate compress":       "copytruncate\ncompress",
		"copytruncate delaycompress":  "copytruncate\ncompress\ndelaycompress",
		"copytruncate date and delay": "copytruncate\ncompress\ndelaycompress\ndateext\ndateformat -%Y%m%d-%s",
	} {
		for _, pattern := range []string{"x.log", "x.log*"} {
			t.Run(name+" "+pattern, func(t *testing.T) {
				t.Parallel()
				testLogrotate(t, logrotate, options, pattern)
			})
		}
	}
}

func testLogrotate(t *testing.T, logrotate, options, pattern string) {
	const rounds = 6
	s := newShop(t, pattern, 1)
	config := filepath.Join(filepath.Dir(s.path), "rotate.conf")
	text := fmt.Sprintf("%s {\nrotate 50\n%s\n}\n", s.path, options)
	if err := os.WriteFile(config, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	truncates := strings.Contains(options, "copytruncate")
	delays := strings.Contains(options, "delaycompress")
	compressesAtOnce := strings.Contains(options, "compress") && !delays

	s.start()
	for round := range rounds {
		// A compressed file is never read, so all of it has to be read before.
		if delays {
			s.wait()
		}
		for range 100 {
			s.write(s.log, s.entry())
		}
		if compressesAtOnce {
			s.wait()
		}
		if strings.Contains(options, "dateformat") {
			time.Sleep(time.Second) // the names of two rotations must differ
		}
		restart := round%2 == 1 && !compressesAtOnce
		if restart {
			s.stop(true)
		}
		out, err := exec.CommandContext(t.Context(), logrotate, "-f", "-s", config+".state", config).CombinedOutput() // #nosec G204 -- test
		if err != nil {
			t.Fatalf("logrotate: %v\n%s", err, out)
		}
		if !truncates {
			s.write(s.log, s.entry()) // the program reopens its log only later
			s.log.Close()
			s.reopenLog()
		}
		s.write(s.log, s.entry())
		if restart {
			s.start()
		}
	}
	s.finish()

	if names, _ := filepath.Glob(s.path + "?*"); len(names) != rounds {
		t.Errorf("rotated files: %v, want %d", names, rounds)
	}
}
