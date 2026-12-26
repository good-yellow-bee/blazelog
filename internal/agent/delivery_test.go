package agent

import (
	"context"
	"encoding/binary"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/good-yellow-bee/blazelog/internal/models"
	"github.com/good-yellow-bee/blazelog/internal/position"
	blazelogv1 "github.com/good-yellow-bee/blazelog/internal/proto/blazelog/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
)

// storeServer answers batches like the real server and keeps what it stored.
type storeServer struct {
	blazelogv1.UnimplementedLogServiceServer

	mu            sync.Mutex
	answer        func(batch *blazelogv1.LogBatch) *blazelogv1.StreamResponse // nil response: the stream breaks
	stored        map[string]int                                              // how often each message came with a stored batch
	ids           map[string]string                                           // message to ID
	projects      map[string]string                                           // message to project
	key           string                                                      // the key agents need, if any
	idle          time.Duration                                               // how long a stream may be quiet, 0 for ever
	registrations int
	largest       int
	maxBatch      int32
}

func newStoreServer() *storeServer {
	return &storeServer{stored: map[string]int{}, ids: map[string]string{}, projects: map[string]string{}, maxBatch: 100}
}

func (s *storeServer) serve(t *testing.T, addr string) (string, *grpc.Server) {
	t.Helper()
	return serve(t, s, addr)
}

func serve(t *testing.T, service blazelogv1.LogServiceServer, addr string) (string, *grpc.Server) {
	t.Helper()
	var lc net.ListenConfig
	lis, err := lc.Listen(context.Background(), "tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	server := grpc.NewServer()
	blazelogv1.RegisterLogServiceServer(server, service)
	go server.Serve(lis)
	t.Cleanup(server.Stop)
	return lis.Addr().String(), server
}

func (s *storeServer) Register(ctx context.Context, req *blazelogv1.RegisterRequest) (*blazelogv1.RegisterResponse, error) {
	if err := s.checkKey(ctx); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.registrations++
	return &blazelogv1.RegisterResponse{Success: true, AgentId: req.Agent.AgentId,
		Config: &blazelogv1.StreamConfig{MaxBatchSize: s.maxBatch}}, nil
}

func (s *storeServer) StreamLogs(stream blazelogv1.LogService_StreamLogsServer) error {
	if err := s.checkKey(stream.Context()); err != nil {
		return err
	}
	received := make(chan *blazelogv1.LogBatch)
	failed := make(chan error, 1)
	go func() {
		for {
			batch, err := stream.Recv()
			if err != nil {
				failed <- err
				return
			}
			select {
			case received <- batch:
			case <-stream.Context().Done():
				return
			}
		}
	}()
	for {
		var quiet <-chan time.Time
		if s.idle > 0 {
			quiet = time.After(s.idle)
		}
		var batch *blazelogv1.LogBatch
		select {
		case batch = <-received:
		case err := <-failed:
			return err
		case <-quiet:
			return status.Error(codes.DeadlineExceeded, "stream idle timeout")
		}
		s.mu.Lock()
		resp := &blazelogv1.StreamResponse{}
		if s.answer != nil {
			resp = s.answer(batch)
		}
		if resp != nil && resp.Error == "" {
			for _, entry := range batch.Entries {
				s.stored[entry.Message]++
				s.projects[entry.Message] = batch.ProjectId
				if id := s.ids[entry.Message]; id != "" && id != entry.Id {
					s.ids[entry.Message] = "different IDs"
				} else {
					s.ids[entry.Message] = entry.Id
				}
			}
		}
		s.largest = max(s.largest, len(batch.Entries))
		s.mu.Unlock()
		if resp == nil {
			return grpc.ErrServerStopped
		}
		resp.AckedSequence = batch.Sequence
		if err := stream.Send(resp); err != nil {
			return err
		}
	}
}

func (s *storeServer) setAnswer(answer func(*blazelogv1.LogBatch) *blazelogv1.StreamResponse) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.answer = answer
}

// expectOnce checks that no entry was sent again. It is for tests without broken streams.
func (s *storeServer) expectOnce(t *testing.T) {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	for message, n := range s.stored {
		if n != 1 {
			t.Errorf("%s came %d times", message, n)
		}
	}
}

func (s *storeServer) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.stored)
}

