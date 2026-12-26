package api

import (
	"bufio"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/good-yellow-bee/blazelog/internal/models"
	"github.com/good-yellow-bee/blazelog/internal/storage"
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
	f.logStore.repo.records = nil // the fake would send them again on every poll
	admin, err := f.store.Users().GetByUsername(context.Background(), "root-admin")
	if err != nil {
		t.Fatal(err)
	}
	sess, err := f.srv.Sessions().Create(admin.ID, "root-admin", "admin")
	if err != nil {
		t.Fatal(err)
	}

	addr, stop, ran := runServer(t, f.srv)

	streams := openStreams(t, addr, f.adminTok, sess.ID) //nolint:bodyclose // closed in openStreams

	// An ordinary request still being sent when the stop arrives.
	conn, err := dial(t, addr)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	body := `{"username":"root-admin","password":"ValidPassword123!"}`
	head := "POST /api/v1/auth/login HTTP/1.1\r\nHost: x\r\nContent-Type: application/json\r\nContent-Length: " + strconv.Itoa(len(body)) + "\r\n\r\n"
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
	wantNoEvent(t, streams)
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
	case <-time.After(3 * time.Second):
		t.Fatal("server still running 3 s after the stop")
	}
}

// downAtStop fails every query and answers a ping only when the stream ends.
type downAtStop struct {
	*inMemoryLogStorage
	pinging chan struct{}
}

func (s downAtStop) Ping(ctx context.Context) error {
	s.pinging <- struct{}{}
	<-ctx.Done()
	return ctx.Err()
}

func (s downAtStop) Logs() storage.LogRepository { return failingQueries{s.inMemoryLogStorage.Logs()} }

type failingQueries struct{ storage.LogRepository }

func (failingQueries) Query(context.Context, *storage.LogFilter) (*storage.LogQueryResult, error) {
	return nil, errors.New("connection reset")
}

func TestStopDuringAStoragePingSendsNoEvent(t *testing.T) {
	f := newRevocationFixture(t)
	admin, err := f.store.Users().GetByUsername(context.Background(), "root-admin")
	if err != nil {
		t.Fatal(err)
	}
	logStore := downAtStop{f.logStore, make(chan struct{}, 2)}
	srv, err := New(f.srv.config, f.store, logStore)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(srv.Sessions().Close)
	sess, err := srv.Sessions().Create(admin.ID, "root-admin", "admin")
	if err != nil {
		t.Fatal(err)
	}
	addr, stop, ran := runServer(t, srv)

	streams := openStreams(t, addr, f.adminTok, sess.ID) //nolint:bodyclose // closed in openStreams
	<-logStore.pinging
	<-logStore.pinging

	stop()
	if err := <-ran; err != nil {
		t.Errorf("Run: %v", err)
	}
	wantNoEvent(t, streams)
}

// stuckLookups holds every user lookup made after it is armed until the request ends.
type stuckLookups struct {
	storage.Storage
	armed   *atomic.Bool
	looking chan struct{}
}

func (s stuckLookups) Users() storage.UserRepository {
	return stuckUsers{s.Storage.Users(), s}
}

type stuckUsers struct {
	storage.UserRepository
	s stuckLookups
}

func (u stuckUsers) GetByID(ctx context.Context, id string) (*models.User, error) {
	if !u.s.armed.Load() {
		return u.UserRepository.GetByID(ctx, id)
	}
	u.s.looking <- struct{}{}
	<-ctx.Done()
	return nil, ctx.Err()
}

func TestStopDuringAUserLookupSendsNoEvent(t *testing.T) {
	f := newRevocationFixture(t)
	f.logStore.repo.records = nil
	admin, err := f.store.Users().GetByUsername(context.Background(), "root-admin")
	if err != nil {
		t.Fatal(err)
	}
	store := stuckLookups{f.store, &atomic.Bool{}, make(chan struct{}, 2)}
	srv, err := New(f.srv.config, store, f.logStore)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(srv.Sessions().Close)
	sess, err := srv.Sessions().Create(admin.ID, "root-admin", "admin")
	if err != nil {
		t.Fatal(err)
	}
	addr, stop, ran := runServer(t, srv)
	streams := openStreams(t, addr, f.adminTok, sess.ID) //nolint:bodyclose // closed in openStreams

	store.armed.Store(true)
	<-store.looking
	<-store.looking
	stop()
	if err := <-ran; err != nil {
		t.Errorf("Run: %v", err)
	}
	wantNoEvent(t, streams)
}

// openStreams opens the API's and the web UI's live log stream.
func openStreams(t *testing.T, addr, token, sessionID string) []*http.Response {
	t.Helper()
	var streams []*http.Response
	for _, path := range []string{"/api/v1/logs/stream", "/logs/stream"} {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://"+addr+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		if path == "/logs/stream" {
			req.AddCookie(&http.Cookie{Name: "session_id", Value: sessionID})
		} else {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { resp.Body.Close() })
		if got := resp.Header.Get("Content-Type"); got != "text/event-stream" {
			t.Fatalf("%s: status %d, content type %q", path, resp.StatusCode, got)
		}
		streams = append(streams, resp) //nolint:bodyclose // closed by the cleanup above
	}
	return streams
}

func wantNoEvent(t *testing.T, streams []*http.Response) {
	t.Helper()
	for _, s := range streams {
		rest, err := io.ReadAll(s.Body)
		if err != nil || len(rest) != 0 {
			t.Errorf("%s: stream ended with %q, %v; want a clean end and no event", s.Request.URL.Path, rest, err)
		}
	}
}

type deadlineRecorder struct {
	*httptest.ResponseRecorder
	deadline time.Time
}

func (r *deadlineRecorder) SetWriteDeadline(d time.Time) error { r.deadline = d; return nil }
func TestStreamWriteDeadline(t *testing.T) {
	for _, stop := range []bool{false, true} {
		ctx, cancel := context.WithCancel(t.Context())
		s := &Server{stopping: ctx}
		rec := &deadlineRecorder{ResponseRecorder: httptest.NewRecorder()}
		s.endAtStop(time.Minute)(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
			if time.Until(rec.deadline) < time.Minute || time.Until(rec.deadline) > time.Minute+10*time.Second {
				t.Errorf("deadline %v", rec.deadline)
			}
			if stop {
				cancel()
				<-r.Context().Done()
			}
		})).ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), "GET", "/", nil))
		cancel()
		if stop && (rec.deadline.IsZero() || time.Until(rec.deadline) > time.Second) || !stop && !rec.deadline.IsZero() {
			t.Errorf("stop %t, deadline %v", stop, rec.deadline)
		}
	}
}
