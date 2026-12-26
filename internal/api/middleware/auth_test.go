package middleware

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/good-yellow-bee/blazelog/internal/api/auth"
	"github.com/good-yellow-bee/blazelog/internal/models"
	"github.com/good-yellow-bee/blazelog/internal/storage"
	"github.com/good-yellow-bee/blazelog/internal/web/session"
)

func TestJWTAuth_ValidToken(t *testing.T) {
	secret := []byte("test-secret-key-32-bytes-long!!")
	jwtService := auth.NewJWTService(secret, 15*time.Minute)

	user := &models.User{
		ID:       "user-123",
		Username: "testuser",
		Role:     models.RoleAdmin,
	}

	token, err := jwtService.GenerateToken(user)
	if err != nil {
		t.Fatalf("failed to generate token: %v", err)
	}

	// Create handler that checks context values
	var gotUserID, gotUsername string
	var gotRole models.Role
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotUserID = GetUserID(r.Context())
		gotUsername = GetUsername(r.Context())
		gotRole = GetRole(r.Context())
		w.WriteHeader(http.StatusOK)
	})

	// Wrap with middleware
	wrapped := JWTAuth(jwtService, nil)(handler)

	req := httptest.NewRequest("GET", "/test", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	rec := httptest.NewRecorder()

	wrapped.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Errorf("status = %d, want %d", rec.Code, http.StatusOK)
	}
	if gotUserID != user.ID {
		t.Errorf("UserID = %q, want %q", gotUserID, user.ID)
	}
	if gotUsername != user.Username {
		t.Errorf("Username = %q, want %q", gotUsername, user.Username)
	}
	if gotRole != user.Role {
		t.Errorf("Role = %q, want %q", gotRole, user.Role)
	}
}

func TestJWTAuth_MissingToken(t *testing.T) {
	secret := []byte("test-secret-key-32-bytes-long!!")
	jwtService := auth.NewJWTService(secret, 15*time.Minute)

	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("handler should not be called")
	})

	wrapped := JWTAuth(jwtService, nil)(handler)

	req := httptest.NewRequest("GET", "/test", nil)
	rec := httptest.NewRecorder()

	wrapped.ServeHTTP(rec, req)

	if rec.Code != http.StatusUnauthorized {
		t.Errorf("status = %d, want %d", rec.Code, http.StatusUnauthorized)
	}
}

func TestJWTAuth_InvalidToken(t *testing.T) {
	secret := []byte("test-secret-key-32-bytes-long!!")
	jwtService := auth.NewJWTService(secret, 15*time.Minute)

	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("handler should not be called")
	})

	wrapped := JWTAuth(jwtService, nil)(handler)

	tests := []struct {
		name   string
		header string
	}{
		{"invalid format", "NotBearer token"},
		{"invalid token", "Bearer invalid-token"},
		{"empty bearer", "Bearer "},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest("GET", "/test", nil)
			req.Header.Set("Authorization", tc.header)
			rec := httptest.NewRecorder()

			wrapped.ServeHTTP(rec, req)

			if rec.Code != http.StatusUnauthorized {
				t.Errorf("status = %d, want %d", rec.Code, http.StatusUnauthorized)
			}
		})
	}
}

func TestJWTAuth_ExpiredToken(t *testing.T) {
	secret := []byte("test-secret-key-32-bytes-long!!")
	jwtService := auth.NewJWTService(secret, 1*time.Millisecond)

	user := &models.User{
		ID:       "user-123",
		Username: "testuser",
		Role:     models.RoleViewer,
	}

	token, err := jwtService.GenerateToken(user)
	if err != nil {
		t.Fatalf("failed to generate token: %v", err)
	}

	time.Sleep(10 * time.Millisecond)

	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("handler should not be called")
	})

	wrapped := JWTAuth(jwtService, nil)(handler)

	req := httptest.NewRequest("GET", "/test", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	rec := httptest.NewRecorder()

	wrapped.ServeHTTP(rec, req)

	if rec.Code != http.StatusUnauthorized {
		t.Errorf("status = %d, want %d", rec.Code, http.StatusUnauthorized)
	}
}

func TestContextHelpers_Empty(t *testing.T) {
	req := httptest.NewRequest("GET", "/test", nil)
	ctx := req.Context()

	if got := GetUserID(ctx); got != "" {
		t.Errorf("GetUserID() = %q, want empty", got)
	}
	if got := GetUsername(ctx); got != "" {
		t.Errorf("GetUsername() = %q, want empty", got)
	}
	if got := GetRole(ctx); got != "" {
		t.Errorf("GetRole() = %q, want empty", got)
	}
	if got := GetClaims(ctx); got != nil {
		t.Errorf("GetClaims() = %v, want nil", got)
	}
}

type mockAuthUserRepo struct {
	users map[string]*models.User
	err   error
}

func (m *mockAuthUserRepo) Create(ctx context.Context, user *models.User) error { return nil }
func (m *mockAuthUserRepo) GetByID(ctx context.Context, id string) (*models.User, error) {
	if m.err != nil {
		return nil, m.err
	}
	return m.users[id], nil
}
func (m *mockAuthUserRepo) GetByUsername(ctx context.Context, username string) (*models.User, error) {
	return nil, nil
}
func (m *mockAuthUserRepo) GetByEmail(ctx context.Context, email string) (*models.User, error) {
	return nil, nil
}
func (m *mockAuthUserRepo) Update(ctx context.Context, user *models.User) (*models.User, error) {
	return user, nil
}
func (m *mockAuthUserRepo) ReplacePassword(context.Context, string, string, int, bool) (bool, error) {
	return true, nil
}
func (m *mockAuthUserRepo) UpdatePassword(ctx context.Context, id, hash string) error { return nil }
func (m *mockAuthUserRepo) Delete(ctx context.Context, id string) error               { return nil }
func (m *mockAuthUserRepo) List(ctx context.Context) ([]*models.User, error)          { return nil, nil }
func (m *mockAuthUserRepo) Count(ctx context.Context) (int64, error)                  { return 0, nil }