// testAgent is an agent on a log file; its server need not exist.
type testAgent struct {
	*Agent
	cfg  Config
	log  string
	stop func()
}

func newTestAgent(t *testing.T, addr string) *testAgent {
	dir := t.TempDir()
	a := &testAgent{log: filepath.Join(dir, "app.log")}
	if err := os.WriteFile(a.log, nil, 0600); err != nil {
		t.Fatal(err)
	}
	a.cfg = Config{
		ID:               "agent-1",
		ServerAddress:    addr,
		Key:              Key{Value: "k"},
		FlushInterval:    20 * time.Millisecond,
		Sources:          []SourceConfig{{Name: "app", Type: "magento", Path: a.log, Follow: true}},
		BufferDir:        filepath.Join(dir, "buffer"),
		ReconnectInitial: 20 * time.Millisecond,
		ReconnectMax:     50 * time.Millisecond,
	}
	return a
}

func (a *testAgent) start(t *testing.T) {
	t.Helper()
	cfg := a.cfg
	cfg.Sources = slices.Clone(a.cfg.Sources)
	agent, err := New(&cfg)
	if err != nil {
		t.Fatal(err)
	}
	a.Agent = agent
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- agent.Run(ctx) }()
	var once sync.Once
	a.stop = func() {
		once.Do(func() {
			cancel()
			if err := <-done; err != nil {
				t.Errorf("Run: %v", err)
			}
		})
	}
	t.Cleanup(a.stop)
	eventually(t, "reading of every source has begun", func() bool {
		for i := range cfg.Sources {
			if _, begun := agent.positions.Files(cfg.Sources[i].Name, cfg.Sources[i].Path); !begun {
				return false
			}
		}
		return true
	})
}

func (a *testAgent) write(t *testing.T, from, to int) {
	t.Helper()
	f, err := os.OpenFile(a.log, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	for i := from; i < to; i++ {
		fmt.Fprintf(f, "[2026-12-22T10:00:00.000000+00:00] main.ERROR: entry %d [] []\n", i)
	}
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatalf("still not true: %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func freeAddr(t *testing.T) string {
	t.Helper()
	var lc net.ListenConfig
	lis, err := lc.Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer lis.Close()
	return lis.Addr().String()
}

func TestAgent_ReadsBeforeTheServerIsThere(t *testing.T) {
	addr := freeAddr(t)
	a := newTestAgent(t, addr)
	a.start(t)
	a.write(t, 0, 250)
	eventually(t, "250 entries are on disk", func() bool { return a.BufferLen() == 250 })

	server := newStoreServer()
	server.serve(t, addr)
	eventually(t, "all are stored", func() bool { return server.count() == 250 && a.BufferLen() == 0 })
	server.expectOnce(t)
}

func TestAgent_KeepsEntriesUntilAcknowledged(t *testing.T) {
	server := newStoreServer()
	addr, _ := server.serve(t, "127.0.0.1:0")
	retry := func(*blazelogv1.LogBatch) *blazelogv1.StreamResponse {
		return &blazelogv1.StreamResponse{Error: "database is away", Retry: true}
	}
	server.setAnswer(retry)

	a := newTestAgent(t, addr)
	a.start(t)
	a.write(t, 0, 500)
	eventually(t, "500 entries are on disk", func() bool { return a.BufferLen() == 500 })
	time.Sleep(200 * time.Millisecond)
	if a.BufferLen() != 500 || server.count() != 0 {
		t.Fatalf("%d entries on disk and %d stored while the server cannot store", a.BufferLen(), server.count())
	}

	// The third batch breaks the stream once, when the first two are already stored.
	batches := 0
	server.setAnswer(func(*blazelogv1.LogBatch) *blazelogv1.StreamResponse {
		if batches++; batches == 3 {
			return nil
		}
		return &blazelogv1.StreamResponse{}
	})
	eventually(t, "all are stored", func() bool { return server.count() == 500 && a.BufferLen() == 0 })

	server.mu.Lock()
	defer server.mu.Unlock()
	for message, id := range server.ids {
		if len(id) != 36 {
			t.Fatalf("%s was sent with ID %q", message, id)
		}
	}
}

func TestAgent_SendsOnlyWhatIsNotReadAgain(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root may write to every directory")
	}
	server := newStoreServer()
	addr, _ := server.serve(t, "127.0.0.1:0")
	a := newTestAgent(t, addr)
	a.start(t)

	// The open buffer file still takes entries, but the positions file cannot be replaced.
	if err := os.Chmod(a.cfg.BufferDir, 0500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(a.cfg.BufferDir, 0700) })
	a.write(t, 0, 20)
	eventually(t, "the entries are on disk", func() bool { return a.BufferLen() > 0 })
	time.Sleep(1500 * time.Millisecond) // longer than the wait before another try
	if problems := strings.Join(a.problems(), ";"); !strings.Contains(problems, "could not be saved") {
		t.Errorf("problems %q", problems)
	}
	if server.count() != 0 {
		t.Errorf("%d entries were sent before their positions were saved", server.count())
	}

	if err := os.Chmod(a.cfg.BufferDir, 0700); err != nil {
		t.Fatal(err)
	}
	eventually(t, "all are stored", func() bool { return server.count() == 20 && a.BufferLen() == 0 })
}

