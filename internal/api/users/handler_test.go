package users

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"golang.org/x/crypto/bcrypt"

	"github.com/good-yellow-bee/blazelog/internal/api/middleware"
	"github.com/good-yellow-bee/blazelog/internal/models"
	"github.com/good-yellow-bee/blazelog/internal/storage"
	"github.com/good-yellow-bee/blazelog/internal/web/session"
)

type usersTestEnv struct {
	handler  *Handler
	store    storage.Storage
	sessions *session.Store
	router   *chi.Mux
	cleanup  func()
}

func newUsersTestEnv(t *testing.T) *usersTestEnv {
	t.Helper()

	dbPath := filepath.Join(t.TempDir(), "blazelog-users-test.db")

	store := storage.NewSQLiteStorage(
		dbPath,
		[]byte("test-master-key-32-bytes-long!!"),
		[]byte("test-db-key-32-bytes-long!!!!!"),
	)
	if err := store.Open(); err != nil {
		t.Fatalf("open storage: %v", err)
	}
	t.Cleanup(func() { store.Close() })
	if err := store.Migrate(); err != nil {
		t.Fatalf("migrate storage: %v", err)
	}

	sessStore := session.NewStore(time.Hour)
	t.Cleanup(func() { sessStore.Close() })
	h := NewHandler(store, sessStore)

	r := chi.NewRouter()
	r.Get("/users", h.List)
	r.Post("/users", h.Create)
	r.Get("/users/me", h.GetCurrentUser)
	r.Put("/users/me/password", h.ChangePassword)
	r.Get("/users/{id}", h.GetByID)
	r.Put("/users/{id}", h.Update)
	r.Delete("/users/{id}", h.Delete)
	r.Put("/users/{id}/password", h.ResetPassword)

	return &usersTestEnv{
		handler:  h,
		store:    store,
		sessions: sessStore,
		router:   r,
		cleanup:  func() {},
	}
}

func (e *usersTestEnv) seedUser(t *testing.T, id, username, email, password string, role models.Role) *models.User {
	t.Helper()
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.MinCost)
	if err != nil {
		t.Fatalf("hash password: %v", err)
	}
	now := time.Now().UTC()
	u := &models.User{
		ID:           id,
		Username:     username,
		Email:        email,
		PasswordHash: string(hash),
		Role:         role,
		CreatedAt:    now,
		UpdatedAt:    now,
	}
	if err := e.store.Users().Create(context.Background(), u); err != nil {
		t.Fatalf("seed user %s: %v", username, err)
	}
	return u
}

func (e *usersTestEnv) do(method, path, callerID, callerUsername string, callerRole models.Role, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequestWithContext(context.Background(), method, path, bytes.NewBufferString(body))
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	ctx := middleware.WithUserContext(req.Context(), callerID, callerUsername, callerRole)
	req = req.WithContext(ctx)
	rec := httptest.NewRecorder()
	e.router.ServeHTTP(rec, req)
	return rec
}

func TestUsers_ListAndGet(t *testing.T) {
	env := newUsersTestEnv(t)
	defer env.cleanup()

	admin := env.seedUser(t, "u-admin", "admin", "admin@test.com", "ValidPassword123!", models.RoleAdmin)
	viewer := env.seedUser(t, "u-viewer", "viewer", "viewer@test.com", "ValidPassword123!", models.RoleViewer)

	// List
	rec := env.do(http.MethodGet, "/users", admin.ID, admin.Username, admin.Role, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("list status = %d, want 200; body: %s", rec.Code, rec.Body.String())
	}
	var listResp struct {
		Data []*UserResponse `json:"data"`
	}
	if err := json.NewDecoder(rec.Body).Decode(&listResp); err != nil {
		t.Fatalf("decode list: %v", err)
	}
	if len(listResp.Data) != 2 {
		t.Errorf("list len = %d, want 2", len(listResp.Data))
	}

	// GetByID found
	rec = env.do(http.MethodGet, "/users/"+viewer.ID, admin.ID, admin.Username, admin.Role, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("get by id status = %d, want 200", rec.Code)
	}

	// GetByID not found
	rec = env.do(http.MethodGet, "/users/nonexistent", admin.ID, admin.Username, admin.Role, "")
	if rec.Code != http.StatusNotFound {
		t.Errorf("get nonexistent status = %d, want 404", rec.Code)
	}

	// GetCurrentUser found
	rec = env.do(http.MethodGet, "/users/me", viewer.ID, viewer.Username, viewer.Role, "")
	if rec.Code != http.StatusOK {
		t.Errorf("get me status = %d, want 200", rec.Code)
	}

	// GetCurrentUser not found
	rec = env.do(http.MethodGet, "/users/me", "missing-id", "ghost", models.RoleViewer, "")
	if rec.Code != http.StatusNotFound {
		t.Errorf("get me missing status = %d, want 404", rec.Code)
	}
}

