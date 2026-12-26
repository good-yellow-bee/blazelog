//go:build unix

package cmd

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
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
			defer func() {
				resetFlags([]string{"parse"})
				rootCmd.SetArgs(nil)
			}()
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
