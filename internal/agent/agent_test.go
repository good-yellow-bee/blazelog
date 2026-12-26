package agent

import (
	"context"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/good-yellow-bee/blazelog/internal/agent/buffer"
	"github.com/good-yellow-bee/blazelog/internal/models"
	"github.com/good-yellow-bee/blazelog/internal/position"
	blazelogv1 "github.com/good-yellow-bee/blazelog/internal/proto/blazelog/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/protobuf/proto"
)

func TestToProtoLogLevel(t *testing.T) {
	tests := []struct {
		input models.LogLevel
		want  blazelogv1.LogLevel
	}{
		{models.LevelDebug, blazelogv1.LogLevel_LOG_LEVEL_DEBUG},
		{models.LevelInfo, blazelogv1.LogLevel_LOG_LEVEL_INFO},
		{models.LevelWarning, blazelogv1.LogLevel_LOG_LEVEL_WARNING},
		{models.LevelError, blazelogv1.LogLevel_LOG_LEVEL_ERROR},
		{models.LevelFatal, blazelogv1.LogLevel_LOG_LEVEL_FATAL},
		{models.LevelUnknown, blazelogv1.LogLevel_LOG_LEVEL_UNSPECIFIED},
	}

	for _, tt := range tests {
		t.Run(string(tt.input), func(t *testing.T) {
			got := ToProtoLogLevel(tt.input)
			if got != tt.want {
				t.Errorf("ToProtoLogLevel(%v) = %v, want %v", tt.input, got, tt.want)
			}
		})
	}
}

func TestToProtoLogType(t *testing.T) {
	tests := []struct {
		input models.LogType
		want  blazelogv1.LogType
	}{
		{models.LogTypeNginx, blazelogv1.LogType_LOG_TYPE_NGINX},
		{models.LogTypeShopware, blazelogv1.LogType_LOG_TYPE_SHOPWARE},
		{models.LogTypePHP, blazelogv1.LogType_LOG_TYPE_PHP},
		{models.LogTypeWooCommerce, blazelogv1.LogType_LOG_TYPE_WOOCOMMERCE},
		{models.LogTypeApache, blazelogv1.LogType_LOG_TYPE_APACHE},
		{models.LogTypeMagento, blazelogv1.LogType_LOG_TYPE_MAGENTO},
		{models.LogTypePrestaShop, blazelogv1.LogType_LOG_TYPE_PRESTASHOP},
		{models.LogTypeWordPress, blazelogv1.LogType_LOG_TYPE_WORDPRESS},
		{models.LogTypeUnknown, blazelogv1.LogType_LOG_TYPE_UNSPECIFIED},
	}

	for _, tt := range tests {
		t.Run(string(tt.input), func(t *testing.T) {
			got := ToProtoLogType(tt.input)
			if got != tt.want {
				t.Errorf("ToProtoLogType(%v) = %v, want %v", tt.input, got, tt.want)
			}
		})
	}
}

func TestToProtoLogEntry(t *testing.T) {
	now := time.Now()
	entry := &models.LogEntry{
		Timestamp:  now,
		Level:      models.LevelError,
		Message:    "test error message",
		Source:     "nginx-access",
		Type:       models.LogTypeNginx,
		Raw:        "raw log line",
		FilePath:   "/var/log/nginx/access.log",
		LineNumber: 42,
		Labels:     map[string]string{"env": "prod"},
		Fields:     map[string]interface{}{"status": 500},
	}

	proto := ToProtoLogEntry(entry)

	if proto.Level != blazelogv1.LogLevel_LOG_LEVEL_ERROR {
		t.Errorf("Level = %v, want ERROR", proto.Level)
	}
	if proto.Message != "test error message" {
		t.Errorf("Message = %v, want 'test error message'", proto.Message)
	}
	if proto.Source != "nginx-access" {
		t.Errorf("Source = %v, want 'nginx-access'", proto.Source)
	}
	if proto.Type != blazelogv1.LogType_LOG_TYPE_NGINX {
		t.Errorf("Type = %v, want NGINX", proto.Type)
	}
	if proto.FilePath != "/var/log/nginx/access.log" {
		t.Errorf("FilePath = %v, want '/var/log/nginx/access.log'", proto.FilePath)
	}
	if proto.LineNumber != 42 {
		t.Errorf("LineNumber = %v, want 42", proto.LineNumber)
	}
	if proto.Labels["env"] != "prod" {
		t.Errorf("Labels[env] = %v, want 'prod'", proto.Labels["env"])
	}
}

