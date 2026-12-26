package agent

import (
	"context"
	"encoding/binary"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/good-yellow-bee/blazelog/internal/agent/buffer"
	"github.com/good-yellow-bee/blazelog/internal/models"
	blazelogv1 "github.com/good-yellow-bee/blazelog/internal/proto/blazelog/v1"
)

// breakRecord makes the length of the n-th entry in a buffer file unreadable.
func breakRecord(t *testing.T, path string, n int) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	const headerSize, recordHeader, noteFlag = 20, 8, 1 << 31
	for pos, seen := headerSize, 0; pos < len(data); {
		length := binary.BigEndian.Uint32(data[pos:])
		if length&noteFlag == 0 {
			if seen == n {
				f, err := os.OpenFile(path, os.O_WRONLY, 0)
				if err != nil {
					t.Fatal(err)
				}
				defer f.Close()
				if _, err := f.WriteAt(make([]byte, 4), int64(pos)); err != nil {
					t.Fatal(err)
				}
				return
			}
			seen++
		}
		pos += recordHeader + int(length&^noteFlag)
	}
	t.Fatalf("no entry %d in %s", n, path)
}

func TestAgent_SendsWhatIsBeforeAnUnreadableRecord(t *testing.T) {
	addr := freeAddr(t)
	a := newTestAgent(t, addr)
	a.start(t)
	a.write(t, 0, 250)
	eventually(t, "250 entries are on disk", func() bool { return a.BufferLen() == 250 })
	breakRecord(t, filepath.Join(a.cfg.BufferDir, "buffer.dat"), 150)

	server := newStoreServer()
	server.serve(t, addr)
	eventually(t, "the entries before it have left", func() bool { return server.count() == 150 && a.BufferLen() == 100 })
	server.expectOnce(t)
	eventually(t, "the disk error is met", func() bool { return atomic.LoadUint64(&a.errorCount) > 0 })
	time.Sleep(200 * time.Millisecond) // time enough to connect again, if the agent did
	server.mu.Lock()
	defer server.mu.Unlock()
	if server.registrations != 1 {
		t.Errorf("%d registrations: a disk error must leave the connection alone", server.registrations)
	}
}

func TestAgent_BatchesFitInAMessage(t *testing.T) {
	addr := freeAddr(t)
	a := newTestAgent(t, addr)
	a.start(t)
	f, err := os.OpenFile(a.log, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	// Each entry holds its line twice: a batch of them all is over the 4 MB a server takes.
	long := strings.Repeat("lorem ipsum ", 5000)
	for i := range 60 {
		fmt.Fprintf(f, "[2026-12-22T10:00:00.000000+00:00] main.ERROR: entry %d %s [] []\n", i, long)
	}
	// The server comes late, so that there is a backlog to make batches of.
	eventually(t, "60 entries are on disk", func() bool { return a.BufferLen() == 60 })
	server := newStoreServer()
	server.serve(t, addr)
	eventually(t, "all are stored", func() bool { return server.count() == 60 && a.BufferLen() == 0 })
	server.expectOnce(t)
}

// For the race detector: heartbeats read the collectors and lanes while the agent works.
func TestAgent_HeartbeatsWhileReading(t *testing.T) {
	server := newChaosServer(t)
	defer server.stop()
	a := newTestAgent(t, server.addr)
	a.cfg.HeartbeatInterval = time.Millisecond
	a.start(t)
	defer a.stop() // before the server, which waits for the streams to end
	a.write(t, 0, 200)
	eventually(t, "heartbeats came and entries left", func() bool {
		_, _, heartbeats := server.stats()
		return heartbeats > 5 && atomic.LoadUint64(&a.entriesSent) == 200
	})
}

func TestStoreCollected_StoresNothingPastWhatFailed(t *testing.T) {
	a := newTestAgent(t, "127.0.0.1:1")
	a.cfg.BufferMaxSize = 1024 * 1024
	a.cfg.FlushInterval = time.Hour
	agent, err := New(&a.cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer closeLanes(agent.lanes)
	l := agent.lanes[0]
	if err := l.buffer.Write([][]byte{[]byte(strings.Repeat("w", 950*1024))}, nil); err != nil {
		t.Fatal(err)
	}

	// The large entries do not fit; the small entry after them would.
	huge := strings.Repeat("x", 60*1024)
	l.entries = make(chan *models.LogEntry, 100)
	for range 70 {
		l.entries <- &models.LogEntry{Message: huge, Raw: huge}
	}
	l.entries <- &models.LogEntry{Message: "small"}
	close(l.entries)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	agent.storeCollected(ctx, l)

	if n := l.buffer.Len(); n != 1 {
		t.Errorf("%d entries on disk, want only the one that waited", n)
	}
}

func TestSortEntries_FailedTriesAddNoCopies(t *testing.T) {
	a := newTestAgent(t, "127.0.0.1:1")
	a.cfg.ProjectID = "shop-a"
	a.cfg.Sources = append(a.cfg.Sources, SourceConfig{Name: "other", Type: "magento", Path: a.log + ".other", ProjectID: "shop-b"})
	bufCfg := buffer.Config{Dir: a.cfg.BufferDir}
	lanes, err := openLanes(&a.cfg, bufCfg)
	if err != nil {
		t.Fatal(err)
	}
	var entries [][]byte
	for i, source := range []string{"app", "other"} {
		data, err := marshalEntry(&blazelogv1.LogEntry{Id: fmt.Sprint(i), Source: source})
		if err != nil {
			t.Fatal(err)
		}
		entries = append(entries, data)
	}
	if err := lanes[0].buffer.Write(entries, nil); err != nil {
		t.Fatal(err)
	}
	closeLanes(lanes)

	// The order of the two lanes is random, so some tries fill the own lane first.
	for range 20 {
		lanes, err := openLanes(&a.cfg, bufCfg)
		if err != nil {
			t.Fatal(err)
		}
		lanes[1].buffer.Close()
		lanes, err = sortEntries(&a.cfg, bufCfg, lanes)
		if err == nil {
			t.Fatal("moved entries to a closed buffer")
		}
		n := lanes[0].buffer.Len()
		closeLanes(lanes)
		if n != 2 {
			t.Fatalf("%d entries in the own buffer after a failed try, want 2", n)
		}
	}
}

func TestNew_ExpandsHomeInBufferDir(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Chdir(t.TempDir())
	agent, err := New(&Config{BufferDir: "~/buffer"})
	if err != nil {
		t.Fatal(err)
	}
	closeLanes(agent.lanes)
	if _, err := os.Stat(filepath.Join(home, "buffer", "buffer.dat")); err != nil {
		t.Error(err)
	}
	if _, err := os.Stat("~"); !os.IsNotExist(err) {
		t.Errorf("a folder named ~: %v", err)
	}
}

// Older versions made a folder named "~"; starting elsewhere would lose what it holds.
func TestNew_RefusesToLeaveAFolderNamedTilde(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Chdir(t.TempDir())
	agent, err := New(&Config{BufferDir: "./~/buffer"})
	if err != nil {
		t.Fatal(err)
	}
	closeLanes(agent.lanes)
	if _, err := New(&Config{BufferDir: "~/buffer"}); err == nil || !strings.Contains(err.Error(), "move") {
		t.Errorf("error %v, want one that says to move the old folder", err)
	}
}
