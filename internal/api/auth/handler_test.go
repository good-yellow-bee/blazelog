package auth

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/crypto/bcrypt"

	"github.com/good-yellow-bee/blazelog/internal/models"
	"github.com/good-yellow-bee/blazelog/internal/storage"
)

type authTestEnv struct {
	handler *Handler
	store   storage.Storage
	lockout *LockoutTracker
	cleanup func()
}

func newAuthTestEnv(t *testing.T, lockoutThreshold int) *authTestEnv {
	t.Helper()

	dbPath := filepath.Join(t.TempDir(), "blazelog-auth-test.db")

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

	jwtSvc := NewJWTService([]byte("test-jwt-secret-32-bytes-long!!"), 15*time.Minute)
	lockout := NewLockoutTracker(lockoutThreshold, 15*time.Minute)
	h := NewHandler(store, jwtSvc, lockout, 24*time.Hour)

	return &authTestEnv{
		handler: h,
		store:   store,
		lockout: lockout,
		cleanup: func() {},
	}
}

func (e *authTestEnv) seedUser(t *testing.T, username, password string, role models.Role) *models.User {
	t.Helper()
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.MinCost)
	if err != nil {
		t.Fatalf("hash password: %v", err)
	}
	now := time.Now().UTC()
	u := &models.User{
		ID:           "id-" + username,
		Username:     username,
		Email:        username + "@test.com",
		PasswordHash: string(hash),
		Role:         role,
		CreatedAt:    now,
		UpdatedAt:    now,
	}
	if err := e.store.Users().Create(context.Background(), u); err != nil {
		t.Fatalf("create user %s: %v", username, err)
	}
	return u
}