func TestAgent_RestartSendsTheRestWithTheSameIDs(t *testing.T) {
	server := newStoreServer()
	addr, grpcServer := server.serve(t, "127.0.0.1:0")
	// Entries are stored but the answers are lost.
	server.setAnswer(func(batch *blazelogv1.LogBatch) *blazelogv1.StreamResponse {
		for _, entry := range batch.Entries {
			server.ids[entry.Message] = entry.Id
		}
		return nil
	})
	a := newTestAgent(t, addr)
	a.start(t)
	a.write(t, 0, 100)
	eventually(t, "100 entries are on disk", func() bool { return a.BufferLen() == 100 })
	eventually(t, "a batch was sent", func() bool {
		server.mu.Lock()
		defer server.mu.Unlock()
		return len(server.ids) > 0
	})
	grpcServer.Stop()
	a.stop()

	server.setAnswer(nil)
	server.serve(t, addr)
	a.start(t)
	eventually(t, "all are stored", func() bool { return server.count() == 100 && a.BufferLen() == 0 })
	server.mu.Lock()
	defer server.mu.Unlock()
	for message, id := range server.ids {
		if id == "different IDs" {
			t.Errorf("%s got another ID when it was sent again", message)
		}
	}
}

func TestAgent_RefusedBatchIsCountedAndDoesNotBlock(t *testing.T) {
	server := newStoreServer()
	addr, _ := server.serve(t, "127.0.0.1:0")
	server.setAnswer(func(batch *blazelogv1.LogBatch) *blazelogv1.StreamResponse {
		if batch.Entries[0].Message == "entry 0" {
			return &blazelogv1.StreamResponse{Error: "never"}
		}
		return &blazelogv1.StreamResponse{}
	})
	a := newTestAgent(t, addr)
	a.start(t)
	a.write(t, 0, 1)
	eventually(t, "the refused entry is counted", func() bool {
		return atomic.LoadUint64(&a.entriesRefused) == 1
	})
	a.write(t, 1, 11)
	eventually(t, "the next entries are stored", func() bool { return server.count() == 10 })
	a.stop()
	if problems := strings.Join(a.problems(), ";"); !strings.Contains(problems, "1 entries refused") {
		t.Errorf("problems %q", problems)
	}
}

func TestAgent_FullBufferPausesReading(t *testing.T) {
	server := newStoreServer()
	addr, _ := server.serve(t, "127.0.0.1:0")
	server.setAnswer(func(*blazelogv1.LogBatch) *blazelogv1.StreamResponse {
		return &blazelogv1.StreamResponse{Error: "database is away", Retry: true}
	})
	a := newTestAgent(t, addr)
	a.cfg.BufferMaxSize = 100 * 1024
	a.start(t)
	for i := 0; i < 5000; i += 500 {
		a.write(t, i, i+500)
		time.Sleep(30 * time.Millisecond)
	}
	eventually(t, "the full buffer is reported", func() bool {
		return atomic.LoadUint64(&a.bufferFull) > 0
	})
	server.setAnswer(nil)
	eventually(t, "all are stored", func() bool { return server.count() == 5000 && a.BufferLen() == 0 })
}

