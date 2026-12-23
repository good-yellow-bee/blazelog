package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"testing"
	"time"

	"github.com/good-yellow-bee/blazelog/internal/api/auth"
	"github.com/good-yellow-bee/blazelog/internal/api/logs"
	"github.com/good-yellow-bee/blazelog/internal/api/middleware"
	"github.com/good-yellow-bee/blazelog/internal/models"
	"github.com/good-yellow-bee/blazelog/internal/storage"
)

type revocationFixture struct {
	srv      *Server
	store    *storage.SQLiteStorage
	logStore *inMemoryLogStorage
	adminTok string
}

func newRevocationFixture(t *testing.T) *revocationFixture {
	t.Helper()

	dbPath := filepath.Join(t.TempDir(), "blazelog-revocation.db")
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

	now := time.Now().UTC()
	ctx := context.Background()

	for _, p := range []*models.Project{
		{ID: "proj-a", Name: "project-a", CreatedAt: now, UpdatedAt: now},
		{ID: "proj-b", Name: "project-b", CreatedAt: now, UpdatedAt: now},
	} {
		if err := store.Projects().Create(ctx, p); err != nil {
			t.Fatalf("create project %s: %v", p.ID, err)
		}
	}

	logStore := &inMemoryLogStorage{
		repo: &inMemoryLogRepo{
			records: []*storage.LogRecord{
				{ID: "log-a", ProjectID: "proj-a", Timestamp: now.Add(-5 * time.Minute), Level: "error", Message: "project a error"},
				{ID: "log-b", ProjectID: "proj-b", Timestamp: now.Add(-4 * time.Minute), Level: "error", Message: "project b error"},
			},
		},
	}

	cfg := &Config{
		Address:          ":0",
		JWTSecret:        []byte("test-jwt-secret-32-bytes-long!!"),
		CSRFSecret:       "test-csrf-secret-32-bytes-long!!",
		WebUIEnabled:     true,
		AccessTokenTTL:   15 * time.Minute,
		RefreshTokenTTL:  24 * time.Hour,
		RateLimitPerIP:   1000,
		RateLimitPerUser: 1000,
		LockoutThreshold: 5,
		LockoutDuration:  30 * time.Minute,
	}

	srv, err := New(cfg, store, logStore)
	if err != nil {
		t.Fatalf("create server: %v", err)
	}
	t.Cleanup(func() { srv.Sessions().Close() })

	createTestUser(t, store, "root-admin", "ValidPassword123!", models.RoleAdmin)
	f := &revocationFixture{
		srv:      srv,
		store:    store,
		logStore: logStore,
	}
	adminAccess, _ := f.loginAPI(t, "root-admin", "ValidPassword123!")
	f.adminTok = adminAccess
	return f
}

func (f *revocationFixture) doBearer(method, path, token, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequestWithContext(context.Background(), method, path, bytes.NewBufferString(body))
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rec := httptest.NewRecorder()
	handler(f.srv).ServeHTTP(rec, req)
	return rec
}

func (f *revocationFixture) doSession(method, path, sessionID, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequestWithContext(context.Background(), method, path, bytes.NewBufferString(body))
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	if sessionID != "" {
		req.AddCookie(&http.Cookie{Name: "session_id", Value: sessionID})
	}
	rec := httptest.NewRecorder()
	handler(f.srv).ServeHTTP(rec, req)
	return rec
}

func (f *revocationFixture) loginAPI(t *testing.T, username, password string) (accessToken, refreshToken string) {
	t.Helper()
	body, _ := json.Marshal(map[string]string{"username": username, "password": password})
	rec := f.doBearer(http.MethodPost, "/api/v1/auth/login", "", string(body))
	if rec.Code != http.StatusOK {
		t.Fatalf("login %s failed: status=%d body=%s", username, rec.Code, rec.Body.String())
	}
	var resp struct {
		Data struct {
			AccessToken  string `json:"access_token"`
			RefreshToken string `json:"refresh_token"`
		} `json:"data"`
	}
	if err := json.NewDecoder(rec.Body).Decode(&resp); err != nil {
		t.Fatalf("decode login response: %v", err)
	}
	return resp.Data.AccessToken, resp.Data.RefreshToken
}

