package api

import (
	"context"
	"html"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"

	"github.com/good-yellow-bee/blazelog/internal/api/auth"
	"github.com/good-yellow-bee/blazelog/internal/storage"
)

// webLoginForm builds a server with the web UI and returns a function that posts its login form.
func webLoginForm(t *testing.T, lockoutThreshold int) (srv *Server, login func(username, extra string) int) {
	t.Helper()
	store := storage.NewSQLiteStorage(filepath.Join(t.TempDir(), "api.db"), nil, []byte("database-key-32-bytes-long-test!"))
	if err := store.Open(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	if err := store.Migrate(); err != nil {
		t.Fatal(err)
	}
	srv, err := New(&Config{
		JWTSecret:        []byte("jwt-secret"),
		CSRFSecret:       "csrf-secret-32-bytes-long-test!!",
		WebUIEnabled:     true,
		LockoutThreshold: lockoutThreshold,
	}, store, nil)
	if err != nil {
		t.Fatal(err)
	}

	// A form needs the token and cookie of the login page.
	page := httptest.NewRecorder()
	srv.server.Handler.ServeHTTP(page, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/login", nil))
	_, rest, found := strings.Cut(page.Body.String(), `name="csrf_token" value="`)
	if !found {
		t.Fatalf("no token on the login page: %d", page.Code)
	}
	token, _, _ := strings.Cut(rest, `"`)

	return srv, func(username, extra string) int {
		form := url.Values{"username": {username}, "password": {"wrong"}, "extra": {extra}, "csrf_token": {html.UnescapeString(token)}}
		req := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/login", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		for _, c := range page.Result().Cookies() {
			req.AddCookie(c)
		}
		rec := httptest.NewRecorder()
		srv.server.Handler.ServeHTTP(rec, req)
		return rec.Code
	}
}

func TestLockoutConfigReachesWebLogin(t *testing.T) {
	_, login := webLoginForm(t, 1)
	if first, second := login("alice", ""), login("alice", ""); first != http.StatusUnauthorized || second != http.StatusTooManyRequests {
		t.Errorf("status %d then %d, want 401 then 429", first, second)
	}
}

func TestLoginBodyIsLimited(t *testing.T) {
	srv, login := webLoginForm(t, 5)
	huge := strings.Repeat("a", 1<<20)
	if status := login("alice", huge); status != http.StatusForbidden {
		t.Errorf("web login with a 1 MB form: status %d, want 403", status)
	}
	req := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/api/v1/auth/login",
		strings.NewReader(`{"username":"`+huge+`","password":"wrong"}`))
	rec := httptest.NewRecorder()
	srv.server.Handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("API login with a 1 MB body: status %d, want 400", rec.Code)
	}
	req = httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/api/v1/auth/refresh",
		strings.NewReader(`{"refresh_token":"`+huge+`"}`))
	rec = httptest.NewRecorder()
	srv.server.Handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("API refresh with a 1 MB body: status %d, want 400", rec.Code)
	}
}

type countingReader struct{ read int }

func (c *countingReader) Read(p []byte) (int, error) {
	if c.read >= 1<<20 {
		return 0, io.EOF
	}
	for i := range p {
		p[i] = 'a'
	}
	c.read += len(p)
	return len(p), nil
}

func TestWebFormsAreLimitedBeforeTheyAreRead(t *testing.T) {
	srv, _ := webLoginForm(t, 5)
	for _, path := range []string{"/logout", "/nothing"} {
		body := &countingReader{}
		req := httptest.NewRequestWithContext(context.Background(), http.MethodPost, path, body)
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		srv.server.Handler.ServeHTTP(httptest.NewRecorder(), req)
		if body.read > 2*auth.MaxLoginBody {
			t.Errorf("POST %s: %d bytes of the body were read", path, body.read)
		}
	}
}