func TestToProtoLogEntryNil(t *testing.T) {
	proto := ToProtoLogEntry(nil)
	if proto != nil {
		t.Errorf("ToProtoLogEntry(nil) = %v, want nil", proto)
	}
}

func TestCollector(t *testing.T) {
	// Create temp directory and log file
	tmpDir := t.TempDir()
	logFile := filepath.Join(tmpDir, "test.log")

	// Write nginx access log line
	logLine := `192.168.1.1 - - [14/Dec/2024:10:00:00 +0000] "GET /index.html HTTP/1.1" 200 1234 "-" "Mozilla/5.0"`
	if err := os.WriteFile(logFile, []byte(logLine+"\n"), 0644); err != nil {
		t.Fatalf("write log file: %v", err)
	}

	// Create collector
	src := SourceConfig{
		Name:   "test-nginx",
		Type:   "nginx",
		Path:   logFile,
		Follow: false,
	}
	collector, err := NewCollector(&src, map[string]string{"test": "true"}, nil)
	if err != nil {
		t.Fatalf("NewCollector: %v", err)
	}

	// Start collector with context
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	if err := collector.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer collector.Stop()

	// Read entry
	select {
	case entry := <-collector.Entries():
		if entry == nil {
			t.Fatal("got nil entry")
		}
		if entry.Source != "test-nginx" {
			t.Errorf("Source = %v, want 'test-nginx'", entry.Source)
		}
		if entry.Labels["test"] != "true" {
			t.Errorf("Labels[test] = %v, want 'true'", entry.Labels["test"])
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timeout waiting for entry")
	}
}

func TestCollectorUnknownParser(t *testing.T) {
	src := SourceConfig{
		Name: "test",
		Type: "nonexistent-parser-type",
		Path: "/tmp/test.log",
	}
	_, err := NewCollector(&src, nil, nil)
	if err == nil {
		t.Fatal("expected error for unknown parser type")
	}
}

// mockLogServer implements LogServiceServer for testing.
type mockLogServer struct {
	blazelogv1.UnimplementedLogServiceServer
	registrations chan *blazelogv1.RegisterRequest
	batches       chan *blazelogv1.LogBatch
}

func newMockLogServer() *mockLogServer {
	return &mockLogServer{
		registrations: make(chan *blazelogv1.RegisterRequest, 10),
		batches:       make(chan *blazelogv1.LogBatch, 100),
	}
}

func (s *mockLogServer) Register(ctx context.Context, req *blazelogv1.RegisterRequest) (*blazelogv1.RegisterResponse, error) {
	s.registrations <- req
	return &blazelogv1.RegisterResponse{
		Success: true,
		AgentId: "test-agent-123",
	}, nil
}

func (s *mockLogServer) StreamLogs(stream blazelogv1.LogService_StreamLogsServer) error {
	for {
		batch, err := stream.Recv()
		if err != nil {
			return err
		}
		s.batches <- batch
	}
}

func (s *mockLogServer) Heartbeat(ctx context.Context, req *blazelogv1.HeartbeatRequest) (*blazelogv1.HeartbeatResponse, error) {
	return &blazelogv1.HeartbeatResponse{
		Acknowledged: true,
	}, nil
}

func TestClientRegister(t *testing.T) {
	ctx := context.Background()

	// Start mock server
	var lc net.ListenConfig
	lis, err := lc.Listen(ctx, "tcp", "localhost:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer lis.Close()

	server := grpc.NewServer()
	mockServer := newMockLogServer()
	blazelogv1.RegisterLogServiceServer(server, mockServer)

	go server.Serve(lis)
	defer server.Stop()

	// Create client
	client, err := NewClient(lis.Addr().String(), nil, Key{Value: "k"})
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	defer client.Close()

	// Register
	info := &blazelogv1.AgentInfo{
		AgentId:  "my-agent",
		Name:     "test-agent",
		Hostname: "localhost",
	}
	resp, err := client.Register(ctx, info)
	if err != nil {
		t.Fatalf("Register: %v", err)
	}

	if !resp.Success {
		t.Error("expected registration success")
	}
	if client.AgentID() != "test-agent-123" {
		t.Errorf("AgentID = %v, want 'test-agent-123'", client.AgentID())
	}

	// Verify registration was received
	select {
	case req := <-mockServer.registrations:
		if req.Agent.Name != "test-agent" {
			t.Errorf("registered name = %v, want 'test-agent'", req.Agent.Name)
		}
	case <-time.After(time.Second):
		t.Fatal("timeout waiting for registration")
	}
}

func marshalEntries(t *testing.T, entries ...*blazelogv1.LogEntry) [][]byte {
	t.Helper()
	var out [][]byte
	for _, entry := range entries {
		data, err := proto.Marshal(entry)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, data)
	}
	return out
}

func TestClientSendBatch(t *testing.T) {
	ctx := context.Background()

	// Start mock server
	var lc net.ListenConfig
	lis, err := lc.Listen(ctx, "tcp", "localhost:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer lis.Close()

	server := grpc.NewServer()
	mockServer := newMockLogServer()
	blazelogv1.RegisterLogServiceServer(server, mockServer)

	go server.Serve(lis)
	defer server.Stop()

	// Create and connect client
	conn, err := grpc.NewClient(
		lis.Addr().String(),
		grpc.WithTransportCredentials(insecure.NewCredentials()),
	)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer conn.Close()

	client := &Client{
		conn:    conn,
		client:  blazelogv1.NewLogServiceClient(conn),
		agentID: "test-agent",
	}

	// Start stream
	stream, err := client.OpenStream(ctx)
	if err != nil {
		t.Fatalf("OpenStream: %v", err)
	}

	// Send batch
	entries := marshalEntries(t, &blazelogv1.LogEntry{Message: "test log 1"}, &blazelogv1.LogEntry{Message: "test log 2"})
	if _, err := stream.Send("shop-a", entries); err != nil {
		t.Fatalf("Send: %v", err)
	}

	// Verify batch was received
	select {
	case batch := <-mockServer.batches:
		if batch.ProjectId != "shop-a" {
			t.Errorf("project = %q, want shop-a", batch.ProjectId)
		}
		if len(batch.Entries) != 2 {
			t.Errorf("batch size = %d, want 2", len(batch.Entries))
		}
		if batch.AgentId != "test-agent" || batch.Sequence != 1 {
			t.Errorf("agent %q, sequence %d, want test-agent and 1", batch.AgentId, batch.Sequence)
		}
		if batch.Entries[0].Message != "test log 1" {
			t.Errorf("entry 0 message = %v, want 'test log 1'", batch.Entries[0].Message)
		}
	case <-time.After(time.Second):
		t.Fatal("timeout waiting for batch")
	}
}

func TestAgentConfig(t *testing.T) {
	cfg := &Config{
		ID:            "test-id",
		Name:          "test-agent",
		ServerAddress: "localhost:9443",
		BufferDir:     t.TempDir(),
		Sources: []SourceConfig{
			{Name: "test", Type: "nginx", Path: "/var/log/test.log"},
		},
	}

	agent, err := New(cfg)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer closeLanes(agent.lanes)

	// Check defaults
	if agent.config.BatchSize != 100 {
		t.Errorf("BatchSize = %d, want 100", agent.config.BatchSize)
	}
	if agent.config.FlushInterval != time.Second {
		t.Errorf("FlushInterval = %v, want 1s", agent.config.FlushInterval)
	}
}

func TestCollector_OmitsLineNumber(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "app.log")
	if err := os.WriteFile(path, []byte("first line\nsecond line\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := NewCollector(&SourceConfig{
		Name:    "app",
		Type:    "auto",
		Path:    path,
		Follow:  false,
		StartAt: StartAtBeginning,
	}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := c.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer c.Stop()

	var got []*models.LogEntry
	for entry := range c.Entries() {
		got = append(got, entry)
	}
	if len(got) != 2 {
		t.Fatalf("got %d entries, want 2", len(got))
	}
	for i, entry := range got {
		if entry.LineNumber != 0 {
			t.Errorf("entry %d LineNumber = %d, want 0", i, entry.LineNumber)
		}
	}
}

func TestEncodeEndsBounded(t *testing.T) {
	ends := make([]position.Position, 12)
	for i := range ends {
		ends[i] = position.Position{
			Source:  "app",
			Pattern: "/var/log/*.log",
			Path:    fmt.Sprintf("/var/log/service-%02d.log", i),
			Offset:  int64((i + 1) * 100),
			File:    position.FileID{Device: 1, Inode: uint64(i + 1), Head: "abcd1234", HeadLen: 8},
		}
	}

	single, err := encodeEnds(ends)
	if err != nil {
		t.Fatal(err)
	}
	oneChunk, err := encodeEndsBounded(ends, len(single))
	if err != nil {
		t.Fatal(err)
	}
	if len(oneChunk) != 1 || string(oneChunk[0]) != string(single) {
		t.Fatalf("single-chunk encoding diverged: got %d chunks", len(oneChunk))
	}

	limit := len(single) / 3
	chunks, err := encodeEndsBounded(ends, limit)
	if err != nil {
		t.Fatal(err)
	}
	if len(chunks) < 3 {
		t.Fatalf("got %d chunks with limit %d, want >= 3", len(chunks), limit)
	}
	var decoded []position.Position
	for i, c := range chunks {
		if len(c) > limit {
			t.Fatalf("chunk %d size %d exceeds limit %d", i, len(c), limit)
		}
		part, err := decodeEnds(c)
		if err != nil {
			t.Fatalf("decodeEnds(chunk %d): %v", i, err)
		}
		decoded = append(decoded, part...)
	}
	if len(decoded) != len(ends) {
		t.Fatalf("decoded %d positions, want %d", len(decoded), len(ends))
	}
	for i := range ends {
		if decoded[i] != ends[i] {
			t.Fatalf("position %d = %+v, want %+v", i, decoded[i], ends[i])
		}
	}

	empty, err := encodeEndsBounded(nil, 10)
	if err != nil || len(empty) != 1 || string(empty[0]) != "[]" {
		t.Fatalf("empty encodeEndsBounded = %q, %v", empty, err)
	}
	if _, err := encodeEndsBounded(ends[:1], 10); err == nil {
		t.Fatalf("expected error when single position exceeds limit")
	}
}

func TestAgent_SplitsConsolidatedRecoveryNotesWithinLimit(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root can write to any directory")
	}
	origLimit := maxRecoveryNoteBytes
	maxRecoveryNoteBytes = 400
	t.Cleanup(func() { maxRecoveryNoteBytes = origLimit })

	dir := t.TempDir()
	b, err := buffer.NewDiskBuffer(buffer.Config{Dir: dir})
	if err != nil {
		t.Fatal(err)
	}
	for i := range 6 {
		end := position.Position{
			Source:  "app",
			Pattern: "/var/log/*.log",
			Path:    fmt.Sprintf("/var/log/file-%02d.log", i),
			Offset:  int64((i + 1) * 50),
			File:    position.FileID{Device: 1, Inode: uint64(i + 10), Head: "12345678", HeadLen: 8},
		}
		note, err := encodeEnds([]position.Position{end})
		if err != nil {
			t.Fatal(err)
		}
		if err := b.Write([][]byte{[]byte("entry")}, note); err != nil {
			t.Fatal(err)
		}
	}
	if err := b.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "project"), []byte("\n"), 0600); err != nil {
		t.Fatal(err)
	}

	if err := os.Chmod(dir, 0500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0700) })

	a, err := New(&Config{BufferDir: dir, ID: "agent-split-notes"})
	if err != nil {
		t.Fatalf("New on read-only BufferDir failed: %v", err)
	}
	if !a.positions.Unsaved() {
		t.Fatalf("expected unsaved restored positions")
	}
	// Drain all entries so shrinkToNote persists the split recovery notes.
	l := a.lanes[0]
	for l.buffer.Len() > 0 {
		batch, err := l.buffer.Next(10, 1024*1024)
		if err != nil {
			t.Fatal(err)
		}
		if err := l.buffer.Ack(batch); err != nil {
			t.Fatal(err)
		}
	}
	closeLanes(a.lanes)

	// Reopen and verify every file position was preserved in bounded notes.
	reopened, err := buffer.NewDiskBuffer(buffer.Config{Dir: dir})
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	notes := reopened.Notes()
	if len(notes) < 2 {
		t.Fatalf("expected multiple bounded recovery notes, got %d", len(notes))
	}
	var restored []position.Position
	for i, note := range notes {
		if len(note) > maxRecoveryNoteBytes {
			t.Fatalf("note %d size %d exceeds %d", i, len(note), maxRecoveryNoteBytes)
		}
		part, err := decodeEnds(note)
		if err != nil {
			t.Fatalf("decodeEnds(note %d): %v", i, err)
		}
		restored = append(restored, part...)
	}
	if len(restored) != 6 {
		t.Fatalf("restored %d positions, want 6", len(restored))
	}
}