func (f *revocationFixture) refreshAPI(refreshToken string) *httptest.ResponseRecorder {
	body, _ := json.Marshal(map[string]string{"refresh_token": refreshToken})
	return f.doBearer(http.MethodPost, "/api/v1/auth/refresh", "", string(body))
}

func TestAccountDeletion_TakesEffectImmediately(t *testing.T) {
	f := newRevocationFixture(t)
	start := url.QueryEscape(time.Now().UTC().Add(-time.Hour).Format(time.RFC3339))

	target := createTestUser(t, f.store, "doomed-admin", "ValidPassword123!", models.RoleAdmin)
	accessTok, refreshTok := f.loginAPI(t, "doomed-admin", "ValidPassword123!")
	sess, err := f.srv.Sessions().Create(target.ID, target.Username, string(target.Role))
	if err != nil {
		t.Fatalf("create session: %v", err)
	}

	// Verify active access before deletion
	if rec := f.doSession(http.MethodGet, "/dashboard", sess.ID, ""); rec.Code != http.StatusOK {
		t.Fatalf("pre-delete /dashboard status = %d, want 200", rec.Code)
	}
	if rec := f.doBearer(http.MethodGet, "/api/v1/logs?start="+start, accessTok, ""); rec.Code != http.StatusOK {
		t.Fatalf("pre-delete /api/v1/logs status = %d, want 200", rec.Code)
	}

	// Admin deletes account
	if rec := f.doBearer(http.MethodDelete, "/api/v1/users/"+target.ID, f.adminTok, ""); rec.Code != http.StatusNoContent {
		t.Fatalf("delete user status = %d, want 204; body=%s", rec.Code, rec.Body.String())
	}

	// Web session loses access on next request (web pages redirect to /login, API returns 401)
	for _, path := range []string{"/dashboard", "/logs/data?start=" + start, "/settings/users"} {
		rec := f.doSession(http.MethodGet, path, sess.ID, "")
		if rec.Code != http.StatusFound || rec.Header().Get("Location") != "/login" {
			t.Errorf("post-delete web %s: status=%d location=%q, want 302 /login", path, rec.Code, rec.Header().Get("Location"))
		}
	}
	for _, path := range []string{"/api/v1/users", "/api/v1/logs?start=" + start} {
		rec := f.doSession(http.MethodGet, path, sess.ID, "")
		if rec.Code != http.StatusUnauthorized {
			t.Errorf("post-delete API via session %s: status=%d, want 401", path, rec.Code)
		}
	}

	// JWT access token loses access on next request
	for _, path := range []string{"/api/v1/logs?start=" + start, "/api/v1/users/me", "/api/v1/users"} {
		rec := f.doBearer(http.MethodGet, path, accessTok, "")
		if rec.Code != http.StatusUnauthorized {
			t.Errorf("post-delete API via JWT %s: status=%d, want 401", path, rec.Code)
		}
	}

	// Refresh token is rejected
	if rec := f.refreshAPI(refreshTok); rec.Code != http.StatusUnauthorized {
		t.Errorf("post-delete refresh status = %d, want 401; body=%s", rec.Code, rec.Body.String())
	}
}