type mockAuthStorage struct {
	users *mockAuthUserRepo
}

func (m *mockAuthStorage) Open() error                                  { return nil }
func (m *mockAuthStorage) Close() error                                 { return nil }
func (m *mockAuthStorage) Migrate() error                               { return nil }
func (m *mockAuthStorage) EnsureAdminUser() error                       { return nil }
func (m *mockAuthStorage) Users() storage.UserRepository                { return m.users }
func (m *mockAuthStorage) Projects() storage.ProjectRepository          { return nil }
func (m *mockAuthStorage) Alerts() storage.AlertRepository              { return nil }
func (m *mockAuthStorage) Connections() storage.ConnectionRepository    { return nil }
func (m *mockAuthStorage) Tokens() storage.TokenRepository              { return nil }
func (m *mockAuthStorage) AlertHistory() storage.AlertHistoryRepository { return nil }
func (m *mockAuthStorage) Agents() storage.AgentRepository              { return nil }

func TestJWTOrSessionAuth_AccountLookup(t *testing.T) {
	secret := []byte("test-secret-key-32-bytes-long!!")
	jwtService := auth.NewJWTService(secret, 15*time.Minute)
	sessions := session.NewStore(time.Hour)
	t.Cleanup(func() { sessions.Close() })

	user := &models.User{ID: "u-1", Username: "alice", Role: models.RoleAdmin}
	tok, err := jwtService.GenerateToken(user)
	if err != nil {
		t.Fatalf("generate token: %v", err)
	}
	sess, err := sessions.Create(user.ID, user.Username, string(user.Role))
	if err != nil {
		t.Fatalf("create session: %v", err)
	}

	okHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Role", string(GetRole(r.Context())))
		w.WriteHeader(http.StatusOK)
	})

	t.Run("JWT storage error returns 500 without falling back to session", func(t *testing.T) {
		store := &mockAuthStorage{users: &mockAuthUserRepo{err: errors.New("db down")}}
		wrapped := JWTOrSessionAuth(jwtService, sessions, store)(okHandler)
		req := httptest.NewRequestWithContext(context.Background(), "GET", "/api/v1/logs", nil)
		req.Header.Set("Authorization", "Bearer "+tok)
		req.AddCookie(&http.Cookie{Name: "session_id", Value: sess.ID})
		rec := httptest.NewRecorder()
		wrapped.ServeHTTP(rec, req)
		if rec.Code != http.StatusInternalServerError {
			t.Errorf("status = %d, want 500", rec.Code)
		}
	})

	t.Run("JWT deleted user returns 401 without falling back to session", func(t *testing.T) {
		store := &mockAuthStorage{users: &mockAuthUserRepo{users: map[string]*models.User{}}}
		wrapped := JWTOrSessionAuth(jwtService, sessions, store)(okHandler)
		req := httptest.NewRequestWithContext(context.Background(), "GET", "/api/v1/logs", nil)
		req.Header.Set("Authorization", "Bearer "+tok)
		req.AddCookie(&http.Cookie{Name: "session_id", Value: sess.ID})
		rec := httptest.NewRecorder()
		wrapped.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Errorf("status = %d, want 401", rec.Code)
		}
	})

	t.Run("JWT demoted user uses current role", func(t *testing.T) {
		store := &mockAuthStorage{users: &mockAuthUserRepo{users: map[string]*models.User{
			"u-1": {ID: "u-1", Username: "alice", Role: models.RoleViewer},
		}}}
		wrapped := JWTOrSessionAuth(jwtService, sessions, store)(okHandler)
		req := httptest.NewRequestWithContext(context.Background(), "GET", "/api/v1/logs", nil)
		req.Header.Set("Authorization", "Bearer "+tok)
		rec := httptest.NewRecorder()
		wrapped.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200", rec.Code)
		}
		if got := rec.Header().Get("X-Role"); got != string(models.RoleViewer) {
			t.Errorf("X-Role = %q, want viewer", got)
		}
	})

	t.Run("Session storage error returns 500", func(t *testing.T) {
		store := &mockAuthStorage{users: &mockAuthUserRepo{err: errors.New("db down")}}
		wrapped := JWTOrSessionAuth(jwtService, sessions, store)(okHandler)
		req := httptest.NewRequestWithContext(context.Background(), "GET", "/api/v1/logs", nil)
		req.AddCookie(&http.Cookie{Name: "session_id", Value: sess.ID})
		rec := httptest.NewRecorder()
		wrapped.ServeHTTP(rec, req)
		if rec.Code != http.StatusInternalServerError {
			t.Errorf("status = %d, want 500", rec.Code)
		}
	})

	t.Run("Session role mismatch deletes session and returns 401", func(t *testing.T) {
		store := &mockAuthStorage{users: &mockAuthUserRepo{users: map[string]*models.User{
			"u-1": {ID: "u-1", Username: "alice", Role: models.RoleViewer},
		}}}
		wrapped := JWTOrSessionAuth(jwtService, sessions, store)(okHandler)
		req := httptest.NewRequestWithContext(context.Background(), "GET", "/api/v1/logs", nil)
		req.AddCookie(&http.Cookie{Name: "session_id", Value: sess.ID})
		rec := httptest.NewRecorder()
		wrapped.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Errorf("status = %d, want 401", rec.Code)
		}
		if _, ok := sessions.Get(sess.ID); ok {
			t.Error("expected mismatched session to be deleted")
		}
	})
}
