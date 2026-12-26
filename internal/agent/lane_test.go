package agent

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/good-yellow-bee/blazelog/internal/agent/buffer"
	"github.com/good-yellow-bee/blazelog/internal/models"
	blazelogv1 "github.com/good-yellow-bee/blazelog/internal/proto/blazelog/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

// refuseProject answers like a server where the agent does not have the project.
func refuseProject(project string) func(*blazelogv1.LogBatch) *blazelogv1.StreamResponse {
	return func(batch *blazelogv1.LogBatch) *blazelogv1.StreamResponse {
		if batch.ProjectId == project {
			return &blazelogv1.StreamResponse{Error: fmt.Sprintf("project %q is not one of the projects", project), Retry: true}
		}
		return &blazelogv1.StreamResponse{}
	}
}

// twoShops gives the agent a second source of another project, and returns its log.
func (a *testAgent) twoShops(t *testing.T, first, second string) (secondLog string) {
	t.Helper()
	secondLog = filepath.Join(filepath.Dir(a.log), "second.log")
	if err := os.WriteFile(secondLog, nil, 0600); err != nil {
		t.Fatal(err)
	}
	a.cfg.Sources[0].ProjectID = first
	a.cfg.Sources = append(a.cfg.Sources, SourceConfig{Name: "second", Type: "magento", Path: secondLog, Follow: true, ProjectID: second})
	return secondLog
}

func (a *testAgent) writeTo(t *testing.T, path string, from, to int) {
	t.Helper()
	own := a.log
	a.log = path
	defer func() { a.log = own }()
	a.write(t, from, to)
}

func (s *storeServer) projectOf(message string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.projects[message]
}

func TestAgent_RefusedProjectWaitsAndDoesNotHoldUpOthers(t *testing.T) {
	server := newStoreServer()
	addr, _ := server.serve(t, "127.0.0.1:0")
	server.setAnswer(refuseProject("shop-b"))
	a := newTestAgent(t, addr)
	second := a.twoShops(t, "shop-a", "shop-b")
	a.start(t)
	a.writeTo(t, second, 1000, 1250)
	eventually(t, "the refused project is reported", func() bool {
		return strings.Contains(strings.Join(a.problems(), ";"), `entries of project "shop-b" wait on disk: project "shop-b" is not`)
	})
	a.write(t, 0, 300)
	eventually(t, "only the refused project waits", func() bool { return server.count() == 300 && a.BufferLen() == 250 })

	server.setAnswer(nil)
	eventually(t, "all are stored", func() bool { return server.count() == 550 && a.BufferLen() == 0 })
	if first, second := server.projectOf("entry 5"), server.projectOf("entry 1005"); first != "shop-a" || second != "shop-b" {
		t.Errorf("stored in %q and %q, want shop-a and shop-b", first, second)
	}
	if len(a.problems()) != 0 {
		t.Errorf("still reported: %q", a.problems())
	}
}

func TestAgent_CorrectedProjectTakesTheWaitingEntries(t *testing.T) {
	for name, configure := range map[string]func(t *testing.T, a *testAgent, project string){
		"of a source":  func(_ *testing.T, a *testAgent, project string) { a.cfg.Sources[0].ProjectID = project },
		"of the agent": func(_ *testing.T, a *testAgent, project string) { a.cfg.ProjectID = project },
	} {
		t.Run(name, func(t *testing.T) {
			server := newStoreServer()
			addr, _ := server.serve(t, "127.0.0.1:0")
			server.setAnswer(refuseProject("shop-typo"))
			a := newTestAgent(t, addr)
			configure(t, a, "shop-typo")
			a.start(t)
			a.write(t, 0, 150)
			eventually(t, "150 entries are on disk", func() bool { return a.BufferLen() == 150 })
			a.stop()

			configure(t, a, "shop-b")
			a.start(t)
			a.write(t, 150, 200)
			eventually(t, "all are stored", func() bool { return server.count() == 200 && a.BufferLen() == 0 })
			for i := range 200 {
				if project := server.projectOf(fmt.Sprintf("entry %d", i)); project != "shop-b" {
					t.Fatalf("entry %d stored in %q, want shop-b", i, project)
				}
			}
		})
	}
}