func TestAgent_StopWhileBufferIsFull(t *testing.T) {
	addr := freeAddr(t)
	a := newTestAgent(t, addr)
	a.cfg.BufferMaxSize = 20 * 1024
	a.start(t)
	for i := 0; i < 5000; i += 500 {
		a.write(t, i, i+500)
		time.Sleep(30 * time.Millisecond)
	}
	eventually(t, "the buffer is full", func() bool { return atomic.LoadUint64(&a.bufferFull) > 0 })
	stopped := make(chan struct{})
	go func() { a.stop(); close(stopped) }()
	select {
	case <-stopped:
	case <-time.After(5 * time.Second):
		t.Fatal("the agent does not stop while its buffer is full")
	}

	server := newStoreServer()
	server.serve(t, addr)
	a.start(t)
	eventually(t, "all are stored", func() bool { return server.count() == 5000 && a.BufferLen() == 0 })
	server.expectOnce(t)
}

func TestAgent_CrashBeforePositionsAreSaved(t *testing.T) {
	for name, project := range map[string]string{"the agent's project": "", "a project of the source": "shop-b"} {
		t.Run(name, func(t *testing.T) { crashBeforePositionsAreSaved(t, project) })
	}
}

func crashBeforePositionsAreSaved(t *testing.T, project string) {
	a := newTestAgent(t, freeAddr(t))
	a.cfg.Sources[0].ProjectID = project
	positions := filepath.Join(a.cfg.BufferDir, "positions.json")
	a.start(t)
	a.write(t, 0, 10)
	eventually(t, "10 entries are on disk", func() bool { return a.BufferLen() == 10 })
	time.Sleep(200 * time.Millisecond)
	old, err := os.ReadFile(positions)
	if err != nil {
		t.Fatal(err)
	}
	a.write(t, 10, 100)
	eventually(t, "100 entries are on disk", func() bool { return a.BufferLen() == 100 })
	a.stop()
	if err := os.WriteFile(positions, old, 0600); err != nil {
		t.Fatal(err)
	}

	a.start(t)
	a.write(t, 100, 110)
	eventually(t, "the new entries are on disk", func() bool { return a.BufferLen() >= 110 })
	time.Sleep(300 * time.Millisecond)
	if n := a.BufferLen(); n != 110 {
		t.Errorf("%d entries on disk, want 110", n)
	}
}

func TestAgent_SendsABufferOfTheFirstFormat(t *testing.T) {
	server := newStoreServer()
	addr, _ := server.serve(t, "127.0.0.1:0")
	a := newTestAgent(t, addr)
	var data []byte
	for i := range 20 {
		record, err := proto.Marshal(&blazelogv1.LogEntry{Message: fmt.Sprintf("old entry %d", i)})
		if err != nil {
			t.Fatal(err)
		}
		data = append(binary.BigEndian.AppendUint32(data, uint32(len(record))), record...)
	}
	if err := os.MkdirAll(a.cfg.BufferDir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(a.cfg.BufferDir, "buffer.dat"), data, 0600); err != nil {
		t.Fatal(err)
	}
	a.start(t)
	eventually(t, "all are stored", func() bool { return server.count() == 20 && a.BufferLen() == 0 })
}

