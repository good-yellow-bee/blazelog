package server

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	"github.com/good-yellow-bee/blazelog/internal/agent"
	"github.com/good-yellow-bee/blazelog/internal/models"
	blazelogv1 "github.com/good-yellow-bee/blazelog/internal/proto/blazelog/v1"
	"github.com/good-yellow-bee/blazelog/internal/security"
)

const testKey = "blza_test"

// fakeAgents is an AgentStore the test can change at any time.
type fakeAgents struct {
	mu     sync.Mutex
	agents map[string]models.Agent // by key
	err    error
}

func newFakeAgents(projects ...string) *fakeAgents {
	return &fakeAgents{agents: map[string]models.Agent{
		testKey: {ID: "agent-1", Name: "shop-agent", ProjectIDs: projects},
	}}
}

func (f *fakeAgents) GetByKeyHash(_ context.Context, hash string) (*models.Agent, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return nil, f.err
	}
	for key, a := range f.agents {
		if models.HashAgentKey(key) == hash {
			return &a, nil
		}
	}
	return nil, nil
}

func (f *fakeAgents) change(change func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	change()
}

// withKey sends the key with every call of a client.
func withKey(key string) grpc.DialOption { return grpc.WithPerRPCCredentials(keyOnly(key)) }

type keyOnly string

func (k keyOnly) GetRequestMetadata(context.Context, ...string) (map[string]string, error) {
	return map[string]string{"authorization": "Bearer " + string(k)}, nil
}
func (keyOnly) RequireTransportSecurity() bool { return false }

func TestAgentsNeedAValidKey(t *testing.T) {
	handler := NewHandler(NewProcessor(false, nil, 30), newFakeAgents("shop-a"), false)
	defer handler.Stop()

	for name, tc := range map[string]struct {
		md   metadata.MD
		want string
	}{
		"no key":    {nil, "sent no key"},
		"empty key": {metadata.Pairs("authorization", "Bearer "), "sent no key"},
		"wrong key": {metadata.Pairs("authorization", "Bearer blza_other"), "unknown agent key"},
	} {
		ctx := metadata.NewIncomingContext(context.Background(), tc.md)
		_, registerErr := handler.Register(ctx, &blazelogv1.RegisterRequest{Agent: &blazelogv1.AgentInfo{AgentId: "agent-1"}})
		_, heartbeatErr := handler.Heartbeat(ctx, &blazelogv1.HeartbeatRequest{AgentId: "agent-1"})
		for call, err := range map[string]error{"Register": registerErr, "Heartbeat": heartbeatErr} {
			if status.Code(err) != codes.Unauthenticated || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("%s with %s: %v, want Unauthenticated: %s", call, name, err, tc.want)
			}
		}
	}
	if handler.AgentCount() != 0 {
		t.Error("a refused agent is counted as registered")
	}
}