func TestUsers_Create(t *testing.T) {
	env := newUsersTestEnv(t)
	defer env.cleanup()

	admin := env.seedUser(t, "u-admin", "admin", "admin@test.com", "ValidPassword123!", models.RoleAdmin)

	tests := []struct {
		name       string
		body       string
		wantStatus int
	}{
		{"invalid json", `{bad`, http.StatusBadRequest},
		{"invalid username", `{"username":"ab","email":"a@b.com","password":"ValidPassword123!","role":"viewer"}`, http.StatusBadRequest},
		{"invalid email", `{"username":"alice","email":"not-an-email","password":"ValidPassword123!","role":"viewer"}`, http.StatusBadRequest},
		{"weak password", `{"username":"alice","email":"alice@test.com","password":"short","role":"viewer"}`, http.StatusBadRequest},
		{"invalid role", `{"username":"alice","email":"alice@test.com","password":"ValidPassword123!","role":"boss"}`, http.StatusBadRequest},
		{"duplicate username", `{"username":"admin","email":"other@test.com","password":"ValidPassword123!","role":"viewer"}`, http.StatusConflict},
		{"duplicate email", `{"username":"alice","email":"admin@test.com","password":"ValidPassword123!","role":"viewer"}`, http.StatusConflict},
		{"valid create", `{"username":"alice","email":"alice@test.com","password":"ValidPassword123!","role":"operator"}`, http.StatusCreated},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec := env.do(http.MethodPost, "/users", admin.ID, admin.Username, admin.Role, tt.body)
			if rec.Code != tt.wantStatus {
				t.Errorf("status = %d, want %d; body: %s", rec.Code, tt.wantStatus, rec.Body.String())
			}
		})
	}
}

func TestUsers_Update(t *testing.T) {
	env := newUsersTestEnv(t)
	defer env.cleanup()

	admin := env.seedUser(t, "u-admin", "admin", "admin@test.com", "ValidPassword123!", models.RoleAdmin)
	viewer := env.seedUser(t, "u-viewer", "viewer", "viewer@test.com", "ValidPassword123!", models.RoleViewer)

	tests := []struct {
		name       string
		targetID   string
		caller     *models.User
		body       string
		wantStatus int
	}{
		{"invalid json", viewer.ID, admin, `{bad`, http.StatusBadRequest},
		{"not found", "missing", admin, `{"email":"x@test.com"}`, http.StatusNotFound},
		{"invalid email", viewer.ID, admin, `{"email":"bad"}`, http.StatusBadRequest},
		{"duplicate email", viewer.ID, admin, `{"email":"admin@test.com"}`, http.StatusConflict},
		{"non-admin cannot change role", viewer.ID, viewer, `{"role":"admin"}`, http.StatusForbidden},
		{"admin cannot demote self", admin.ID, admin, `{"role":"viewer"}`, http.StatusBadRequest},
		{"invalid role", viewer.ID, admin, `{"role":"invalid"}`, http.StatusBadRequest},
		{"self email update", viewer.ID, viewer, `{"email":"viewer2@test.com"}`, http.StatusOK},
		{"admin promotes viewer to operator", viewer.ID, admin, `{"role":"operator"}`, http.StatusOK},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec := env.do(http.MethodPut, "/users/"+tt.targetID, tt.caller.ID, tt.caller.Username, tt.caller.Role, tt.body)
			if rec.Code != tt.wantStatus {
				t.Errorf("status = %d, want %d; body: %s", rec.Code, tt.wantStatus, rec.Body.String())
			}
		})
	}
}

