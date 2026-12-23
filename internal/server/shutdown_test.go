package server

import (
	"context"
	"net"
	"testing"
	"time"

	blazelogv1 "github.com/good-yellow-bee/blazelog/internal/proto/blazelog/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
)

// startServer runs a server on a free port and returns a connected client,
// the function that asks it to stop and the channel Run's result arrives on.
func startServer(t *testing.T, buf LogBuffer) (blazelogv1.LogServiceClient, context.CancelFunc, <-chan error) {
	t.Helper()
	var lc net.ListenConfig
	lis, err := lc.Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := lis.Addr().String()
	lis.Close()

	srv, err := New(&Config{GRPCAddress: addr, LogBuffer: buf})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	done := make(chan error, 1)
	go func() { done <- srv.Run(ctx) }()

	conn, err := grpc.NewClient(addr, grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithDefaultCallOptions(grpc.WaitForReady(true)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	return blazelogv1.NewLogServiceClient(conn), cancel, done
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