func TestAccountRoleDemotion_TakesEffectImmediately(t *testing.T) {
	f := newRevocationFixture(t)
	start := url.QueryEscape(time.Now().UTC().Add(-time.Hour).Format(time.RFC3339))

	target := createTestUser(t, f.store, "demoted-user", "ValidPassword123!", models.RoleAdmin)
	accessTok, refreshTok := f.loginAPI(t, "demoted-user", "ValidPassword123!")
	sess, err := f.srv.Sessions().Create(target.ID, target.Username, string(target.Role))
	if err != nil {
		t.Fatalf("create session: %v", err)
	}

	// Verify admin access before demotion
	if rec := f.doSession(http.MethodGet, "/settings/users", sess.ID, ""); rec.Code != http.StatusOK {
		t.Fatalf("pre-demote /settings/users status = %d, want 200", rec.Code)
	}
	if rec := f.doBearer(http.MethodGet, "/api/v1/users", accessTok, ""); rec.Code != http.StatusOK {
		t.Fatalf("pre-demote /api/v1/users status = %d, want 200", rec.Code)
	}

	// Admin demotes account from admin to viewer
	if rec := f.doBearer(http.MethodPut, "/api/v1/users/"+target.ID, f.adminTok, `{"role":"viewer"}`); rec.Code != http.StatusOK {
		t.Fatalf("demote user status = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}

	// Web session is invalidated on role change
	if rec := f.doSession(http.MethodGet, "/settings/users", sess.ID, ""); rec.Code != http.StatusFound || rec.Header().Get("Location") != "/login" {
		t.Errorf("post-demote web /settings/users: status=%d location=%q, want 302 /login", rec.Code, rec.Header().Get("Location"))
	}
	if rec := f.doSession(http.MethodGet, "/api/v1/users", sess.ID, ""); rec.Code != http.StatusUnauthorized {
		t.Errorf("post-demote API via session /api/v1/users: status=%d, want 401", rec.Code)
	}

	// Existing JWT immediately uses updated role (403 on admin endpoint, no_project_access on logs)
	if rec := f.doBearer(http.MethodGet, "/api/v1/users", accessTok, ""); rec.Code != http.StatusForbidden {
		t.Errorf("post-demote API via JWT /api/v1/users: status=%d, want 403", rec.Code)
	}
	if rec := f.doBearer(http.MethodGet, "/api/v1/logs?start="+start, accessTok, ""); rec.Code != http.StatusForbidden {
		t.Errorf("post-demote API via JWT /api/v1/logs: status=%d, want 403", rec.Code)
	}

	// Refresh token is revoked on role change
	if rec := f.refreshAPI(refreshTok); rec.Code != http.StatusUnauthorized {
		t.Errorf("post-demote refresh status = %d, want 401; body=%s", rec.Code, rec.Body.String())
	}
}

func TestProjectMembershipRemoval_TakesEffectImmediately(t *testing.T) {
	f := newRevocationFixture(t)
	start := url.QueryEscape(time.Now().UTC().Add(-time.Hour).Format(time.RFC3339))

	target := createTestUser(t, f.store, "proj-member", "ValidPassword123!", models.RoleOperator)
	if err := f.store.Projects().AddUser(context.Background(), "proj-a", target.ID, models.RoleOperator); err != nil {
		t.Fatalf("add user to proj-a: %v", err)
	}

	accessTok, refreshTok := f.loginAPI(t, "proj-member", "ValidPassword123!")
	sess, err := f.srv.Sessions().Create(target.ID, target.Username, string(target.Role))
	if err != nil {
		t.Fatalf("create session: %v", err)
	}

	// Verify project A access before removal
	if rec := f.doBearer(http.MethodGet, "/api/v1/logs?start="+start, accessTok, ""); rec.Code != http.StatusOK {
		t.Fatalf("pre-remove /api/v1/logs status = %d, want 200", rec.Code)
	}
	if rec := f.doSession(http.MethodGet, "/api/v1/projects/proj-a", sess.ID, ""); rec.Code != http.StatusOK {
		t.Fatalf("pre-remove /api/v1/projects/proj-a status = %d, want 200", rec.Code)
	}

	// Admin removes user from proj-a
	if rec := f.doBearer(http.MethodDelete, "/api/v1/projects/proj-a/users/"+target.ID, f.adminTok, ""); rec.Code != http.StatusNoContent {
		t.Fatalf("remove user from proj-a status = %d, want 204; body=%s", rec.Code, rec.Body.String())
	}

	// Existing JWT immediately loses access to proj-a and gets no_project_access on /api/v1/logs
	rec := f.doBearer(http.MethodGet, "/api/v1/logs?start="+start, accessTok, "")
	if rec.Code != http.StatusForbidden {
		t.Errorf("post-remove JWT /api/v1/logs status = %d, want 403", rec.Code)
	}
	if rec := f.doBearer(http.MethodGet, "/api/v1/projects/proj-a", accessTok, ""); rec.Code != http.StatusForbidden {
		t.Errorf("post-remove JWT /api/v1/projects/proj-a status = %d, want 403", rec.Code)
	}

	// Web session immediately loses access to proj-a
	if rec := f.doSession(http.MethodGet, "/api/v1/projects/proj-a", sess.ID, ""); rec.Code != http.StatusForbidden {
		t.Errorf("post-remove session /api/v1/projects/proj-a status = %d, want 403", rec.Code)
	}
	if rec := f.doSession(http.MethodGet, "/logs/data?start="+start, sess.ID, ""); rec.Code != http.StatusOK {
		t.Fatalf("post-remove session /logs/data status = %d, want 200", rec.Code)
	} else {
		var data struct {
			Items []any `json:"items"`
		}
		if err := json.NewDecoder(rec.Body).Decode(&data); err != nil {
			t.Fatalf("decode /logs/data: %v", err)
		}
		if len(data.Items) != 0 {
			t.Errorf("post-remove session /logs/data items = %d, want 0", len(data.Items))
		}
	}

	// Refresh token produces a token that also has no access to proj-a
	refRec := f.refreshAPI(refreshTok)
	if refRec.Code != http.StatusOK {
		t.Fatalf("post-remove refresh status = %d, want 200; body=%s", refRec.Code, refRec.Body.String())
	}
	var refResp struct {
		Data struct {
			AccessToken string `json:"access_token"`
		} `json:"data"`
	}
	if err := json.NewDecoder(refRec.Body).Decode(&refResp); err != nil {
		t.Fatalf("decode refresh response: %v", err)
	}
	if rec := f.doBearer(http.MethodGet, "/api/v1/logs?start="+start, refResp.Data.AccessToken, ""); rec.Code != http.StatusForbidden {
		t.Errorf("post-remove refreshed JWT /api/v1/logs status = %d, want 403", rec.Code)
	}
	if rec := f.doBearer(http.MethodGet, "/api/v1/projects/proj-a", refResp.Data.AccessToken, ""); rec.Code != http.StatusForbidden {
		t.Errorf("post-remove refreshed JWT /api/v1/projects/proj-a status = %d, want 403", rec.Code)
	}
}

func TestAccountDeletion_RejectsLogoutJWT(t *testing.T) {
	f := newRevocationFixture(t)
	target := createTestUser(t, f.store, "logout-del", "ValidPassword123!", models.RoleViewer)
	accessTok, refreshTok := f.loginAPI(t, "logout-del", "ValidPassword123!")

	if rec := f.doBearer(http.MethodDelete, "/api/v1/users/"+target.ID, f.adminTok, ""); rec.Code != http.StatusNoContent {
		t.Fatalf("delete user status = %d, want 204", rec.Code)
	}

	body, _ := json.Marshal(map[string]string{"refresh_token": refreshTok})
	if rec := f.doBearer(http.MethodPost, "/api/v1/auth/logout", accessTok, string(body)); rec.Code != http.StatusUnauthorized {
		t.Errorf("post-delete /api/v1/auth/logout status = %d, want 401", rec.Code)
	}
}

func TestPartialProjectRemoval_KeepsRemainingProject(t *testing.T) {
	f := newRevocationFixture(t)
	start := url.QueryEscape(time.Now().UTC().Add(-time.Hour).Format(time.RFC3339))

	target := createTestUser(t, f.store, "multi-proj", "ValidPassword123!", models.RoleViewer)
	ctx := context.Background()
	if err := f.store.Projects().AddUser(ctx, "proj-a", target.ID, models.RoleViewer); err != nil {
		t.Fatalf("add proj-a: %v", err)
	}
	if err := f.store.Projects().AddUser(ctx, "proj-b", target.ID, models.RoleViewer); err != nil {
		t.Fatalf("add proj-b: %v", err)
	}
	accessTok, _ := f.loginAPI(t, "multi-proj", "ValidPassword123!")

	if rec := f.doBearer(http.MethodDelete, "/api/v1/projects/proj-a/users/"+target.ID, f.adminTok, ""); rec.Code != http.StatusNoContent {
		t.Fatalf("remove from proj-a status = %d, want 204", rec.Code)
	}

	if rec := f.doBearer(http.MethodGet, "/api/v1/projects/proj-a", accessTok, ""); rec.Code != http.StatusForbidden {
		t.Errorf("GET proj-a after removal status = %d, want 403", rec.Code)
	}
	rec := f.doBearer(http.MethodGet, "/api/v1/logs?start="+start, accessTok, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/logs with remaining proj-b status = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}
	var resp struct {
		Data struct {
			Items []struct {
				ID string `json:"id"`
			} `json:"items"`
		} `json:"data"`
	}
	if err := json.NewDecoder(rec.Body).Decode(&resp); err != nil {
		t.Fatalf("decode logs: %v", err)
	}
	if len(resp.Data.Items) != 1 || resp.Data.Items[0].ID != "log-b" {
		t.Errorf("logs after partial removal = %+v, want only log-b", resp.Data.Items)
	}
}

type midStreamRecorder struct {
	*httptest.ResponseRecorder
	onFirstFlush func()
	flushed      bool
}

func (m *midStreamRecorder) Flush() {
	m.ResponseRecorder.Flush()
	if !m.flushed {
		m.flushed = true
		if m.onFirstFlush != nil {
			m.onFirstFlush()
		}
	}
}

func TestOpenLogStream_ClosesOnProjectRemoval(t *testing.T) {
	f := newRevocationFixture(t)
	target := createTestUser(t, f.store, "stream-user", "ValidPassword123!", models.RoleOperator)
	if err := f.store.Projects().AddUser(context.Background(), "proj-a", target.ID, models.RoleOperator); err != nil {
		t.Fatalf("add user to proj-a: %v", err)
	}

	jwtSvc := auth.NewJWTService([]byte("test-jwt-secret-32-bytes-long!!"), 15*time.Minute)
	tok, err := jwtSvc.GenerateToken(target)
	if err != nil {
		t.Fatalf("generate token: %v", err)
	}

	logsHandler := logs.NewHandlerWithStorageAndConfig(f.logStore, f.store, logs.HandlerConfig{
		StreamMaxDuration:  2 * time.Second,
		StreamPollInterval: 20 * time.Millisecond,
	})
	streamHandler := middleware.JWTAuth(jwtSvc, f.store)(http.HandlerFunc(logsHandler.Stream))

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()

	req := httptest.NewRequestWithContext(ctx, http.MethodGet, "/api/v1/logs/stream?project_id=proj-a", nil)
	req.Header.Set("Authorization", "Bearer "+tok)

	rec := &midStreamRecorder{
		ResponseRecorder: httptest.NewRecorder(),
		onFirstFlush: func() {
			// Revoke project access immediately after stream opens.
			_ = f.store.Projects().RemoveUser(context.Background(), "proj-a", target.ID)
		},
	}

	streamHandler.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("stream status = %d, want 200", rec.Code)
	}
	if !bytes.Contains(rec.Body.Bytes(), []byte(`"reason":"forbidden"`)) {
		t.Errorf("expected stream to close with forbidden reason after project removal, got body: %s", rec.Body.String())
	}
}

func TestPasswordChange_EndsSessionsAccessAndRefreshTokens(t *testing.T) {
	f := newRevocationFixture(t)
	start := url.QueryEscape(time.Now().UTC().Add(-time.Hour).Format(time.RFC3339))

	t.Run("self password change ends session, JWT and refresh token", func(t *testing.T) {
		target := createTestUser(t, f.store, "pw-self", "ValidPassword123!", models.RoleOperator)
		if err := f.store.Projects().AddUser(context.Background(), "proj-a", target.ID, models.RoleOperator); err != nil {
			t.Fatalf("add user to proj-a: %v", err)
		}
		accessTok, refreshTok := f.loginAPI(t, "pw-self", "ValidPassword123!")
		sess, err := f.srv.Sessions().CreateWithVersion(target.ID, target.Username, string(target.Role), target.TokenVersion, time.Hour)
		if err != nil {
			t.Fatalf("create session: %v", err)
		}

		body := `{"current_password":"ValidPassword123!","new_password":"NewValidPassword456!"}`
		if rec := f.doBearer(http.MethodPut, "/api/v1/users/me/password", accessTok, body); rec.Code != http.StatusNoContent {
			t.Fatalf("change password status = %d, want 204; body=%s", rec.Code, rec.Body.String())
		}

		if rec := f.doBearer(http.MethodGet, "/api/v1/logs?start="+start, accessTok, ""); rec.Code != http.StatusUnauthorized {
			t.Errorf("post-passwd JWT /api/v1/logs status = %d, want 401", rec.Code)
		}
		if rec := f.doSession(http.MethodGet, "/dashboard", sess.ID, ""); rec.Code != http.StatusFound || rec.Header().Get("Location") != "/login" {
			t.Errorf("post-passwd web /dashboard status=%d location=%q, want 302 /login", rec.Code, rec.Header().Get("Location"))
		}
		if rec := f.refreshAPI(refreshTok); rec.Code != http.StatusUnauthorized {
			t.Errorf("post-passwd refresh status = %d, want 401", rec.Code)
		}
	})

	t.Run("out-of-process CLI password update ends in-memory session, JWT and refresh token without server restart", func(t *testing.T) {
		target := createTestUser(t, f.store, "pw-cli", "ValidPassword123!", models.RoleOperator)
		if err := f.store.Projects().AddUser(context.Background(), "proj-a", target.ID, models.RoleOperator); err != nil {
			t.Fatalf("add user to proj-a: %v", err)
		}
		accessTok, refreshTok := f.loginAPI(t, "pw-cli", "ValidPassword123!")
		sess, err := f.srv.Sessions().CreateWithVersion(target.ID, target.Username, string(target.Role), target.TokenVersion, time.Hour)
		if err != nil {
			t.Fatalf("create session: %v", err)
		}

		// Simulate blazelog user passwd running in a separate process (writes SQLite only, no access to server's in-memory session store).
		ctx := context.Background()
		if err := f.store.Users().UpdatePassword(ctx, target.ID, "new-bcrypt-hash"); err != nil {
			t.Fatalf("update user password: %v", err)
		}
		// Refresh token is also rejected by token_version mismatch even without RevokeAllForUser.

		// Existing JWT, in-memory web session, and refresh token all fail on the very next request.
		if rec := f.doBearer(http.MethodGet, "/api/v1/logs?start="+start, accessTok, ""); rec.Code != http.StatusUnauthorized {
			t.Errorf("post-cli-passwd JWT /api/v1/logs status = %d, want 401", rec.Code)
		}
		if rec := f.doSession(http.MethodGet, "/dashboard", sess.ID, ""); rec.Code != http.StatusFound || rec.Header().Get("Location") != "/login" {
			t.Errorf("post-cli-passwd web /dashboard status=%d location=%q, want 302 /login", rec.Code, rec.Header().Get("Location"))
		}
		if rec := f.doSession(http.MethodGet, "/api/v1/logs?start="+start, sess.ID, ""); rec.Code != http.StatusUnauthorized {
			t.Errorf("post-cli-passwd API session /api/v1/logs status = %d, want 401", rec.Code)
		}
		if rec := f.refreshAPI(refreshTok); rec.Code != http.StatusUnauthorized {
			t.Errorf("post-cli-passwd refresh status = %d, want 401", rec.Code)
		}
	})

	t.Run("session-authenticated API log stream closes on password change", func(t *testing.T) {
		target := createTestUser(t, f.store, "pw-stream-sess", "ValidPassword123!", models.RoleOperator)
		if err := f.store.Projects().AddUser(context.Background(), "proj-a", target.ID, models.RoleOperator); err != nil {
			t.Fatalf("add user to proj-a: %v", err)
		}
		sess, err := f.srv.Sessions().CreateWithVersion(target.ID, target.Username, string(target.Role), target.TokenVersion, time.Hour)
		if err != nil {
			t.Fatalf("create session: %v", err)
		}

		jwtSvc := auth.NewJWTService([]byte("test-jwt-secret-32-bytes-long!!"), 15*time.Minute)
		logsHandler := logs.NewHandlerWithStorageAndConfig(f.logStore, f.store, logs.HandlerConfig{
			StreamMaxDuration:  2 * time.Second,
			StreamPollInterval: 20 * time.Millisecond,
		})
		streamHandler := middleware.JWTOrSessionAuth(jwtSvc, f.srv.Sessions(), f.store)(http.HandlerFunc(logsHandler.Stream))

		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()

		req := httptest.NewRequestWithContext(ctx, http.MethodGet, "/api/v1/logs/stream?project_id=proj-a", nil)
		req.AddCookie(&http.Cookie{Name: "session_id", Value: sess.ID})

		rec := &midStreamRecorder{
			ResponseRecorder: httptest.NewRecorder(),
			onFirstFlush: func() {
				_ = f.store.Users().UpdatePassword(context.Background(), target.ID, "new-bcrypt-hash")
			},
		}

		streamHandler.ServeHTTP(rec, req)

		if rec.Code != http.StatusOK {
			t.Fatalf("stream status = %d, want 200", rec.Code)
		}
		if !bytes.Contains(rec.Body.Bytes(), []byte(`"reason":"unauthorized"`)) {
			t.Errorf("expected session stream to close with unauthorized after password change, got body: %s", rec.Body.String())
		}
	})
}