func TestAgent_EntriesOfARemovedSourceKeepTheirProject(t *testing.T) {
	server := newStoreServer()
	addr, _ := server.serve(t, "127.0.0.1:0")
	server.setAnswer(refuseProject("shop-b"))
	a := newTestAgent(t, addr)
	second := a.twoShops(t, "shop-a", "shop-b")
	a.start(t)
	a.writeTo(t, second, 0, 20)
	eventually(t, "20 entries are on disk", func() bool { return a.BufferLen() == 20 })
	a.stop()

	a.cfg.Sources = a.cfg.Sources[:1]
	server.setAnswer(nil)
	a.start(t)
	eventually(t, "all are stored", func() bool { return server.count() == 20 && a.BufferLen() == 0 })
	if project := server.projectOf("entry 3"); project != "shop-b" {
		t.Errorf("stored in %q, want shop-b", project)
	}
}

func TestAgent_EntriesOfARemovedSourceKeepTheProjectTheAgentHad(t *testing.T) {
	server := newStoreServer()
	addr, _ := server.serve(t, "127.0.0.1:0")
	server.setAnswer(refuseProject("shop-a"))
	a := newTestAgent(t, addr)
	second := a.twoShops(t, "", "")
	a.cfg.ProjectID = "shop-a"
	a.start(t)
	a.write(t, 0, 20)
	a.writeTo(t, second, 1000, 1030)
	eventually(t, "50 entries are on disk", func() bool { return a.BufferLen() == 50 })
	a.stop()

	a.cfg.Sources = a.cfg.Sources[:1]
	a.cfg.ProjectID = "shop-b"
	for range 2 { // the second start finds them sorted
		a.start(t)
		eventually(t, "the entries of the source left are stored", func() bool { return server.count() == 20 && a.BufferLen() == 30 })
		a.stop()
	}
	server.setAnswer(nil)
	a.start(t)
	eventually(t, "all are stored", func() bool { return server.count() == 50 && a.BufferLen() == 0 })
	server.expectOnce(t)
	if first, second := server.projectOf("entry 5"), server.projectOf("entry 1005"); first != "shop-b" || second != "shop-a" {
		t.Errorf("stored in %q and %q, want shop-b and shop-a", first, second)
	}
}

func TestAgent_ARefusedNewProjectLeavesTheOldOneGoing(t *testing.T) {
	server := newStoreServer()
	addr, _ := server.serve(t, "127.0.0.1:0")
	server.setAnswer(refuseProject("shop-a"))
	a := newTestAgent(t, addr)
	second := a.twoShops(t, "", "")
	a.cfg.ProjectID = "shop-a"
	a.start(t)
	for i := range 5 { // the two sources take turns in the buffer
		a.write(t, 10*i, 10*i+10)
		a.writeTo(t, second, 1000+10*i, 1010+10*i)
		eventually(t, "the entries are on disk", func() bool { return a.BufferLen() == 20*(i+1) })
	}
	a.stop()

	a.cfg.Sources[1].ProjectID = "shop-b"
	server.setAnswer(refuseProject("shop-b"))
	a.start(t)
	a.write(t, 50, 80)
	eventually(t, "only the refused project waits", func() bool { return server.count() == 80 && a.BufferLen() == 50 })
	server.setAnswer(nil)
	eventually(t, "all are stored", func() bool { return server.count() == 130 && a.BufferLen() == 0 })
	server.expectOnce(t)
	if first, second := server.projectOf("entry 45"), server.projectOf("entry 1045"); first != "shop-a" || second != "shop-b" {
		t.Errorf("stored in %q and %q, want shop-a and shop-b", first, second)
	}
}

func TestAgent_WaitingEntriesAreSentWhenTheirProjectBecomesTheAgentsOwn(t *testing.T) {
	server := newStoreServer()
	addr, _ := server.serve(t, "127.0.0.1:0")
	server.setAnswer(refuseProject("shop-b"))
	a := newTestAgent(t, addr)
	a.cfg.Sources[0].ProjectID = "shop-b"
	a.start(t)
	a.write(t, 0, 50)
	eventually(t, "50 entries are on disk", func() bool { return a.BufferLen() == 50 })
	a.stop()

	a.cfg.Sources[0].ProjectID = ""
	a.cfg.ProjectID = "shop-b"
	server.setAnswer(nil)
	a.start(t)
	a.write(t, 50, 80)
	eventually(t, "all are stored", func() bool { return server.count() == 80 && a.BufferLen() == 0 })
}