func TestLastEnds_KeepsEachFileOfEachSource(t *testing.T) {
	var ends []position.Position
	for offset := int64(1); offset <= 3; offset++ {
		for _, source := range []string{"a", "b"} {
			for inode := uint64(1); inode <= 2; inode++ {
				ends = append(ends, position.Position{Source: source, Pattern: source + ".log",
					File: position.FileID{Inode: inode}, Offset: offset})
			}
		}
	}
	note, err := encodeEnds(lastEnds(ends))
	if err != nil {
		t.Fatal(err)
	}
	got, err := decodeEnds(note)
	if err != nil {
		t.Fatal(err)
	}
	if want := ends[len(ends)-4:]; !slices.Equal(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

// staleServer refuses the first of 500 entries, and answers the resent ones with
// acknowledgements of the first sending.
type staleServer struct {
	*storeServer
	resent chan struct{}
}

func (s *staleServer) StreamLogs(stream blazelogv1.LogService_StreamLogsServer) error {
	var sequences []uint64
	for entries := 0; entries < 500; {
		batch, err := stream.Recv()
		if err != nil {
			return err
		}
		entries += len(batch.Entries)
		sequences = append(sequences, batch.Sequence)
	}
	if err := stream.Send(&blazelogv1.StreamResponse{AckedSequence: sequences[0], Error: "away", Retry: true}); err != nil {
		return err
	}
	if _, err := stream.Recv(); err != nil {
		return err
	}
	for _, sequence := range sequences[1:] {
		if err := stream.Send(&blazelogv1.StreamResponse{AckedSequence: sequence}); err != nil {
			return err
		}
	}
	close(s.resent)
	<-stream.Context().Done()
	return nil
}

func TestAgent_IgnoresAcknowledgementsFromBeforeARetry(t *testing.T) {
	server := &staleServer{newStoreServer(), make(chan struct{})}
	addr, grpcServer := serve(t, server, "127.0.0.1:0")
	a := newTestAgent(t, addr)
	a.start(t)
	a.write(t, 0, 500)
	select {
	case <-server.resent:
	case <-time.After(15 * time.Second):
		t.Fatal("the entries were not sent again")
	}
	time.Sleep(200 * time.Millisecond)
	if n := a.BufferLen(); n != 500 {
		t.Errorf("%d entries on disk, want 500", n)
	}
	grpcServer.Stop()
}

func TestAgent_LeavesAServerThatDoesNotAnswer(t *testing.T) {
	old := ackTimeout
	ackTimeout = 300 * time.Millisecond
	t.Cleanup(func() { ackTimeout = old })
	server := &silentServer{storeServer: newStoreServer()}
	addr, _ := serve(t, server, "127.0.0.1:0")
	a := newTestAgent(t, addr)
	a.start(t)
	t.Cleanup(a.stop)
	time.Sleep(2 * ackTimeout) // the time counts from sending, not from connecting
	a.write(t, 0, 50)
	eventually(t, "all are stored", func() bool { return server.count() == 50 && a.BufferLen() == 0 })
}

// silentServer never answers on the first stream.
type silentServer struct {
	*storeServer
	streams atomic.Int32
}

func (s *silentServer) StreamLogs(stream blazelogv1.LogService_StreamLogsServer) error {
	if s.streams.Add(1) == 1 {
		<-stream.Context().Done()
		return nil
	}
	return s.storeServer.StreamLogs(stream)
}

func TestAgent_BatchSizeLimits(t *testing.T) {
	server := newStoreServer()
	server.maxBatch = 30
	addr, _ := server.serve(t, "127.0.0.1:0")
	a := newTestAgent(t, addr)
	a.cfg.BatchSize = 500
	a.start(t)
	if a.config.BatchSize != maxBatchSize {
		t.Errorf("batch size %d, want %d", a.config.BatchSize, maxBatchSize)
	}
	a.write(t, 0, 200)
	eventually(t, "all are stored", func() bool { return server.count() == 200 })
	if server.largest > 30 {
		t.Errorf("a batch had %d entries, the server takes 30", server.largest)
	}
}

func TestNew_KeepsGeneratedID(t *testing.T) {
	dir := t.TempDir()
	var ids []string
	for i := 0; i < 2; i++ {
		a, err := New(&Config{BufferDir: dir})
		if err != nil {
			t.Fatal(err)
		}
		closeLanes(a.lanes)
		ids = append(ids, a.config.ID)
	}
	if ids[0] == "" || ids[0] != ids[1] {
		t.Errorf("agent IDs %q, want the same one twice", ids)
	}
}

func TestEntryID(t *testing.T) {
	pos := position.Position{Source: "app", File: position.FileID{Device: 1, Inode: 2, Head: "h"}, Offset: 10}
	id := entryID("a", &pos)
	if again := entryID("a", &pos); again != id {
		t.Errorf("IDs %s and %s for the same entry", id, again)
	}
	next, otherFile := pos, pos
	next.Offset = 20
	otherFile.File.Inode = 3
	seen := map[string]bool{id: true}
	for name, other := range map[string]string{
		"another agent":  entryID("b", &pos),
		"another offset": entryID("a", &next),
		"another file":   entryID("a", &otherFile),
		"no position":    entryID("a", nil),
	} {
		if len(other) != 36 || seen[other] {
			t.Errorf("%s: ID %q", name, other)
		}
		seen[other] = true
	}
}

func TestToProtoLogEntry_AlwaysFitsInAMessage(t *testing.T) {
	huge := strings.Repeat("ż", 5*1024*1024)
	entry := ToProtoLogEntry(&models.LogEntry{
		Message: "caf\xe9 " + huge,
		Raw:     huge,
		Labels:  map[string]string{"k": "caf\xe9"},
		Fields: map[string]interface{}{
			"context": map[string]interface{}{"list": []interface{}{"caf\xe9", 1.0}},
			"trace":   huge,
			"broken":  make(chan int),
		},
	})
	data, err := marshalEntry(entry)
	if err != nil {
		t.Fatal(err)
	}
	if len(data) > maxBatchBytes {
		t.Errorf("entry has %d bytes, a batch may have %d", len(data), maxBatchBytes)
	}
	if entry.Timestamp.AsTime().Year() < 2000 {
		t.Errorf("entry without a time got %v", entry.Timestamp.AsTime())
	}
	if !strings.HasPrefix(entry.Message, "caf\uFFFD żż") || !utf8.ValidString(entry.Message) {
		t.Errorf("message starts with %q", entry.Message[:20])
	}
	fields := entry.Fields.AsMap()
	if fmt.Sprint(fields["context"]) != "map[list:[caf\uFFFD 1]]" {
		t.Errorf("context = %v", fields["context"])
	}
	if _, ok := fields["broken"]; ok || len(fields) != 2 {
		t.Errorf("%d fields left, want context and trace", len(fields))
	}

	late := ToProtoLogEntry(&models.LogEntry{Timestamp: time.Date(9999, 1, 1, 0, 0, 0, 0, time.UTC)})
	if year := late.Timestamp.AsTime().Year(); year > 2105 {
		t.Errorf("a time the database cannot hold stayed: year %d", year)
	}

	many := map[string]interface{}{}
	for i := 0; i < 100; i++ {
		many[fmt.Sprint(i)] = huge
	}
	data, err = marshalEntry(ToProtoLogEntry(&models.LogEntry{Message: "m", Fields: many}))
	if err != nil {
		t.Fatal(err)
	}
	stored := &blazelogv1.LogEntry{}
	if err := proto.Unmarshal(data, stored); err != nil {
		t.Fatal(err)
	}
	if stored.Fields != nil || stored.Message != "m" {
		t.Error("fields over the limit must be left out, the rest kept")
	}
}

func TestConnManager_KeepsAConnectionThatReplacedTheBrokenOne(t *testing.T) {
	server := newStoreServer()
	addr, _ := server.serve(t, "127.0.0.1:0")
	cm := NewConnManager(&ConnManagerConfig{ServerAddress: addr, Key: Key{Value: "k"}, AgentInfo: &blazelogv1.AgentInfo{AgentId: "a"},
		InitialBackoff: 10 * time.Millisecond, MaxBackoff: 20 * time.Millisecond})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go cm.Run(ctx)
	defer cm.Close()
	eventually(t, "connected", cm.IsConnected)

	first := cm.Client()
	cm.TriggerReconnect(first)
	eventually(t, "the connection is replaced", func() bool { return cm.IsConnected() && cm.Client() != first })
	second := cm.Client()
	cm.TriggerReconnect(first)
	time.Sleep(100 * time.Millisecond)
	if cm.Client() != second {
		t.Error("a late report about the old connection replaced the new one")
	}
}

func TestAgent_DrainsBacklogWhenPositionsCannotBeSaved(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root can write to any directory")
	}
	addr := freeAddr(t)
	a := newTestAgent(t, addr)
	positions := filepath.Join(a.cfg.BufferDir, "positions.json")
	a.start(t)
	a.write(t, 0, 10)
	eventually(t, "10 entries are on disk", func() bool { return a.BufferLen() == 10 })
	time.Sleep(200 * time.Millisecond)
	old, err := os.ReadFile(positions)
	if err != nil {
		t.Fatal(err)
	}
	a.write(t, 10, 100)
	eventually(t, "100 entries are on disk", func() bool { return a.BufferLen() == 100 })
	a.stop()
	if err := os.WriteFile(positions, old, 0600); err != nil {
		t.Fatal(err)
	}

	if err := os.Chmod(a.cfg.BufferDir, 0500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(a.cfg.BufferDir, 0700) })

	server := newStoreServer()
	server.serve(t, addr)
	a.start(t)
	eventually(t, "buffered entries drain while positions cannot be saved", func() bool {
		return server.count() == 100 && a.BufferLen() == 0
	})

	// New lines must wait until positions can be persisted.
	a.write(t, 100, 110)
	time.Sleep(300 * time.Millisecond)
	if got := server.count(); got != 100 {
		t.Fatalf("got %d entries while positions are read-only, want 100", got)
	}
	if !slices.ContainsFunc(a.problems(), func(p string) bool { return strings.Contains(p, "read positions could not be saved") }) {
		t.Fatalf("problems() = %v, want read positions warning", a.problems())
	}

	// Restarting while positions still cannot be saved must not re-read drained entries.
	a.stop()
	a.start(t)
	time.Sleep(300 * time.Millisecond)
	if got := server.count(); got != 100 {
		t.Fatalf("after restart while read-only got %d entries, want 100", got)
	}

	// Once space/permissions return, positions are saved and new lines are read.
	if err := os.Chmod(a.cfg.BufferDir, 0700); err != nil {
		t.Fatal(err)
	}
	eventually(t, "new entries are read after positions save succeeds", func() bool {
		return server.count() == 110 && a.BufferLen() == 0
	})
	if slices.ContainsFunc(a.problems(), func(p string) bool { return strings.Contains(p, "read positions could not be saved") }) {
		t.Fatalf("problems() still reports unsaved positions after recovery: %v", a.problems())
	}
	server.expectOnce(t)
}

