package agent

import (
	"os"
	"strings"
	"testing"

	"github.com/good-yellow-bee/blazelog/internal/privacy"
)

func appendText(t *testing.T, path, text string) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteString(text); err != nil {
		t.Fatal(err)
	}
}

func TestAgent_HidesTheRestOfALineAfterRestart(t *testing.T) {
	server := newStoreServer()
	addr, _ := server.serve(t, "127.0.0.1:0")
	a := newTestAgent(t, addr)
	a.start(t)
	appendText(t, a.log, "[2026-12-22T10:00:00.000000+00:00] main.ERROR: login password=")
	eventually(t, "the first part is stored", func() bool { return server.count() == 1 && a.BufferLen() == 0 })
	a.stop()

	appendText(t, a.log, "quartz-owl [] []\n")
	a.start(t)
	eventually(t, "the rest is stored", func() bool { return server.count() == 2 && a.BufferLen() == 0 })
	server.mu.Lock()
	defer server.mu.Unlock()
	if _, ok := server.ids[privacy.Secret]; !ok {
		t.Error("the rest was not stored as hidden")
	}
	for message := range server.ids {
		if strings.Contains(message, "quartz") {
			t.Errorf("stored %q", message)
		}
	}
}