func TestNew_RefusesMoreProjectsThanAServerTakesStreams(t *testing.T) {
	a := newTestAgent(t, "127.0.0.1:1")
	a.cfg.Sources[0].ProjectID = "project-0"
	for i := 1; i < maxLanes; i++ {
		a.cfg.Sources = append(a.cfg.Sources, SourceConfig{Name: fmt.Sprint(i), Type: "magento", Path: a.log, ProjectID: fmt.Sprintf("project-%d", i)})
	}
	agent, err := New(&a.cfg)
	if err != nil {
		t.Fatalf("%d projects: %v", maxLanes, err)
	}
	if err := agent.lanes[0].buffer.Write([][]byte{[]byte("\x22\x04gone")}, nil); err != nil { // source "gone"
		t.Fatal(err)
	}
	closeLanes(agent.lanes)
	if _, err := New(&a.cfg); err == nil || !strings.Contains(err.Error(), "91 projects") {
		t.Errorf("%d projects and waiting entries of another: %v, want an error with the number", maxLanes, err)
	}
	if err := os.Remove(filepath.Join(a.cfg.BufferDir, "buffer.dat")); err != nil {
		t.Fatal(err)
	}

	a.cfg.Sources = append(a.cfg.Sources, SourceConfig{Name: "last", Type: "magento", Path: a.log, ProjectID: "one-too-many"})
	if _, err := New(&a.cfg); err == nil || !strings.Contains(err.Error(), "91 projects") {
		t.Errorf("%d projects: %v, want an error with the number", maxLanes+1, err)
	}
}

func TestAgent_ReadsACorrectedKeyWithoutRestart(t *testing.T) {
	server := newStoreServer()
	server.key = "right"
	addr, _ := server.serve(t, "127.0.0.1:0")
	a := newTestAgent(t, addr)
	a.cfg.Key = Key{File: filepath.Join(t.TempDir(), "key")}
	a.start(t)
	a.write(t, 0, 100)
	eventually(t, "100 entries are on disk", func() bool { return a.BufferLen() == 100 })
	for _, key := range []string{"wrong\n", ""} {
		if err := os.WriteFile(a.cfg.Key.File, []byte(key), 0600); err != nil {
			t.Fatal(err)
		}
		time.Sleep(200 * time.Millisecond)
		if server.count() != 0 || a.BufferLen() != 100 {
			t.Fatalf("key %q: %d stored, %d on disk", key, server.count(), a.BufferLen())
		}
	}
	if err := os.WriteFile(a.cfg.Key.File, []byte("right\n"), 0600); err != nil {
		t.Fatal(err)
	}
	eventually(t, "all are stored", func() bool { return server.count() == 100 && a.BufferLen() == 0 })
}

func TestAgent_StreamClosedWhileQuietIsOpenedAgain(t *testing.T) {
	server := newStoreServer()
	server.idle = 50 * time.Millisecond
	addr, _ := server.serve(t, "127.0.0.1:0")
	a := newTestAgent(t, addr)
	a.start(t)
	a.write(t, 0, 10)
	eventually(t, "the first entries are stored", func() bool { return server.count() == 10 })
	time.Sleep(200 * time.Millisecond)
	a.write(t, 10, 20)
	eventually(t, "the next entries are stored", func() bool { return server.count() == 20 })
	server.mu.Lock()
	defer server.mu.Unlock()
	if server.registrations != 1 {
		t.Errorf("%d registrations, want 1: a quiet project must not cost the connection", server.registrations)
	}
}

// checkKey refuses a call without the server's key, if it has one.
func (s *storeServer) checkKey(ctx context.Context) error {
	md, _ := metadata.FromIncomingContext(ctx)
	if got := md.Get("authorization"); s.key != "" && (len(got) != 1 || got[0] != "Bearer "+s.key) {
		return status.Error(codes.Unauthenticated, "unknown agent key")
	}
	return nil
}

func TestSortEntries_StoppedHalfwayKeepsProjects(t *testing.T) {
	a := newTestAgent(t, "127.0.0.1:1")
	a.cfg.ProjectID = "shop-a"
	bufCfg := buffer.Config{Dir: a.cfg.BufferDir}
	start := func() []*lane {
		t.Helper()
		agent, err := New(&a.cfg)
		if err != nil {
			t.Fatal(err)
		}
		return agent.lanes
	}
	closeLanes(start())
	for _, project := range []string{"shop-b", "shop-c"} {
		l, err := openLane(project, filepath.Join(bufCfg.Dir, laneFolder(project)), bufCfg)
		if err != nil {
			t.Fatal(err)
		}
		if err := l.buffer.Write([][]byte{[]byte("\x22\x04gone")}, nil); err != nil { // source "gone"
			t.Fatal(err)
		}
		l.buffer.Close()
	}

	a.cfg.ProjectID = "shop-b"
	lanes, err := openLanes(&a.cfg, bufCfg)
	if err != nil {
		t.Fatal(err)
	}
	lanes[2].buffer.Close() // shop-c, after shop-b's entry has moved to the agent's own buffer
	if lanes, err = sortEntries(&a.cfg, bufCfg, lanes); err == nil {
		t.Fatal("sorted with a closed buffer")
	}
	closeLanes(lanes)

	lanes = start()
	defer closeLanes(lanes)
	for _, l := range lanes {
		if l.project != "shop-b" && l.project != "shop-c" || l.buffer.Len() != 1 {
			t.Errorf("%d entries of %s, want one of shop-b and one of shop-c", l.buffer.Len(), l)
		}
	}
}