func TestUsers_Delete(t *testing.T) {
	env := newUsersTestEnv(t)
	defer env.cleanup()

	admin := env.seedUser(t, "u-admin", "admin", "admin@test.com", "ValidPassword123!", models.RoleAdmin)
	viewer := env.seedUser(t, "u-viewer", "viewer", "viewer@test.com", "ValidPassword123!", models.RoleViewer)

	// Cannot delete self
	rec := env.do(http.MethodDelete, "/users/"+admin.ID, admin.ID, admin.Username, admin.Role, "")
	if rec.Code != http.StatusBadRequest {
		t.Errorf("self delete status = %d, want 400", rec.Code)
	}

	// Nonexistent
	rec = env.do(http.MethodDelete, "/users/missing", admin.ID, admin.Username, admin.Role, "")
	if rec.Code != http.StatusNotFound {
		t.Errorf("delete missing status = %d, want 404", rec.Code)
	}

	// Valid delete
	rec = env.do(http.MethodDelete, "/users/"+viewer.ID, admin.ID, admin.Username, admin.Role, "")
	if rec.Code != http.StatusNoContent {
		t.Fatalf("delete viewer status = %d, want 204; body: %s", rec.Code, rec.Body.String())
	}

	got, err := env.store.Users().GetByID(context.Background(), viewer.ID)
	if err != nil {
		t.Fatalf("get deleted user: %v", err)
	}
	if got != nil {
		t.Error("expected deleted user to be removed from storage")
	}
}

func TestUsers_ChangePassword(t *testing.T) {
	env := newUsersTestEnv(t)
	defer env.cleanup()

	viewer := env.seedUser(t, "u-viewer", "viewer", "viewer@test.com", "OldPassword123!", models.RoleViewer)

	// Seed a refresh token and a web session for viewer
	tok, _, err := models.NewRefreshToken(viewer.ID, time.Hour)
	if err != nil {
		t.Fatalf("new refresh token: %v", err)
	}
	if err := env.store.Tokens().Create(context.Background(), tok); err != nil {
		t.Fatalf("store refresh token: %v", err)
	}
	sess, err := env.sessions.Create(viewer.ID, viewer.Username, string(viewer.Role))
	if err != nil {
		t.Fatalf("create session: %v", err)
	}

	// Error cases
	for _, tc := range []struct {
		name       string
		callerID   string
		body       string
		wantStatus int
	}{
		{"invalid json", viewer.ID, `{bad`, http.StatusBadRequest},
		{"missing current password", viewer.ID, `{"new_password":"NewPassword123!"}`, http.StatusBadRequest},
		{"weak new password", viewer.ID, `{"current_password":"OldPassword123!","new_password":"weak"}`, http.StatusBadRequest},
		{"wrong current password", viewer.ID, `{"current_password":"WrongPassword1!","new_password":"NewPassword123!"}`, http.StatusBadRequest},
		{"user not found", "missing-id", `{"current_password":"OldPassword123!","new_password":"NewPassword123!"}`, http.StatusNotFound},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := env.do(http.MethodPut, "/users/me/password", tc.callerID, viewer.Username, viewer.Role, tc.body)
			if rec.Code != tc.wantStatus {
				t.Errorf("status = %d, want %d; body: %s", rec.Code, tc.wantStatus, rec.Body.String())
			}
		})
	}

	// Success
	rec := env.do(http.MethodPut, "/users/me/password", viewer.ID, viewer.Username, viewer.Role,
		`{"current_password":"OldPassword123!","new_password":"NewPassword123!"}`)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("change password status = %d, want 204; body: %s", rec.Code, rec.Body.String())
	}

	// Verify password hash updated
	updated, err := env.store.Users().GetByID(context.Background(), viewer.ID)
	if err != nil {
		t.Fatalf("get updated user: %v", err)
	}
	if err := bcrypt.CompareHashAndPassword([]byte(updated.PasswordHash), []byte("NewPassword123!")); err != nil {
		t.Errorf("new password does not match stored hash: %v", err)
	}

	// Verify session invalidated
	if _, ok := env.sessions.Get(sess.ID); ok {
		t.Error("expected web session to be invalidated after password change")
	}

	// Verify refresh token revoked
	storedTok, err := env.store.Tokens().GetByTokenHash(context.Background(), tok.TokenHash)
	if err != nil {
		t.Fatalf("get token: %v", err)
	}
	if storedTok != nil && storedTok.IsValid() {
		t.Error("expected refresh token to be revoked after password change")
	}
}

