package api

import (
	"context"
	"html"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"

	"github.com/good-yellow-bee/blazelog/internal/storage"
)

func TestLockoutConfigReachesWebLogin(t *testing.T) {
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
		LockoutThreshold: 1,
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

	login := func() int {
		form := url.Values{"username": {"alice"}, "password": {"wrong"}, "csrf_token": {html.UnescapeString(token)}}
		req := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/login", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		for _, c := range page.Result().Cookies() {
			req.AddCookie(c)
		}
		rec := httptest.NewRecorder()
		srv.server.Handler.ServeHTTP(rec, req)
		return rec.Code
	}
	if first, second := login(), login(); first != http.StatusUnauthorized || second != http.StatusTooManyRequests {
		t.Errorf("status %d then %d, want 401 then 429", first, second)
	}
}