func TestAgent_StartsWhenFileVanishedAndPositionsReadOnly(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root can write to any directory")
	}
	addr := freeAddr(t)
	a := newTestAgent(t, addr)
	a.start(t)
	a.write(t, 0, 10)
	eventually(t, "10 entries are on disk", func() bool { return a.BufferLen() == 10 })
	a.stop()

	if err := os.Remove(a.cfg.Sources[0].Path); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(a.cfg.BufferDir, 0500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(a.cfg.BufferDir, 0700) })

	server := newStoreServer()
	server.serve(t, addr)
	a.start(t)
	eventually(t, "buffered entries drain even when vanished file cannot be forgotten on disk", func() bool {
		return server.count() == 10 && a.BufferLen() == 0
	})
	server.expectOnce(t)

	// Once permissions return, the unsaved Forget change is retried without new log lines.
	if err := os.Chmod(a.cfg.BufferDir, 0700); err != nil {
		t.Fatal(err)
	}
	eventually(t, "unsaved positions from startup resume are persisted", func() bool {
		return !a.positions.Unsaved()
	})
}

func TestAgent_LeavesAServerThatBlocksSend(t *testing.T) {
	old := ackTimeout
	ackTimeout = 300 * time.Millisecond
	t.Cleanup(func() { ackTimeout = old })
	server := &silentServer{storeServer: newStoreServer()}
	addr, _ := serve(t, server, "127.0.0.1:0")
	a := newTestAgent(t, addr)
	a.cfg.BatchSize = 10
	a.start(t)
	t.Cleanup(a.stop)

	// 60 entries of ~50 KiB (~3 MiB total) exceed HTTP/2 flow control on a stream that never reads.
	f, err := os.OpenFile(a.cfg.Sources[0].Path, os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal(err)
	}
	pad := strings.Repeat("x", 50*1024)
	for i := range 60 {
		if _, err := fmt.Fprintf(f, "entry %d %s\n", i, pad); err != nil {
			f.Close()
			t.Fatal(err)
		}
	}
	f.Close()

	eventually(t, "all 60 large entries are stored after leaving blocked stream", func() bool {
		return server.count() == 60 && a.BufferLen() == 0
	})
}

func TestAgent_SmallBufferLimitCapsFirstWrite(t *testing.T) {
	a := newTestAgent(t, freeAddr(t))
	a.cfg.BufferMaxSize = 100 * 1024
	a.start(t)
	t.Cleanup(a.stop)

	f, err := os.OpenFile(a.cfg.Sources[0].Path, os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal(err)
	}
	pad := strings.Repeat("z", 55*1024)
	for i := range 2 {
		if _, err := fmt.Fprintf(f, "big %d %s\n", i, pad); err != nil {
			f.Close()
			t.Fatal(err)
		}
	}
	f.Close()

	eventually(t, "second large entry pauses on small buffer limit", func() bool {
		return atomic.LoadUint64(&a.bufferFull) > 0
	})
	if got := a.BufferLen(); got != 1 {
		t.Fatalf("BufferLen = %d, want 1 (second entry must not exceed BufferMaxSize in first write)", got)
	}
}