func TestNew_StartsAgainWithoutWriting(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root can write to any directory")
	}
	a := newTestAgent(t, "127.0.0.1:1")
	for i := range 2 {
		agent, err := New(&a.cfg)
		if err != nil {
			t.Fatalf("start %d: %v", i+1, err)
		}
		closeLanes(agent.lanes)
		if err := os.Chmod(a.cfg.BufferDir, 0500); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Chmod(a.cfg.BufferDir, 0700); err != nil {
		t.Fatal(err)
	}
}

// waiting puts entries of source "app" in the buffer of a project, before the agent starts.
func (a *testAgent) waiting(t *testing.T, folder string, n int) {
	t.Helper()
	buf, err := buffer.NewDiskBuffer(buffer.Config{Dir: filepath.Join(a.cfg.BufferDir, folder)})
	if err != nil {
		t.Fatal(err)
	}
	defer buf.Close()
	entries := make([][]byte, n)
	for i := range entries {
		entries[i] = []byte("\x22\x03app")
	}
	if err := buf.Write(entries, nil); err != nil {
		t.Fatal(err)
	}
}

func TestSortEntries_MovesAll(t *testing.T) {
	a := newTestAgent(t, "127.0.0.1:1")
	a.cfg.ProjectID, a.cfg.Sources[0].ProjectID = "shop-a", "shop-b"
	a.cfg.BufferMaxSize = 1000 // both buffers are over it already
	a.waiting(t, "", 10001)    // more than one read
	a.waiting(t, laneFolder("shop-b"), 100)
	agent, err := New(&a.cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer closeLanes(agent.lanes)
	if own, second := agent.lanes[0].buffer.Len(), agent.lanes[1].buffer.Len(); own != 0 || second != 10101 {
		t.Errorf("%d entries of the agent's project and %d of shop-b, want 0 and 10101", own, second)
	}
}

func TestSortEntries_KeepsWhatCannotMove(t *testing.T) {
	a := newTestAgent(t, "127.0.0.1:1")
	a.cfg.ProjectID, a.cfg.Sources[0].ProjectID = "shop-a", "shop-b"
	a.waiting(t, "", 5)
	bufCfg := buffer.Config{Dir: a.cfg.BufferDir}
	lanes, err := openLanes(&a.cfg, bufCfg)
	if err != nil {
		t.Fatal(err)
	}
	lanes[1].buffer.Close()
	if lanes, err = sortEntries(&a.cfg, bufCfg, lanes); err == nil {
		t.Fatal("moved entries to a closed buffer")
	}
	closeLanes(lanes)

	agent, err := New(&a.cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer closeLanes(agent.lanes)
	if n := agent.lanes[1].buffer.Len(); n != 5 {
		t.Errorf("%d entries of shop-b after the next start, want 5", n)
	}
}

func TestOpenLane_QueueCapacity(t *testing.T) {
	dir := t.TempDir()
	l, err := openLane("shop", dir, buffer.Config{Dir: dir})
	if err != nil {
		t.Fatal(err)
	}
	defer l.buffer.Close()
	if got := cap(l.entries); got != laneQueueSize {
		t.Fatalf("lane queue cap = %d, want %d", got, laneQueueSize)
	}
}

func BenchmarkLaneThroughput(b *testing.B) {
	dir := b.TempDir()
	l, err := openLane("bench", dir, buffer.Config{Dir: dir, MaxSize: 256 * 1024 * 1024})
	if err != nil {
		b.Fatal(err)
	}
	defer l.buffer.Close()

	entry := &models.LogEntry{
		Source:  "app",
		Message: "benchmark log message for lane queue throughput",
		Raw:     "benchmark log message for lane queue throughput",
	}
	const batch = 10000
	b.ResetTimer()
	for range b.N {
		done := make(chan struct{})
		go func() {
			defer close(done)
			for range batch {
				<-l.entries
			}
		}()
		for range batch {
			l.entries <- entry
		}
		<-done
	}
}
