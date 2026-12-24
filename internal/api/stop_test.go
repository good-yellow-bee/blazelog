package api

import (
	"bufio"
	"context"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/good-yellow-bee/blazelog/internal/web/session"
)

// runServer runs srv on a free port; stop is what SIGTERM does to it.
func runServer(t *testing.T, srv *Server) (addr string, stop context.CancelFunc, ran chan error) {
	t.Helper()
	l, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr = l.Addr().String()
	l.Close()
	srv.server.Addr = addr
	// Run closes the store and the fixture closes its own again; the routes keep the first one.
	routes := srv.sessions
	t.Cleanup(func() { srv.sessions = routes })
	srv.sessions = session.NewStore(time.Hour)

	ctx, stop := context.WithCancel(context.Background())
	t.Cleanup(stop)
	ran = make(chan error, 1)
	go func() { ran <- srv.Run(ctx) }()
	for i := 0; ; i++ {
		conn, err := dial(t, addr)
		if err == nil {
			conn.Close()
			break
		}
		if i == 100 {
			t.Fatal(err)
		}
		time.Sleep(20 * time.Millisecond)
	}

	return addr, stop, ran
}

func dial(t *testing.T, addr string) (net.Conn, error) {
	return (&net.Dialer{}).DialContext(t.Context(), "tcp", addr)
}

func TestStopEndsOpenLogStreams(t *testing.T) {
	f := newRevocationFixture(t)
	admin, err := f.store.Users().GetByUsername(context.Background(), "root-admin")
	if err != nil {
		t.Fatal(err)
	}
	session, err := f.srv.Sessions().Create(admin.ID, "root-admin", "admin")
	if err != nil {
		t.Fatal(err)
	}

	addr, stop, ran := runServer(t, f.srv)

	var streams []*http.Response
	for _, path := range []string{"/api/v1/logs/stream", "/logs/stream"} {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://"+addr+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		if path == "/logs/stream" {
			req.AddCookie(&http.Cookie{Name: "session_id", Value: session.ID})
		} else {
			req.Header.Set("Authorization", "Bearer "+f.adminTok)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		if got := resp.Header.Get("Content-Type"); got != "text/event-stream" {
			t.Fatalf("%s: status %d, content type %q", path, resp.StatusCode, got)
		}
		streams = append(streams, resp) //nolint:bodyclose // closed by the defer above
	}

	// An ordinary request still being sent when the stop arrives.
	conn, err := dial(t, addr)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	body := `{"username":"root-admin","password":"ValidPassword123!"}`
	head := "POST /api/v1/auth/login HTTP/1.1\r\nHost: x\r\nContent-Type: application/json\r\nContent-Length: 56\r\n\r\n"
	if _, err := io.WriteString(conn, head+body[:10]); err != nil {
		t.Fatal(err)
	}
	time.Sleep(200 * time.Millisecond)

	start := time.Now()
	stop()
	time.Sleep(200 * time.Millisecond)
	if _, err := io.WriteString(conn, body[10:]); err != nil {
		t.Fatal(err)
	}
	resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		t.Fatalf("ordinary request under way: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Errorf("ordinary request under way: status %d", resp.StatusCode)
	}

	select {
	case err := <-ran:
		if err != nil {
			t.Errorf("Run: %v", err)
		}
	case <-time.After(2*time.Second - time.Since(start)):
		t.Fatal("server still running 2 s after the stop")
	}
	for _, s := range streams {
		rest, err := io.ReadAll(s.Body)
		if err != nil || len(rest) != 0 {
			t.Errorf("%s: stream ended with %q, %v; want a clean end and no event", s.Request.URL.Path, rest, err)
		}
	}
}

func TestStopIsNotHeldByAStreamClientThatDoesNotRead(t *testing.T) {
	f := newRevocationFixture(t)
	// More than the connection's buffers take.
	f.logStore.repo.records[0].Message = strings.Repeat("x", 32<<20)
	addr, stop, ran := runServer(t, f.srv)

	conn, err := dial(t, addr)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err := io.WriteString(conn, "GET /api/v1/logs/stream HTTP/1.1\r\nHost: x\r\nAuthorization: Bearer "+f.adminTok+"\r\n\r\n"); err != nil {
		t.Fatal(err)
	}
	time.Sleep(3 * time.Second) // the first poll has filled the buffers

	stop()
	select {
	case err := <-ran:
		if err != nil {
			t.Errorf("Run: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("server still running 2 s after the stop")
	}
}
