package server

import (
	"context"
	"net"
	"testing"
	"time"

	blazelogv1 "github.com/good-yellow-bee/blazelog/internal/proto/blazelog/v1"
)

// startServer runs a server on a free port and returns a connected client,
// the function that asks it to stop and the channel Run's result arrives on.
func startServer(t *testing.T, buf LogBuffer) (blazelogv1.LogServiceClient, context.CancelFunc, <-chan error) {
	t.Helper()
	addr, cancel, done := runServer(t, &Config{LogBuffer: buf, RetentionDays: 30, Agents: newFakeAgents("shop-a")})
	return dial(t, addr, withKey(testKey)), cancel, done
}

// runServer runs a server on a free port and returns its address.
func runServer(t *testing.T, cfg *Config) (string, context.CancelFunc, <-chan error) {
	t.Helper()
	var lc net.ListenConfig
	lis, err := lc.Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := lis.Addr().String()
	lis.Close()

	cfg.GRPCAddress = addr
	srv, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	done := make(chan error, 1)
	go func() { done <- srv.Run(ctx) }()
	waitListening(t, addr, done)

	return addr, cancel, done
}

// waitListening returns once the server takes connections.
func waitListening(t testing.TB, addr string, done <-chan error) {
	t.Helper()
	var d net.Dialer
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for {
		conn, err := d.DialContext(ctx, "tcp", addr)
		if err == nil {
			conn.Close()
			return
		}
		select {
		case runErr := <-done:
			t.Fatalf("the server stopped before it listened: %v", runErr)
		case <-ctx.Done():
			t.Fatalf("the server does not listen: %v", err)
		case <-time.After(5 * time.Millisecond):
		}
	}
}

func TestRun_StopsWithAgentStreamOpen(t *testing.T) {
	client, stop, done := startServer(t, nil)

	stream, err := client.StreamLogs(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if err := stream.Send(&blazelogv1.LogBatch{Sequence: 1}); err != nil {
		t.Fatal(err)
	}
	if _, err := stream.Recv(); err != nil {
		t.Fatal(err)
	}

	stop()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
	case <-time.After(shutdownTimeout - time.Second):
		t.Fatal("Run did not return while an agent stream was open")
	}
	if _, err := stream.Recv(); err == nil {
		t.Fatal("stream still open after Run returned")
	}
}
