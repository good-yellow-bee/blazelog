package web

import (
	"bytes"
	"context"
	"log"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/bcrypt"

	"github.com/good-yellow-bee/blazelog/internal/models"
	"github.com/good-yellow-bee/blazelog/internal/storage"
	"github.com/good-yellow-bee/blazelog/internal/web/session"
)

const loginPassword = "Right-Password-42"

type loginServer struct {
	server   *Server
	sessions *session.Store
}

func newLoginServer(t *testing.T, secure bool, threshold int, duration time.Duration) loginServer {
	t.Helper()
	store := storage.NewSQLiteStorage(filepath.Join(t.TempDir(), "login.db"), []byte("master-key-32-bytes-long-test!!!"), []byte("database-key-32-bytes-long-test!"))
	if err := store.Open(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	if err := store.Migrate(); err != nil {
		t.Fatal(err)
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(loginPassword), bcrypt.MinCost)
	if err != nil {
		t.Fatal(err)
	}
	user := models.NewUser("alice", "alice@example.com", models.RoleAdmin)
	user.ID = "user-1"
	user.PasswordHash = string(hash)
	if err := store.Users().Create(context.Background(), user); err != nil {
		t.Fatal(err)
	}
	sessions := session.NewStore(time.Hour)
	t.Cleanup(sessions.Close)
	return loginServer{
		server:   NewServerWithSessions(store, nil, "csrf-secret-32-bytes-long-test!!", nil, sessions, secure, threshold, duration, 0),
		sessions: sessions,
	}
}

// login calls the handler directly, past the CSRF check.
func (s loginServer) login(username, password string) *httptest.ResponseRecorder {
	form := url.Values{"username": {username}, "password": {password}}
	req := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/login", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	s.server.Handler().HandleLogin(rec, req)
	return rec
}

func TestLoginLockout(t *testing.T) {
	for _, tc := range []struct {
		name      string
		threshold int
		want      int // failed logins before the account is locked
	}{
		{"default", 0, 5},
		{"configured", 2, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newLoginServer(t, false, tc.threshold, 0)
			for i := range tc.want {
				if rec := s.login("alice", "wrong"); rec.Code != http.StatusUnauthorized {
					t.Fatalf("failed login %d: status %d, want 401", i+1, rec.Code)
				}
			}
			if rec := s.login("alice", loginPassword); rec.Code != http.StatusTooManyRequests {
				t.Errorf("after %d failures: status %d, want 429", tc.want, rec.Code)
			}
		})
	}
}

func TestLoginLockoutDuration(t *testing.T) {
	s := newLoginServer(t, false, 1, 500*time.Millisecond)
	s.login("alice", "wrong")
	if rec := s.login("alice", loginPassword); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("right after the failure: status %d, want 429", rec.Code)
	}
	time.Sleep(time.Second)
	if rec := s.login("alice", loginPassword); rec.Code != http.StatusFound {
		t.Errorf("after the configured duration: status %d, want 302", rec.Code)
	}
}

func TestLoginIsLogged(t *testing.T) {
	s := newLoginServer(t, false, 2, 0)
	var out bytes.Buffer
	log.SetOutput(&out)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })

	for _, step := range []struct{ username, password, want string }{
		{"nobody", "Secret-Value-1", `web login failed: user "nobody" not found`},
		{"alice", "Secret-Value-2", `web login failed: invalid password for user "alice"`},
		{"alice", loginPassword, `web login success: user "alice"`},
		{"bob", "Secret-Value-3", `web login failed: user "bob" not found`},
		{"bob", "Secret-Value-4", `web login failed: user "bob" not found`},
		{"bob", "Secret-Value-5", `web login blocked: account "bob" is locked`},
		{"a\nb", "Secret-Value-6", `user "a\nb" not found`},
	} {
		out.Reset()
		s.login(step.username, step.password)
		if !strings.Contains(out.String(), step.want) {
			t.Errorf("log of %q = %q, want %q", step.username, out.String(), step.want)
		}
		if strings.Contains(out.String(), step.password) {
			t.Errorf("log of %q has the password: %q", step.username, out.String())
		}
	}
}

func TestLoginCookieSecure(t *testing.T) {
	for _, secure := range []bool{false, true} {
		rec := newLoginServer(t, secure, 0, 0).login("alice", loginPassword)
		cookies := rec.Result().Cookies()
		if len(cookies) != 1 || cookies[0].Name != "session_id" {
			t.Fatalf("cookies = %v, want the session cookie", cookies)
		}
		if cookies[0].Secure != secure {
			t.Errorf("use_secure_cookies %v: session cookie Secure = %v", secure, cookies[0].Secure)
		}
	}
}

func TestPasswordChangeEndsWebSession(t *testing.T) {
	s := newLoginServer(t, false, 0, 0)
	cookie := s.login("alice", loginPassword).Result().Cookies()[0]
	get := func() string {
		req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/", nil)
		req.AddCookie(cookie)
		rec := httptest.NewRecorder()
		s.server.Routes().ServeHTTP(rec, req)
		return rec.Header().Get("Location")
	}
	if loc := get(); loc != "/dashboard" {
		t.Fatalf("with a session: redirect to %q, want /dashboard", loc)
	}
	// What "blazelog user passwd" does in the database.
	if err := s.server.storage.Users().UpdatePassword(context.Background(), "user-1", "new-hash"); err != nil {
		t.Fatal(err)
	}
	if loc := get(); loc != "/login" {
		t.Errorf("after a password change: redirect to %q, want /login", loc)
	}
}

func TestLoginStorageErrorDoesNotLock(t *testing.T) {
	s := newLoginServer(t, false, 1, 0)
	s.server.storage.Close()
	for range 2 {
		if rec := s.login("alice", loginPassword); rec.Code != http.StatusInternalServerError {
			t.Fatalf("status %d, want 500", rec.Code)
		}
	}
}

func TestLoginSuccessClearsFailures(t *testing.T) {
	s := newLoginServer(t, false, 2, 0)
	s.login("alice", "wrong")
	s.login("alice", loginPassword)
	s.login("alice", "wrong")
	if rec := s.login("alice", loginPassword); rec.Code != http.StatusFound {
		t.Errorf("status %d, want 302", rec.Code)
	}
}