func postJSON(h http.HandlerFunc, path, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequestWithContext(context.Background(), http.MethodPost, path, bytes.NewBufferString(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	h(rec, req)
	return rec
}

func TestHandler_LoginAndLockout(t *testing.T) {
	env := newAuthTestEnv(t, 3)
	defer env.cleanup()

	env.seedUser(t, "alice", "ValidPassword123!", models.RoleViewer)

	// Bad requests
	if rec := postJSON(env.handler.Login, "/api/v1/auth/login", `{bad`); rec.Code != http.StatusBadRequest {
		t.Errorf("invalid json status = %d, want 400", rec.Code)
	}
	if rec := postJSON(env.handler.Login, "/api/v1/auth/login", `{"username":"alice","password":""}`); rec.Code != http.StatusBadRequest {
		t.Errorf("missing password status = %d, want 400", rec.Code)
	}

	// Unknown user
	if rec := postJSON(env.handler.Login, "/api/v1/auth/login", `{"username":"nobody","password":"ValidPassword123!"}`); rec.Code != http.StatusUnauthorized {
		t.Errorf("unknown user status = %d, want 401", rec.Code)
	}

	// Two failed attempts followed by success clears failure counter
	for i := 0; i < 2; i++ {
		if rec := postJSON(env.handler.Login, "/api/v1/auth/login", `{"username":"alice","password":"WrongPassword1!"}`); rec.Code != http.StatusUnauthorized {
			t.Fatalf("wrong password attempt %d status = %d, want 401", i+1, rec.Code)
		}
	}
	rec := postJSON(env.handler.Login, "/api/v1/auth/login", `{"username":"alice","password":"ValidPassword123!"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("valid login before threshold status = %d, want 200; body: %s", rec.Code, rec.Body.String())
	}

	// Three consecutive failed attempts trigger lockout
	for i := 0; i < 3; i++ {
		if rec := postJSON(env.handler.Login, "/api/v1/auth/login", `{"username":"alice","password":"WrongPassword1!"}`); rec.Code != http.StatusUnauthorized {
			t.Fatalf("lockout attempt %d status = %d, want 401", i+1, rec.Code)
		}
	}

	// Locked out even with correct password
	rec = postJSON(env.handler.Login, "/api/v1/auth/login", `{"username":"alice","password":"ValidPassword123!"}`)
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("locked login status = %d, want 429; body: %s", rec.Code, rec.Body.String())
	}
}

func TestHandler_RefreshRotationAndErrors(t *testing.T) {
	env := newAuthTestEnv(t, 5)
	defer env.cleanup()

	env.seedUser(t, "bob", "ValidPassword123!", models.RoleOperator)

	// Bad requests
	if rec := postJSON(env.handler.Refresh, "/api/v1/auth/refresh", `{bad`); rec.Code != http.StatusBadRequest {
		t.Errorf("invalid json status = %d, want 400", rec.Code)
	}
	if rec := postJSON(env.handler.Refresh, "/api/v1/auth/refresh", `{"refresh_token":""}`); rec.Code != http.StatusBadRequest {
		t.Errorf("empty token status = %d, want 400", rec.Code)
	}
	if rec := postJSON(env.handler.Refresh, "/api/v1/auth/refresh", `{"refresh_token":"unknown-token"}`); rec.Code != http.StatusUnauthorized {
		t.Errorf("unknown token status = %d, want 401", rec.Code)
	}

	// Login to get initial refresh token
	loginRec := postJSON(env.handler.Login, "/api/v1/auth/login", `{"username":"bob","password":"ValidPassword123!"}`)
	if loginRec.Code != http.StatusOK {
		t.Fatalf("login status = %d, want 200", loginRec.Code)
	}
	var loginResp struct {
		Data LoginResponse `json:"data"`
	}
	if err := json.NewDecoder(loginRec.Body).Decode(&loginResp); err != nil {
		t.Fatalf("decode login: %v", err)
	}

	// Refresh succeeds and rotates token
	refreshRec := postJSON(env.handler.Refresh, "/api/v1/auth/refresh", `{"refresh_token":"`+loginResp.Data.RefreshToken+`"}`)
	if refreshRec.Code != http.StatusOK {
		t.Fatalf("refresh status = %d, want 200; body: %s", refreshRec.Code, refreshRec.Body.String())
	}
	var refreshResp struct {
		Data LoginResponse `json:"data"`
	}
	if err := json.NewDecoder(refreshRec.Body).Decode(&refreshResp); err != nil {
		t.Fatalf("decode refresh: %v", err)
	}
	if refreshResp.Data.AccessToken == "" || refreshResp.Data.RefreshToken == "" {
		t.Error("expected non-empty rotated tokens")
	}
	if refreshResp.Data.RefreshToken == loginResp.Data.RefreshToken {
		t.Error("expected rotated refresh token to differ from original")
	}

	// Reusing old refresh token fails
	reuseRec := postJSON(env.handler.Refresh, "/api/v1/auth/refresh", `{"refresh_token":"`+loginResp.Data.RefreshToken+`"}`)
	if reuseRec.Code != http.StatusUnauthorized {
		t.Errorf("reused old refresh token status = %d, want 401", reuseRec.Code)
	}
}

func TestHandler_Logout(t *testing.T) {
	env := newAuthTestEnv(t, 5)
	defer env.cleanup()

	env.seedUser(t, "carol", "ValidPassword123!", models.RoleViewer)

	if rec := postJSON(env.handler.Logout, "/api/v1/auth/logout", `{bad`); rec.Code != http.StatusBadRequest {
		t.Errorf("invalid json status = %d, want 400", rec.Code)
	}
	if rec := postJSON(env.handler.Logout, "/api/v1/auth/logout", `{"refresh_token":""}`); rec.Code != http.StatusBadRequest {
		t.Errorf("empty token status = %d, want 400", rec.Code)
	}

	loginRec := postJSON(env.handler.Login, "/api/v1/auth/login", `{"username":"carol","password":"ValidPassword123!"}`)
	if loginRec.Code != http.StatusOK {
		t.Fatalf("login status = %d, want 200; body: %s", loginRec.Code, loginRec.Body.String())
	}
	var loginResp struct {
		Data LoginResponse `json:"data"`
	}
	if err := json.NewDecoder(loginRec.Body).Decode(&loginResp); err != nil {
		t.Fatalf("decode login: %v", err)
	}

	// Logout revokes token
	logoutRec := postJSON(env.handler.Logout, "/api/v1/auth/logout", `{"refresh_token":"`+loginResp.Data.RefreshToken+`"}`)
	if logoutRec.Code != http.StatusNoContent {
		t.Fatalf("logout status = %d, want 204", logoutRec.Code)
	}

	// Refresh fails after logout
	refreshRec := postJSON(env.handler.Refresh, "/api/v1/auth/refresh", `{"refresh_token":"`+loginResp.Data.RefreshToken+`"}`)
	if refreshRec.Code != http.StatusUnauthorized {
		t.Errorf("refresh after logout status = %d, want 401", refreshRec.Code)
	}

	// Second logout with already-revoked token still returns 204
	logoutRec2 := postJSON(env.handler.Logout, "/api/v1/auth/logout", `{"refresh_token":"`+loginResp.Data.RefreshToken+`"}`)
	if logoutRec2.Code != http.StatusNoContent {
		t.Errorf("repeat logout status = %d, want 204", logoutRec2.Code)
	}
}

func TestTokenService_Lifecycle(t *testing.T) {
	env := newAuthTestEnv(t, 5)
	defer env.cleanup()

	u := env.seedUser(t, "dave", "ValidPassword123!", models.RoleViewer)
	ctx := context.Background()

	svc := NewTokenService(env.store, time.Hour)
	if svc.TTL() != time.Hour {
		t.Errorf("TTL = %v, want 1h", svc.TTL())
	}

	tok1, err := svc.CreateRefreshToken(ctx, u.ID)
	if err != nil {
		t.Fatalf("create token 1: %v", err)
	}
	tok2, err := svc.CreateRefreshToken(ctx, u.ID)
	if err != nil {
		t.Fatalf("create token 2: %v", err)
	}

	if err := svc.RevokeAllUserTokens(ctx, u.ID); err != nil {
		t.Fatalf("revoke all: %v", err)
	}
	if _, err := svc.ValidateRefreshToken(ctx, tok1); err == nil {
		t.Error("expected tok1 to be invalid after RevokeAllUserTokens")
	}
	if _, err := svc.ValidateRefreshToken(ctx, tok2); err == nil {
		t.Error("expected tok2 to be invalid after RevokeAllUserTokens")
	}

	// Expired token cleanup
	expiredSvc := NewTokenService(env.store, -25*time.Hour)
	expiredTok, err := expiredSvc.CreateRefreshToken(ctx, u.ID)
	if err != nil {
		t.Fatalf("create expired token: %v", err)
	}
	if _, err := svc.ValidateRefreshToken(ctx, expiredTok); err == nil {
		t.Error("expected expired token validation to fail")
	}
	deleted, err := svc.CleanupExpiredTokens(ctx)
	if err != nil {
		t.Fatalf("cleanup expired: %v", err)
	}
	if deleted < 1 {
		t.Errorf("deleted = %d, want >= 1", deleted)
	}
}

func TestLoginCountsAccountsApartFromUnknownNames(t *testing.T) {
	env := newAuthTestEnv(t, 5)
	env.seedUser(t, "alice", "Correct-Password-1", models.RoleViewer)
	for _, name := range []string{"alice", "nobody"} {
		req := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/login",
			bytes.NewBufferString(`{"username":"`+name+`","password":"wrong"}`))
		env.handler.Login(httptest.NewRecorder(), req)
	}
	if env.lockout.entries["alice"] == nil || env.lockout.unknown["alice"] != nil || env.lockout.unknown["nobody"] == nil {
		t.Errorf("accounts: %v, unknown: %v", env.lockout.entries, env.lockout.unknown)
	}
}