func TestStreamLogs_NeedsAValidKey(t *testing.T) {
	buf := &fakeBuffer{added: make(chan addedBatch, 10)}
	addr, _, _ := runServer(t, &Config{LogBuffer: buf, RetentionDays: 30, Agents: newFakeAgents("shop-a")})
	for name, options := range map[string][]grpc.DialOption{"no key": nil, "wrong key": {withKey("blza_other")}} {
		stream, err := dial(t, addr, options...).StreamLogs(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		_ = stream.Send(&blazelogv1.LogBatch{Sequence: 1, ProjectId: "shop-a", Entries: []*blazelogv1.LogEntry{{}}}) // the stream may be closed already
		if _, err := stream.Recv(); status.Code(err) != codes.Unauthenticated {
			t.Errorf("%s: %v, want Unauthenticated", name, err)
		}
	}
	if len(buf.added) != 0 {
		t.Error("entries of a refused agent reached the log buffer")
	}
}

func TestRegister_NamesTheRefusedSources(t *testing.T) {
	handler := NewHandler(NewProcessor(false, nil, 30), newFakeAgents("shop-a", "shop-b"), false)
	defer handler.Stop()
	ctx := metadata.NewIncomingContext(context.Background(), metadata.Pairs("authorization", "Bearer "+testKey))
	resp, err := handler.Register(ctx, &blazelogv1.RegisterRequest{Agent: &blazelogv1.AgentInfo{Sources: []*blazelogv1.LogSource{
		{Name: "good", ProjectId: "shop-b"}, {Name: "foreign", ProjectId: "shop-c"}, {Name: "unnamed"},
	}}})
	if err != nil || !resp.Success || resp.AgentId != "agent-1" {
		t.Fatalf("Register: %v, %v", resp, err)
	}
	if len(resp.RefusedSources) != 2 ||
		!strings.Contains(resp.RefusedSources[0], `"foreign" is refused: project "shop-c"`) ||
		!strings.Contains(resp.RefusedSources[1], `"unnamed" is refused`) {
		t.Errorf("refused sources %q", resp.RefusedSources)
	}
}

func TestStreamLogs_StoresOnlyInTheAgentsProjects(t *testing.T) {
	buf := &fakeBuffer{added: make(chan addedBatch, 10)}
	agents := newFakeAgents("shop-a", "shop-b")
	addr, _, _ := runServer(t, &Config{LogBuffer: buf, RetentionDays: 30, Agents: agents})
	stream, err := dial(t, addr, withKey(testKey)).StreamLogs(context.Background())
	if err != nil {
		t.Fatal(err)
	}

	sequence := uint64(0)
	send := func(project string) *blazelogv1.StreamResponse {
		t.Helper()
		sequence++
		batch := &blazelogv1.LogBatch{Sequence: sequence, AgentId: "someone else", ProjectId: project, Entries: []*blazelogv1.LogEntry{{}}}
		if err := stream.Send(batch); err != nil {
			t.Fatal(err)
		}
		resp, err := stream.Recv()
		if err != nil {
			t.Fatal(err)
		}
		if resp.AckedSequence != sequence {
			t.Fatalf("answer to batch %d, want %d", resp.AckedSequence, sequence)
		}
		return resp
	}
	stored := func(project, want string) {
		t.Helper()
		go func() {
			batch := <-buf.added
			buf.added <- batch
			batch.result <- nil
		}()
		if resp := send(project); resp.Error != "" {
			t.Fatalf("project %q: %s", project, resp.Error)
		}
		if r := (<-buf.added).records[0]; r.ProjectID != want || r.AgentID != "agent-1" {
			t.Errorf("stored in project %q by agent %q, want %q by agent-1", r.ProjectID, r.AgentID, want)
		}
	}
	refused := func(project string) {
		t.Helper()
		if resp := send(project); resp.Error == "" || !resp.Retry {
			t.Errorf("project %q: answer %v, want an error with retry", project, resp)
		}
		if len(buf.added) != 0 {
			t.Fatalf("entries for project %q reached the log buffer", project)
		}
	}

	stored("shop-a", "shop-a")
	stored("shop-b", "shop-b")
	refused("shop-c")
	refused("") // two projects, so it has to say which

	agents.change(func() { agents.agents[testKey] = models.Agent{ID: "agent-1", ProjectIDs: []string{"shop-a"}} })
	refused("shop-b")
	stored("", "shop-a")

	agents.change(func() { agents.err = errors.New("database is locked") })
	refused("shop-a")
	agents.change(func() { agents.err = nil })
	stored("shop-a", "shop-a")

	agents.change(func() { agents.agents = nil })
	if err := stream.Send(&blazelogv1.LogBatch{Sequence: 99, ProjectId: "shop-a", Entries: []*blazelogv1.LogEntry{{}}}); err != nil {
		t.Fatal(err)
	}
	if _, err := stream.Recv(); status.Code(err) != codes.Unauthenticated {
		t.Errorf("batch of a removed agent: %v, want Unauthenticated", err)
	}
	if len(buf.added) != 0 {
		t.Error("entries of a removed agent reached the log buffer")
	}
}

func TestNew_NeedsAgentStore(t *testing.T) {
	if _, err := New(&Config{Agents: newFakeAgents("shop-a"), LogBuffer: storingBuffer{}}); err == nil {
		t.Error("New accepts a log buffer without a retention")
	}
	if _, err := New(&Config{}); err == nil {
		t.Error("a server without an agent store must not start")
	}
}

func TestKeyAndCertificate(t *testing.T) {
	dir := t.TempDir()
	if err := security.GenerateCA(dir, 1); err != nil {
		t.Fatal(err)
	}
	if err := security.GenerateServerCert(dir, "server", dir, 1, nil); err != nil {
		t.Fatal(err)
	}
	if err := security.GenerateAgentCert(dir, "agent", dir, 1); err != nil {
		t.Fatal(err)
	}
	file := func(name string) string { return filepath.Join(dir, name) }
	keyOnlyTLS := &agent.TLSConfig{CAFile: file("ca.crt")}
	both := &agent.TLSConfig{CAFile: file("ca.crt"), CertFile: file("agent.crt"), KeyFile: file("agent.key")}

	for name, tc := range map[string]struct {
		clientCA string
		tls      *agent.TLSConfig
		key      string
		ok       bool
	}{
		"key over TLS":             {"", keyOnlyTLS, testKey, true},
		"wrong key over TLS":       {"", keyOnlyTLS, "blza_other", false},
		"key and certificate":      {file("ca.crt"), both, testKey, true},
		"certificate, wrong key":   {file("ca.crt"), both, "blza_other", false},
		"key, certificate missing": {file("ca.crt"), keyOnlyTLS, testKey, false},
		"key without encryption":   {"", nil, testKey, false},
	} {
		t.Run(name, func(t *testing.T) {
			addr, _, _ := runServer(t, &Config{Agents: newFakeAgents("shop-a"),
				TLS: &TLSConfig{CertFile: file("server.crt"), KeyFile: file("server.key"), ClientCAFile: tc.clientCA}})
			client, err := agent.NewClient(addr, tc.tls, agent.Key{Value: tc.key})
			if err != nil {
				t.Fatal(err)
			}
			defer client.Close()
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if _, err := client.Register(ctx, &blazelogv1.AgentInfo{}); (err == nil) != tc.ok {
				t.Errorf("Register: %v, want success %v", err, tc.ok)
			}
		})
	}
}

func TestResolveProject_OnlyProjectIsTakenByItself(t *testing.T) {
	a := models.Agent{Name: "x"}
	if _, err := a.ResolveProject(""); err == nil {
		t.Error("an agent without a project must be refused")
	}
	a.ProjectIDs = []string{"one"}
	if p, err := a.ResolveProject(""); err != nil || p != "one" {
		t.Errorf("only project: %q, %v", p, err)
	}
}

func dial(t *testing.T, addr string, options ...grpc.DialOption) blazelogv1.LogServiceClient {
	t.Helper()
	conn, err := grpc.NewClient(addr, append(options, grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithDefaultCallOptions(grpc.WaitForReady(true)))...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	return blazelogv1.NewLogServiceClient(conn)
}