func TestUsers_ResetPassword(t *testing.T) {
	env := newUsersTestEnv(t)
	defer env.cleanup()

	admin1 := env.seedUser(t, "u-admin1", "admin1", "admin1@test.com", "AdminPassword1!", models.RoleAdmin)
	admin2 := env.seedUser(t, "u-admin2", "admin2", "admin2@test.com", "AdminPassword2!", models.RoleAdmin)
	viewer := env.seedUser(t, "u-viewer", "viewer", "viewer@test.com", "ViewerPassword1!", models.RoleViewer)

	tok, _, err := models.NewRefreshToken(viewer.ID, time.Hour)
	if err != nil {
		t.Fatalf("new refresh token: %v", err)
	}
	if err := env.store.Tokens().Create(context.Background(), tok); err != nil {
		t.Fatalf("store refresh token: %v", err)
	}
	sess, err := env.sessions.Create(viewer.ID, viewer.Username, string(viewer.Role))
	if err != nil {
		t.Fatalf("create session: %v", err)
	}

	for _, tc := range []struct {
		name       string
		targetID   string
		body       string
		wantStatus int
	}{
		{"admin cannot reset own password", admin1.ID, `{"password":"NewPassword123!"}`, http.StatusForbidden},
		{"invalid json", viewer.ID, `{bad`, http.StatusBadRequest},
		{"weak password", viewer.ID, `{"password":"short"}`, http.StatusBadRequest},
		{"target not found", "missing-id", `{"password":"NewPassword123!"}`, http.StatusNotFound},
		{"cannot reset another admin password", admin2.ID, `{"password":"NewPassword123!"}`, http.StatusForbidden},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := env.do(http.MethodPut, "/users/"+tc.targetID+"/password", admin1.ID, admin1.Username, admin1.Role, tc.body)
			if rec.Code != tc.wantStatus {
				t.Errorf("status = %d, want %d; body: %s", rec.Code, tc.wantStatus, rec.Body.String())
			}
		})
	}

	// Success resetting non-admin password
	rec := env.do(http.MethodPut, "/users/"+viewer.ID+"/password", admin1.ID, admin1.Username, admin1.Role,
		`{"password":"ResetPassword123!"}`)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("reset password status = %d, want 204; body: %s", rec.Code, rec.Body.String())
	}

	updated, err := env.store.Users().GetByID(context.Background(), viewer.ID)
	if err != nil {
		t.Fatalf("get updated user: %v", err)
	}
	if err := bcrypt.CompareHashAndPassword([]byte(updated.PasswordHash), []byte("ResetPassword123!")); err != nil {
		t.Errorf("reset password does not match stored hash: %v", err)
	}
	if _, ok := env.sessions.Get(sess.ID); ok {
		t.Error("expected web session to be invalidated after password reset")
	}
	storedTok, err := env.store.Tokens().GetByTokenHash(context.Background(), tok.TokenHash)
	if err != nil {
		t.Fatalf("get token: %v", err)
	}
	if storedTok != nil && storedTok.IsValid() {
		t.Error("expected refresh token to be revoked after password reset")
	}
}
