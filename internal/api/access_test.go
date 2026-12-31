package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/good-yellow-bee/blazelog/internal/api/auth"
	"github.com/good-yellow-bee/blazelog/internal/api/logs"
	"github.com/good-yellow-bee/blazelog/internal/api/middleware"
	"github.com/good-yellow-bee/blazelog/internal/features"
	"github.com/good-yellow-bee/blazelog/internal/models"
	"github.com/good-yellow-bee/blazelog/internal/storage"
)

// inMemoryLogRepo filters seeded LogRecords by LogFilter / AggregationFilter project rules.
type inMemoryLogRepo struct {
	storage.LogRepository // methods the access tests don't use
	records               []*storage.LogRecord
}

func matchesProject(recordProjectID, filterProjectID string, filterProjectIDs []string, includeUnassigned bool) bool {
	if filterProjectID != "" {
		return recordProjectID == filterProjectID
	}
	if filterProjectIDs != nil {
		if recordProjectID == "" {
			return includeUnassigned
		}
		for _, id := range filterProjectIDs {
			if id == recordProjectID {
				return true
			}
		}
		return false
	}
	return true
}

func (r *inMemoryLogRepo) InsertBatch(ctx context.Context, entries []*storage.LogRecord) error {
	return nil
}

func (r *inMemoryLogRepo) Query(ctx context.Context, filter *storage.LogFilter) (*storage.LogQueryResult, error) {
	var matched []*storage.LogRecord
	for _, rec := range r.records {
		if matchesProject(rec.ProjectID, filter.ProjectID, filter.ProjectIDs, filter.IncludeUnassigned) {
			matched = append(matched, rec)
		}
	}
	return &storage.LogQueryResult{
		Entries: matched,
		Total:   int64(len(matched)),
	}, nil
}

func (r *inMemoryLogRepo) Count(ctx context.Context, filter *storage.LogFilter) (int64, error) {
	res, err := r.Query(ctx, filter)
	if err != nil {
		return 0, err
	}
	return res.Total, nil
}

func (r *inMemoryLogRepo) DeleteBefore(ctx context.Context, before time.Time) (int64, error) {
	return 0, nil
}

func (r *inMemoryLogRepo) CountByProject(ctx context.Context, projectID string) (int64, error) {
	return 0, nil
}

func (r *inMemoryLogRepo) DeleteByProject(ctx context.Context, projectID string) (int64, error) {
	return 0, nil
}

func (r *inMemoryLogRepo) DeleteProject(ctx context.Context, projectID string, deleteRecord func() error) (int64, error) {
	return 0, deleteRecord()
}

func (r *inMemoryLogRepo) CountByProjectText(ctx context.Context, projectID, text string) (int64, error) {
	return 0, nil
}

func (r *inMemoryLogRepo) DeleteByProjectText(ctx context.Context, projectID, text string) (int64, error) {
	return 0, nil
}

func (r *inMemoryLogRepo) GetErrorRates(ctx context.Context, filter *storage.AggregationFilter) (*storage.ErrorRateResult, error) {
	var total, errs int64
	for _, rec := range r.records {
		if matchesProject(rec.ProjectID, filter.ProjectID, filter.ProjectIDs, filter.IncludeUnassigned) {
			total++
			if rec.Level == "error" {
				errs++
			}
		}
	}
	return &storage.ErrorRateResult{TotalLogs: total, ErrorCount: errs}, nil
}

func (r *inMemoryLogRepo) GetTopSources(ctx context.Context, filter *storage.AggregationFilter, limit int) ([]*storage.SourceCount, error) {
	return []*storage.SourceCount{}, nil
}

func (r *inMemoryLogRepo) GetLogVolume(ctx context.Context, filter *storage.AggregationFilter, interval string) ([]*storage.VolumePoint, error) {
	return []*storage.VolumePoint{}, nil
}

func (r *inMemoryLogRepo) GetHTTPStats(ctx context.Context, filter *storage.AggregationFilter) (*storage.HTTPStatsResult, error) {
	return &storage.HTTPStatsResult{}, nil
}

func (r *inMemoryLogRepo) GetByID(ctx context.Context, id string) (*storage.LogRecord, error) {
	for _, rec := range r.records {
		if rec.ID == id {
			return rec, nil
		}
	}
	return nil, nil
}

func (r *inMemoryLogRepo) GetContext(ctx context.Context, filter *storage.ContextFilter) (*storage.ContextResult, error) {
	target, _ := r.GetByID(ctx, filter.TargetID)
	if target == nil {
		return nil, nil
	}
	return &storage.ContextResult{Target: target}, nil
}

type inMemoryLogStorage struct {
	repo *inMemoryLogRepo
}

func (s *inMemoryLogStorage) Open() error                    { return nil }
func (s *inMemoryLogStorage) Close() error                   { return nil }
func (s *inMemoryLogStorage) Migrate() error                 { return nil }
func (s *inMemoryLogStorage) Ping(ctx context.Context) error { return nil }
func (s *inMemoryLogStorage) Logs() storage.LogRepository    { return s.repo }

type accessFixture struct {
	srv        *Server
	store      storage.Storage
	logStore   *inMemoryLogStorage
	jwtService *auth.JWTService
	tokens     map[string]string
	users      map[string]*models.User
	cleanup    func()
}

func newAccessFixture(t *testing.T) *accessFixture {
	t.Helper()

	// The rules of the switched off functions are tested too.
	features.Alerts, features.SSHConnections = true, true
	t.Cleanup(func() { features.Alerts, features.SSHConnections = false, false })

	dbPath := filepath.Join(t.TempDir(), "blazelog-access.db")

	store := storage.NewSQLiteStorage(
		dbPath,
		[]byte("test-master-key-32-bytes-long!!"),
		[]byte("test-db-key-32-bytes-long!!!!!"),
	)
	if err := store.Init(); err != nil {
		t.Fatalf("init storage: %v", err)
	}
	t.Cleanup(func() { store.Close() })

	now := time.Now().UTC()
	logStore := &inMemoryLogStorage{
		repo: &inMemoryLogRepo{
			records: []*storage.LogRecord{
				{ID: "log-a", ProjectID: "proj-a", Timestamp: now.Add(-5 * time.Minute), Level: "error", Message: "error in project a"},
				{ID: "log-b", ProjectID: "proj-b", Timestamp: now.Add(-4 * time.Minute), Level: "error", Message: "error in project b"},
				{ID: "log-u", ProjectID: "", Timestamp: now.Add(-3 * time.Minute), Level: "info", Message: "unassigned log"},
			},
		},
	}

	jwtSecret := []byte("test-jwt-secret-32-bytes-long!!")
	cfg := &Config{
		Address:          ":0",
		JWTSecret:        jwtSecret,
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

	ctx := context.Background()

	// Seed projects
	for _, p := range []*models.Project{
		{ID: "proj-a", Name: "project-a", Description: "Project A", CreatedAt: now, UpdatedAt: now},
		{ID: "proj-b", Name: "project-b", Description: "Project B", CreatedAt: now, UpdatedAt: now},
		{ID: "proj-empty", Name: "project-empty", Description: "Project without logs", CreatedAt: now, UpdatedAt: now},
	} {
		if err := store.Projects().Create(ctx, p); err != nil {
			t.Fatalf("create project %s: %v", p.ID, err)
		}
	}

	// Seed users
	uAdmin := createTestUser(t, store, "admin-u", "ValidPassword123!", models.RoleAdmin)
	uOpA := createTestUser(t, store, "op-a", "ValidPassword123!", models.RoleOperator)
	uOpNone := createTestUser(t, store, "op-none", "ValidPassword123!", models.RoleOperator)
	uViewerA := createTestUser(t, store, "viewer-a", "ValidPassword123!", models.RoleViewer)
	uViewerNone := createTestUser(t, store, "viewer-none", "ValidPassword123!", models.RoleViewer)
	uViewerEmpty := createTestUser(t, store, "viewer-empty", "ValidPassword123!", models.RoleViewer)

	if err := store.Projects().AddUser(ctx, "proj-a", uOpA.ID, models.RoleOperator); err != nil {
		t.Fatalf("add op-a to proj-a: %v", err)
	}
	if err := store.Projects().AddUser(ctx, "proj-a", uViewerA.ID, models.RoleViewer); err != nil {
		t.Fatalf("add viewer-a to proj-a: %v", err)
	}
	if err := store.Projects().AddUser(ctx, "proj-empty", uViewerEmpty.ID, models.RoleViewer); err != nil {
		t.Fatalf("add viewer-empty to proj-empty: %v", err)
	}

	// Seed connections
	for _, c := range []*models.Connection{
		{ID: "conn-a", Name: "conn-a", Type: models.ConnectionTypeLocal, Status: models.ConnectionStatusUnknown, ProjectID: "proj-a", CreatedAt: now, UpdatedAt: now},
		{ID: "conn-b", Name: "conn-b", Type: models.ConnectionTypeLocal, Status: models.ConnectionStatusUnknown, ProjectID: "proj-b", CreatedAt: now, UpdatedAt: now},
		{ID: "conn-u", Name: "conn-u", Type: models.ConnectionTypeLocal, Status: models.ConnectionStatusUnknown, ProjectID: "", CreatedAt: now, UpdatedAt: now},
	} {
		if err := store.Connections().Create(ctx, c); err != nil {
			t.Fatalf("create connection %s: %v", c.ID, err)
		}
	}

	// Seed alerts and alert history
	for _, a := range []*models.AlertRule{
		{ID: "alert-a", Name: "alert-a", Type: models.AlertTypePattern, Condition: "error", Severity: models.SeverityHigh, Window: 5 * time.Minute, Cooldown: 10 * time.Minute, Notify: []string{}, Enabled: true, ProjectID: "proj-a", CreatedAt: now, UpdatedAt: now},
		{ID: "alert-b", Name: "alert-b", Type: models.AlertTypePattern, Condition: "error", Severity: models.SeverityHigh, Window: 5 * time.Minute, Cooldown: 10 * time.Minute, Notify: []string{}, Enabled: true, ProjectID: "proj-b", CreatedAt: now, UpdatedAt: now},
		{ID: "alert-u", Name: "alert-u", Type: models.AlertTypePattern, Condition: "error", Severity: models.SeverityLow, Window: 5 * time.Minute, Cooldown: 10 * time.Minute, Notify: []string{}, Enabled: true, ProjectID: "", CreatedAt: now, UpdatedAt: now},
	} {
		if err := store.Alerts().Create(ctx, a); err != nil {
			t.Fatalf("create alert %s: %v", a.ID, err)
		}
	}
	for _, h := range []*models.AlertHistory{
		{ID: "hist-a", AlertID: "alert-a", AlertName: "alert-a", Severity: models.SeverityHigh, Message: "fired a", MatchedLogs: 2, NotifiedAt: now, ProjectID: "proj-a", CreatedAt: now},
		{ID: "hist-b", AlertID: "alert-b", AlertName: "alert-b", Severity: models.SeverityHigh, Message: "fired b", MatchedLogs: 3, NotifiedAt: now, ProjectID: "proj-b", CreatedAt: now},
	} {
		if err := store.AlertHistory().Create(ctx, h); err != nil {
			t.Fatalf("create alert history %s: %v", h.ID, err)
		}
	}

	jwtSvc := auth.NewJWTService(jwtSecret, 15*time.Minute)
	usersMap := map[string]*models.User{
		"admin":        uAdmin,
		"op-a":         uOpA,
		"op-none":      uOpNone,
		"viewer-a":     uViewerA,
		"viewer-none":  uViewerNone,
		"viewer-empty": uViewerEmpty,
	}
	tokens := make(map[string]string, len(usersMap))
	for k, u := range usersMap {
		tok, err := jwtSvc.GenerateToken(u)
		if err != nil {
			t.Fatalf("generate token for %s: %v", k, err)
		}
		tokens[k] = tok
	}

	return &accessFixture{
		srv:        srv,
		store:      store,
		logStore:   logStore,
		jwtService: jwtSvc,
		tokens:     tokens,
		users:      usersMap,
		cleanup:    func() {},
	}
}

func (f *accessFixture) do(method, path, actor, body string) *httptest.ResponseRecorder {
	var reqBody *bytes.Buffer
	if body != "" {
		reqBody = bytes.NewBufferString(body)
	} else {
		reqBody = &bytes.Buffer{}
	}
	req := httptest.NewRequestWithContext(context.Background(), method, path, reqBody)
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	if actor != "" {
		req.Header.Set("Authorization", "Bearer "+f.tokens[actor])
	}
	rec := httptest.NewRecorder()
	handler(f.srv).ServeHTTP(rec, req)
	return rec
}

func TestAccess_APILogsList(t *testing.T) {
	f := newAccessFixture(t)
	defer f.cleanup()

	start := url.QueryEscape(time.Now().UTC().Add(-time.Hour).Format(time.RFC3339))

	tests := []struct {
		name          string
		actor         string
		query         string
		wantStatus    int
		wantErrorCode string
		wantIDs       []string
	}{
		{"unauthenticated", "", "", http.StatusUnauthorized, "UNAUTHORIZED", nil},
		{"admin all logs", "admin", "", http.StatusOK, "", []string{"log-a", "log-b", "log-u"}},
		{"admin project b", "admin", "&project_id=proj-b", http.StatusOK, "", []string{"log-b"}},
		{"operator-a default sees only project a", "op-a", "", http.StatusOK, "", []string{"log-a"}},
		{"operator-a project a", "op-a", "&project_id=proj-a", http.StatusOK, "", []string{"log-a"}},
		{"operator-a project b denied", "op-a", "&project_id=proj-b", http.StatusForbidden, "FORBIDDEN", nil},
		{"operator-none default returns no_project_access", "op-none", "", http.StatusForbidden, "no_project_access", nil},
		{"operator-none project a denied", "op-none", "&project_id=proj-a", http.StatusForbidden, "FORBIDDEN", nil},
		{"viewer-a default sees project a only", "viewer-a", "", http.StatusOK, "", []string{"log-a"}},
		{"viewer-a project a", "viewer-a", "&project_id=proj-a", http.StatusOK, "", []string{"log-a"}},
		{"viewer-a project b denied", "viewer-a", "&project_id=proj-b", http.StatusForbidden, "FORBIDDEN", nil},
		{"viewer-none default returns no_project_access", "viewer-none", "", http.StatusForbidden, "no_project_access", nil},
		{"viewer-none project a denied", "viewer-none", "&project_id=proj-a", http.StatusForbidden, "FORBIDDEN", nil},
		{"viewer with empty project returns 200 empty list", "viewer-empty", "", http.StatusOK, "", []string{}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec := f.do(http.MethodGet, "/api/v1/logs?start="+start+tt.query, tt.actor, "")
			if rec.Code != tt.wantStatus {
				t.Fatalf("status = %d, want %d; body: %s", rec.Code, tt.wantStatus, rec.Body.String())
			}
			if tt.wantStatus != http.StatusOK {
				if tt.wantErrorCode != "" {
					var errResp struct {
						Error struct {
							Code string `json:"code"`
						} `json:"error"`
					}
					if err := json.NewDecoder(rec.Body).Decode(&errResp); err != nil {
						t.Fatalf("decode error response: %v", err)
					}
					if errResp.Error.Code != tt.wantErrorCode {
						t.Errorf("error.code = %q, want %q", errResp.Error.Code, tt.wantErrorCode)
					}
				}
				return
			}
			var resp struct {
				Data struct {
					Items []struct {
						ID string `json:"id"`
					} `json:"items"`
				} `json:"data"`
			}
			if err := json.NewDecoder(rec.Body).Decode(&resp); err != nil {
				t.Fatalf("decode response: %v", err)
			}
			got := make([]string, len(resp.Data.Items))
			for i, item := range resp.Data.Items {
				got[i] = item.ID
			}
			sort.Strings(got)
			want := append([]string(nil), tt.wantIDs...)
			sort.Strings(want)
			if strings.Join(got, ",") != strings.Join(want, ",") {
				t.Errorf("log IDs = %v, want %v", got, want)
			}
		})
	}
}

func TestAccess_APILogsStats(t *testing.T) {
	f := newAccessFixture(t)
	defer f.cleanup()

	start := url.QueryEscape(time.Now().UTC().Add(-time.Hour).Format(time.RFC3339))

	tests := []struct {
		name       string
		actor      string
		query      string
		wantStatus int
		wantTotal  int64
	}{
		{"unauthenticated", "", "", http.StatusUnauthorized, 0},
		{"admin all", "admin", "", http.StatusOK, 3},
		{"admin project b", "admin", "&project_id=proj-b", http.StatusOK, 1},
		{"operator-a default", "op-a", "", http.StatusOK, 1},
		{"operator-a project a", "op-a", "&project_id=proj-a", http.StatusOK, 1},
		{"operator-a project b denied", "op-a", "&project_id=proj-b", http.StatusForbidden, 0},
		{"operator-none default zero counts", "op-none", "", http.StatusOK, 0},
		{"operator-none project a denied", "op-none", "&project_id=proj-a", http.StatusForbidden, 0},
		{"viewer-a default", "viewer-a", "", http.StatusOK, 1},
		{"viewer-a project b denied", "viewer-a", "&project_id=proj-b", http.StatusForbidden, 0},
		{"viewer-none default zero counts", "viewer-none", "", http.StatusOK, 0},
		{"viewer-none project a denied", "viewer-none", "&project_id=proj-a", http.StatusForbidden, 0},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec := f.do(http.MethodGet, "/api/v1/logs/stats?start="+start+tt.query, tt.actor, "")
			if rec.Code != tt.wantStatus {
				t.Fatalf("status = %d, want %d; body: %s", rec.Code, tt.wantStatus, rec.Body.String())
			}
			if tt.wantStatus != http.StatusOK {
				return
			}
			var resp struct {
				Data struct {
					ErrorRates struct {
						TotalLogs int64 `json:"total_logs"`
					} `json:"error_rates"`
				} `json:"data"`
			}
			if err := json.NewDecoder(rec.Body).Decode(&resp); err != nil {
				t.Fatalf("decode response: %v", err)
			}
			if resp.Data.ErrorRates.TotalLogs != tt.wantTotal {
				t.Errorf("total_logs = %d, want %d", resp.Data.ErrorRates.TotalLogs, tt.wantTotal)
			}
		})
	}
}

func TestAccess_APILogsContext(t *testing.T) {
	f := newAccessFixture(t)
	defer f.cleanup()

	tests := []struct {
		name       string
		actor      string
		logID      string
		wantStatus int
	}{
		{"unauthenticated", "", "log-a", http.StatusUnauthorized},
		{"admin log-a", "admin", "log-a", http.StatusOK},
		{"admin log-b", "admin", "log-b", http.StatusOK},
		{"admin log-u", "admin", "log-u", http.StatusOK},
		{"operator-a log-a", "op-a", "log-a", http.StatusOK},
		{"operator-a log-b hidden as 404", "op-a", "log-b", http.StatusNotFound},
		{"operator-a log-u hidden as 404", "op-a", "log-u", http.StatusNotFound},
		{"operator-none log-a hidden as 404", "op-none", "log-a", http.StatusNotFound},
		{"operator-none log-u hidden as 404", "op-none", "log-u", http.StatusNotFound},
		{"viewer-a log-a", "viewer-a", "log-a", http.StatusOK},
		{"viewer-a log-b hidden as 404", "viewer-a", "log-b", http.StatusNotFound},
		{"viewer-a log-u hidden as 404", "viewer-a", "log-u", http.StatusNotFound},
		{"viewer-none log-a hidden as 404", "viewer-none", "log-a", http.StatusNotFound},
		{"viewer-none log-u hidden as 404", "viewer-none", "log-u", http.StatusNotFound},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec := f.do(http.MethodGet, "/api/v1/logs/"+tt.logID+"/context", tt.actor, "")
			if rec.Code != tt.wantStatus {
				t.Errorf("status = %d, want %d; body: %s", rec.Code, tt.wantStatus, rec.Body.String())
			}
		})
	}
}

// flushCancelRecorder is an http.ResponseWriter + http.Flusher that cancels
// the request context on the first Flush so SSE handlers exit cleanly without
// opening a TCP socket.
type flushCancelRecorder struct {
	*httptest.ResponseRecorder
	cancel context.CancelFunc
}

func (f *flushCancelRecorder) Flush() {
	f.ResponseRecorder.Flush()
	if f.cancel != nil {
		f.cancel()
	}
}

func TestAccess_APILogsStream(t *testing.T) {
	f := newAccessFixture(t)
	defer f.cleanup()

	// Mount logs.Handler.Stream directly with JWTAuth so http.Flusher is preserved.
	logsHandler := logs.NewHandlerWithStorageAndConfig(f.logStore, f.store, logs.HandlerConfig{
		StreamMaxDuration:  5 * time.Second,
		StreamPollInterval: 50 * time.Millisecond,
	})
	streamHandler := middleware.JWTAuth(f.jwtService, f.store)(http.HandlerFunc(logsHandler.Stream))

	tests := []struct {
		name       string
		actor      string
		query      string
		wantStatus int
	}{
		{"unauthenticated", "", "", http.StatusUnauthorized},
		{"admin all", "admin", "", http.StatusOK},
		{"admin project b", "admin", "?project_id=proj-b", http.StatusOK},
		{"operator-a project a", "op-a", "?project_id=proj-a", http.StatusOK},
		{"operator-a project b denied", "op-a", "?project_id=proj-b", http.StatusForbidden},
		{"operator-none default", "op-none", "", http.StatusOK},
		{"operator-none project a denied", "op-none", "?project_id=proj-a", http.StatusForbidden},
		{"viewer-a project a", "viewer-a", "?project_id=proj-a", http.StatusOK},
		{"viewer-a project b denied", "viewer-a", "?project_id=proj-b", http.StatusForbidden},
		{"viewer-none default", "viewer-none", "", http.StatusOK},
		{"viewer-none project a denied", "viewer-none", "?project_id=proj-a", http.StatusForbidden},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()

			req := httptest.NewRequestWithContext(ctx, http.MethodGet, "/api/v1/logs/stream"+tt.query, nil)
			if tt.actor != "" {
				req.Header.Set("Authorization", "Bearer "+f.tokens[tt.actor])
			}
			rec := &flushCancelRecorder{ResponseRecorder: httptest.NewRecorder(), cancel: cancel}
			streamHandler.ServeHTTP(rec, req)

			if rec.Code != tt.wantStatus {
				t.Errorf("status = %d, want %d; body: %s", rec.Code, tt.wantStatus, rec.Body.String())
			}
			if tt.wantStatus == http.StatusOK {
				if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/event-stream") {
					t.Errorf("Content-Type = %q, want text/event-stream", ct)
				}
			}
		})
	}
}

func TestAccess_APIProjects(t *testing.T) {
	f := newAccessFixture(t)
	defer f.cleanup()

	tests := []struct {
		name       string
		method     string
		path       string
		actor      string
		body       string
		wantStatus int
		wantIDs    []string // checked when non-nil on GET /api/v1/projects
	}{
		{"list unauthenticated", http.MethodGet, "/api/v1/projects", "", "", http.StatusUnauthorized, nil},
		{"list admin sees all", http.MethodGet, "/api/v1/projects", "admin", "", http.StatusOK, []string{"proj-a", "proj-b", "proj-empty"}},
		{"list operator-a sees proj-a", http.MethodGet, "/api/v1/projects", "op-a", "", http.StatusOK, []string{"proj-a"}},
		{"list operator-none sees empty", http.MethodGet, "/api/v1/projects", "op-none", "", http.StatusOK, []string{}},
		{"list viewer-a sees proj-a", http.MethodGet, "/api/v1/projects", "viewer-a", "", http.StatusOK, []string{"proj-a"}},
		{"list viewer-none sees empty", http.MethodGet, "/api/v1/projects", "viewer-none", "", http.StatusOK, []string{}},

		{"get proj-a admin", http.MethodGet, "/api/v1/projects/proj-a", "admin", "", http.StatusOK, nil},
		{"get proj-b admin", http.MethodGet, "/api/v1/projects/proj-b", "admin", "", http.StatusOK, nil},
		{"get proj-a operator-a", http.MethodGet, "/api/v1/projects/proj-a", "op-a", "", http.StatusOK, nil},
		{"get proj-b operator-a denied", http.MethodGet, "/api/v1/projects/proj-b", "op-a", "", http.StatusForbidden, nil},
		{"get proj-a operator-none denied", http.MethodGet, "/api/v1/projects/proj-a", "op-none", "", http.StatusForbidden, nil},
		{"get proj-a viewer-a", http.MethodGet, "/api/v1/projects/proj-a", "viewer-a", "", http.StatusOK, nil},
		{"get proj-b viewer-a denied", http.MethodGet, "/api/v1/projects/proj-b", "viewer-a", "", http.StatusForbidden, nil},
		{"get proj-a viewer-none denied", http.MethodGet, "/api/v1/projects/proj-a", "viewer-none", "", http.StatusForbidden, nil},

		{"get users proj-a operator-a", http.MethodGet, "/api/v1/projects/proj-a/users", "op-a", "", http.StatusOK, nil},
		{"get users proj-b operator-a denied", http.MethodGet, "/api/v1/projects/proj-b/users", "op-a", "", http.StatusForbidden, nil},
		{"get users proj-a operator-none denied", http.MethodGet, "/api/v1/projects/proj-a/users", "op-none", "", http.StatusForbidden, nil},
		{"get users proj-a viewer-a", http.MethodGet, "/api/v1/projects/proj-a/users", "viewer-a", "", http.StatusOK, nil},
		{"get users proj-a viewer-none denied", http.MethodGet, "/api/v1/projects/proj-a/users", "viewer-none", "", http.StatusForbidden, nil},

		{"create project operator denied", http.MethodPost, "/api/v1/projects", "op-a", `{"name":"new-proj"}`, http.StatusForbidden, nil},
		{"create project viewer denied", http.MethodPost, "/api/v1/projects", "viewer-a", `{"name":"new-proj"}`, http.StatusForbidden, nil},
		{"create project admin allowed", http.MethodPost, "/api/v1/projects", "admin", `{"name":"new-proj"}`, http.StatusCreated, nil},

		{"update project operator denied", http.MethodPut, "/api/v1/projects/proj-a", "op-a", `{"description":"x"}`, http.StatusForbidden, nil},
		{"update project viewer denied", http.MethodPut, "/api/v1/projects/proj-a", "viewer-a", `{"description":"x"}`, http.StatusForbidden, nil},
		{"count logs op-a", http.MethodGet, "/api/v1/projects/proj-a/logs/count", "op-a", "", http.StatusForbidden, nil},
		{"erase logs op-a", http.MethodPost, "/api/v1/projects/proj-a/logs/erase", "op-a", `{"text":"x","confirm":true}`, http.StatusForbidden, nil},
		{"count logs viewer-a", http.MethodGet, "/api/v1/projects/proj-a/logs/count", "viewer-a", "", http.StatusForbidden, nil},
		{"erase logs viewer-a", http.MethodPost, "/api/v1/projects/proj-a/logs/erase", "viewer-a", `{"text":"x","confirm":true}`, http.StatusForbidden, nil},
		{"count logs admin", http.MethodGet, "/api/v1/projects/proj-a/logs/count", "admin", "", http.StatusOK, nil},
		{"erase logs admin", http.MethodPost, "/api/v1/projects/proj-a/logs/erase", "admin", `{"text":"x","confirm":true}`, http.StatusOK, nil},
		{"count logs unauthenticated", http.MethodGet, "/api/v1/projects/proj-a/logs/count", "", "", http.StatusUnauthorized, nil},
		{"erase logs unauthenticated", http.MethodPost, "/api/v1/projects/proj-a/logs/erase", "", `{"text":"x","confirm":true}`, http.StatusUnauthorized, nil},
		{"delete project operator denied", http.MethodDelete, "/api/v1/projects/proj-a", "op-a", "", http.StatusForbidden, nil},
		{"add user operator denied", http.MethodPost, "/api/v1/projects/proj-a/users", "op-a", `{"user_id":"test-viewer-none","role":"viewer"}`, http.StatusForbidden, nil},
		{"remove user viewer denied", http.MethodDelete, "/api/v1/projects/proj-a/users/test-viewer-a", "viewer-a", "", http.StatusForbidden, nil},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec := f.do(tt.method, tt.path, tt.actor, tt.body)
			if rec.Code != tt.wantStatus {
				t.Fatalf("status = %d, want %d; body: %s", rec.Code, tt.wantStatus, rec.Body.String())
			}
			if tt.wantIDs != nil {
				var resp struct {
					Data []struct {
						ID string `json:"id"`
					} `json:"data"`
				}
				if err := json.NewDecoder(rec.Body).Decode(&resp); err != nil {
					t.Fatalf("decode: %v", err)
				}
				got := make([]string, len(resp.Data))
				for i, p := range resp.Data {
					got[i] = p.ID
				}
				sort.Strings(got)
				want := append([]string(nil), tt.wantIDs...)
				sort.Strings(want)
				if strings.Join(got, ",") != strings.Join(want, ",") {
					t.Errorf("project IDs = %v, want %v", got, want)
				}
			}
		})
	}
}

func TestAccess_APIUsers(t *testing.T) {
	f := newAccessFixture(t)
	defer f.cleanup()

	opID := f.users["op-a"].ID
	viewerID := f.users["viewer-a"].ID

	tests := []struct {
		name       string
		method     string
		path       string
		actor      string
		body       string
		wantStatus int
	}{
		{"me unauthenticated", http.MethodGet, "/api/v1/users/me", "", "", http.StatusUnauthorized},
		{"me admin", http.MethodGet, "/api/v1/users/me", "admin", "", http.StatusOK},
		{"me operator", http.MethodGet, "/api/v1/users/me", "op-a", "", http.StatusOK},
		{"me viewer", http.MethodGet, "/api/v1/users/me", "viewer-a", "", http.StatusOK},
		{"me viewer-none", http.MethodGet, "/api/v1/users/me", "viewer-none", "", http.StatusOK},

		{"list admin", http.MethodGet, "/api/v1/users", "admin", "", http.StatusOK},
		{"list operator denied", http.MethodGet, "/api/v1/users", "op-a", "", http.StatusForbidden},
		{"list viewer denied", http.MethodGet, "/api/v1/users", "viewer-a", "", http.StatusForbidden},

		{"create operator denied", http.MethodPost, "/api/v1/users", "op-a", `{"username":"newu","email":"newu@test.com","password":"ValidPassword123!","role":"viewer"}`, http.StatusForbidden},
		{"create viewer denied", http.MethodPost, "/api/v1/users", "viewer-a", `{"username":"newu","email":"newu@test.com","password":"ValidPassword123!","role":"viewer"}`, http.StatusForbidden},
		{"create admin allowed", http.MethodPost, "/api/v1/users", "admin", `{"username":"newu","email":"newu@test.com","password":"ValidPassword123!","role":"viewer"}`, http.StatusCreated},

		{"get self operator", http.MethodGet, "/api/v1/users/" + opID, "op-a", "", http.StatusOK},
		{"get other operator denied", http.MethodGet, "/api/v1/users/" + viewerID, "op-a", "", http.StatusForbidden},
		{"get self viewer", http.MethodGet, "/api/v1/users/" + viewerID, "viewer-a", "", http.StatusOK},
		{"get other viewer denied", http.MethodGet, "/api/v1/users/" + opID, "viewer-a", "", http.StatusForbidden},
		{"get other admin", http.MethodGet, "/api/v1/users/" + viewerID, "admin", "", http.StatusOK},

		{"update self email viewer allowed", http.MethodPut, "/api/v1/users/" + viewerID, "viewer-a", `{"email":"viewer-new@test.com"}`, http.StatusOK},
		{"update self role viewer denied", http.MethodPut, "/api/v1/users/" + viewerID, "viewer-a", `{"role":"admin"}`, http.StatusForbidden},
		{"update other operator denied", http.MethodPut, "/api/v1/users/" + viewerID, "op-a", `{"email":"x@test.com"}`, http.StatusForbidden},

		{"reset password operator denied", http.MethodPut, "/api/v1/users/" + viewerID + "/password", "op-a", `{"password":"NewValidPassword1!"}`, http.StatusForbidden},
		{"reset password viewer denied", http.MethodPut, "/api/v1/users/" + viewerID + "/password", "viewer-a", `{"password":"NewValidPassword1!"}`, http.StatusForbidden},

		{"delete operator denied", http.MethodDelete, "/api/v1/users/" + viewerID, "op-a", "", http.StatusForbidden},
		{"delete viewer denied", http.MethodDelete, "/api/v1/users/" + viewerID, "viewer-a", "", http.StatusForbidden},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec := f.do(tt.method, tt.path, tt.actor, tt.body)
			if rec.Code != tt.wantStatus {
				t.Errorf("status = %d, want %d; body: %s", rec.Code, tt.wantStatus, rec.Body.String())
			}
		})
	}
}

func TestAccess_APIConnections(t *testing.T) {
	f := newAccessFixture(t)
	defer f.cleanup()

	tests := []struct {
		name       string
		method     string
		path       string
		actor      string
		body       string
		wantStatus int
		wantIDs    []string
	}{
		{"list unauthenticated", http.MethodGet, "/api/v1/connections", "", "", http.StatusUnauthorized, nil},
		{"list admin all", http.MethodGet, "/api/v1/connections", "admin", "", http.StatusOK, []string{"conn-a", "conn-b", "conn-u"}},
		{"list operator-a assigned", http.MethodGet, "/api/v1/connections", "op-a", "", http.StatusOK, []string{"conn-a"}},
		{"list operator-a project b denied", http.MethodGet, "/api/v1/connections?project_id=proj-b", "op-a", "", http.StatusForbidden, nil},
		{"list operator-none empty", http.MethodGet, "/api/v1/connections", "op-none", "", http.StatusOK, []string{}},
		{"list operator-none project a denied", http.MethodGet, "/api/v1/connections?project_id=proj-a", "op-none", "", http.StatusForbidden, nil},
		{"list viewer-a assigned only", http.MethodGet, "/api/v1/connections", "viewer-a", "", http.StatusOK, []string{"conn-a"}},
		{"list viewer-a project b denied", http.MethodGet, "/api/v1/connections?project_id=proj-b", "viewer-a", "", http.StatusForbidden, nil},
		{"list viewer-none empty", http.MethodGet, "/api/v1/connections", "viewer-none", "", http.StatusOK, []string{}},
		{"list viewer-none project a denied", http.MethodGet, "/api/v1/connections?project_id=proj-a", "viewer-none", "", http.StatusForbidden, nil},

		{"get conn-a admin", http.MethodGet, "/api/v1/connections/conn-a", "admin", "", http.StatusOK, nil},
		{"get conn-u admin", http.MethodGet, "/api/v1/connections/conn-u", "admin", "", http.StatusOK, nil},
		{"get conn-a operator-a", http.MethodGet, "/api/v1/connections/conn-a", "op-a", "", http.StatusOK, nil},
		{"get conn-b operator-a denied", http.MethodGet, "/api/v1/connections/conn-b", "op-a", "", http.StatusForbidden, nil},
		{"get conn-u operator-a denied", http.MethodGet, "/api/v1/connections/conn-u", "op-a", "", http.StatusForbidden, nil},
		{"get conn-a operator-none denied", http.MethodGet, "/api/v1/connections/conn-a", "op-none", "", http.StatusForbidden, nil},
		{"get conn-u operator-none denied", http.MethodGet, "/api/v1/connections/conn-u", "op-none", "", http.StatusForbidden, nil},
		{"get conn-a viewer-a", http.MethodGet, "/api/v1/connections/conn-a", "viewer-a", "", http.StatusOK, nil},
		{"get conn-b viewer-a denied", http.MethodGet, "/api/v1/connections/conn-b", "viewer-a", "", http.StatusForbidden, nil},
		{"get conn-u viewer-a denied", http.MethodGet, "/api/v1/connections/conn-u", "viewer-a", "", http.StatusForbidden, nil},
		{"get conn-u viewer-none denied", http.MethodGet, "/api/v1/connections/conn-u", "viewer-none", "", http.StatusForbidden, nil},
		{"get conn-a viewer-none denied", http.MethodGet, "/api/v1/connections/conn-a", "viewer-none", "", http.StatusForbidden, nil},

		{"create operator denied", http.MethodPost, "/api/v1/connections", "op-a", `{"name":"c-new","type":"local","project_id":"proj-a"}`, http.StatusForbidden, nil},
		{"create viewer denied", http.MethodPost, "/api/v1/connections", "viewer-a", `{"name":"c-new","type":"local","project_id":"proj-a"}`, http.StatusForbidden, nil},
		{"create admin allowed", http.MethodPost, "/api/v1/connections", "admin", `{"name":"c-new","type":"local","project_id":"proj-a"}`, http.StatusCreated, nil},
		{"update operator denied", http.MethodPut, "/api/v1/connections/conn-a", "op-a", `{"name":"c-upd"}`, http.StatusForbidden, nil},
		{"delete operator denied", http.MethodDelete, "/api/v1/connections/conn-a", "op-a", "", http.StatusForbidden, nil},
		{"test operator denied", http.MethodPost, "/api/v1/connections/conn-a/test", "op-a", "", http.StatusForbidden, nil},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec := f.do(tt.method, tt.path, tt.actor, tt.body)
			if rec.Code != tt.wantStatus {
				t.Fatalf("status = %d, want %d; body: %s", rec.Code, tt.wantStatus, rec.Body.String())
			}
			if tt.wantIDs != nil {
				var resp struct {
					Data []struct {
						ID string `json:"id"`
					} `json:"data"`
				}
				if err := json.NewDecoder(rec.Body).Decode(&resp); err != nil {
					t.Fatalf("decode: %v", err)
				}
				got := make([]string, len(resp.Data))
				for i, c := range resp.Data {
					got[i] = c.ID
				}
				sort.Strings(got)
				want := append([]string(nil), tt.wantIDs...)
				sort.Strings(want)
				if strings.Join(got, ",") != strings.Join(want, ",") {
					t.Errorf("connection IDs = %v, want %v", got, want)
				}
			}
		})
	}
}

func TestAccess_APIAlerts(t *testing.T) {
	f := newAccessFixture(t)
	defer f.cleanup()

	validCreate := `{"name":"rule-new","type":"pattern","condition":"error","severity":"high","window":"5m","cooldown":"10m","project_id":"proj-a"}`
	createProjB := `{"name":"rule-proj-b","type":"pattern","condition":"error","severity":"high","window":"5m","cooldown":"10m","project_id":"proj-b"}`
	createUnassigned := `{"name":"rule-unassigned","type":"pattern","condition":"error","severity":"high","window":"5m","cooldown":"10m"}`

	tests := []struct {
		name       string
		method     string
		path       string
		actor      string
		body       string
		wantStatus int
		wantIDs    []string
	}{
		{"list unauthenticated", http.MethodGet, "/api/v1/alerts", "", "", http.StatusUnauthorized, nil},
		{"list admin all", http.MethodGet, "/api/v1/alerts", "admin", "", http.StatusOK, []string{"alert-a", "alert-b", "alert-u"}},
		{"list operator-a assigned", http.MethodGet, "/api/v1/alerts", "op-a", "", http.StatusOK, []string{"alert-a"}},
		{"list operator-a project b denied", http.MethodGet, "/api/v1/alerts?project_id=proj-b", "op-a", "", http.StatusForbidden, nil},
		{"list operator-none empty", http.MethodGet, "/api/v1/alerts", "op-none", "", http.StatusOK, []string{}},
		{"list operator-none project a denied", http.MethodGet, "/api/v1/alerts?project_id=proj-a", "op-none", "", http.StatusForbidden, nil},
		{"list viewer-a assigned only", http.MethodGet, "/api/v1/alerts", "viewer-a", "", http.StatusOK, []string{"alert-a"}},
		{"list viewer-a project b denied", http.MethodGet, "/api/v1/alerts?project_id=proj-b", "viewer-a", "", http.StatusForbidden, nil},
		{"list viewer-none empty", http.MethodGet, "/api/v1/alerts", "viewer-none", "", http.StatusOK, []string{}},
		{"list viewer-none project a denied", http.MethodGet, "/api/v1/alerts?project_id=proj-a", "viewer-none", "", http.StatusForbidden, nil},

		{"get alert-a operator-a", http.MethodGet, "/api/v1/alerts/alert-a", "op-a", "", http.StatusOK, nil},
		{"get alert-b operator-a denied", http.MethodGet, "/api/v1/alerts/alert-b", "op-a", "", http.StatusForbidden, nil},
		{"get alert-u operator-a denied", http.MethodGet, "/api/v1/alerts/alert-u", "op-a", "", http.StatusForbidden, nil},
		{"get alert-a operator-none denied", http.MethodGet, "/api/v1/alerts/alert-a", "op-none", "", http.StatusForbidden, nil},
		{"get alert-a viewer-a", http.MethodGet, "/api/v1/alerts/alert-a", "viewer-a", "", http.StatusOK, nil},
		{"get alert-u viewer-a denied", http.MethodGet, "/api/v1/alerts/alert-u", "viewer-a", "", http.StatusForbidden, nil},
		{"get alert-u viewer-none denied", http.MethodGet, "/api/v1/alerts/alert-u", "viewer-none", "", http.StatusForbidden, nil},

		{"history admin all", http.MethodGet, "/api/v1/alerts/history", "admin", "", http.StatusOK, nil},
		{"history operator-a proj-a", http.MethodGet, "/api/v1/alerts/history?project_id=proj-a", "op-a", "", http.StatusOK, nil},
		{"history operator-a proj-b denied", http.MethodGet, "/api/v1/alerts/history?project_id=proj-b", "op-a", "", http.StatusForbidden, nil},
		{"history operator-none empty", http.MethodGet, "/api/v1/alerts/history", "op-none", "", http.StatusOK, nil},
		{"history viewer-a alert-b denied", http.MethodGet, "/api/v1/alerts/history?alert_id=alert-b", "viewer-a", "", http.StatusForbidden, nil},

		{"create viewer denied", http.MethodPost, "/api/v1/alerts", "viewer-a", validCreate, http.StatusForbidden, nil},
		{"create viewer-none denied", http.MethodPost, "/api/v1/alerts", "viewer-none", validCreate, http.StatusForbidden, nil},
		{"create operator-a on proj-a allowed", http.MethodPost, "/api/v1/alerts", "op-a", validCreate, http.StatusCreated, nil},
		{"create operator-a on proj-b denied", http.MethodPost, "/api/v1/alerts", "op-a", createProjB, http.StatusForbidden, nil},
		{"create operator-a unassigned denied", http.MethodPost, "/api/v1/alerts", "op-a", createUnassigned, http.StatusForbidden, nil},
		{"create operator-none on proj-a denied", http.MethodPost, "/api/v1/alerts", "op-none", validCreate, http.StatusForbidden, nil},
		{"create admin unassigned allowed", http.MethodPost, "/api/v1/alerts", "admin", createUnassigned, http.StatusCreated, nil},

		{"update alert-a operator-a allowed", http.MethodPut, "/api/v1/alerts/alert-a", "op-a", `{"description":"updated"}`, http.StatusOK, nil},
		{"update alert-a move to proj-b operator-a denied", http.MethodPut, "/api/v1/alerts/alert-a", "op-a", `{"project_id":"proj-b"}`, http.StatusForbidden, nil},
		{"update alert-a move to nonexistent project admin rejected", http.MethodPut, "/api/v1/alerts/alert-a", "admin", `{"project_id":"proj-missing"}`, http.StatusBadRequest, nil},
		{"update alert-a operator-none denied", http.MethodPut, "/api/v1/alerts/alert-a", "op-none", `{"description":"updated"}`, http.StatusForbidden, nil},
		{"update alert-b operator-a denied", http.MethodPut, "/api/v1/alerts/alert-b", "op-a", `{"description":"updated"}`, http.StatusForbidden, nil},
		{"update alert-a viewer-a denied", http.MethodPut, "/api/v1/alerts/alert-a", "viewer-a", `{"description":"updated"}`, http.StatusForbidden, nil},

		{"delete alert-a operator-a denied", http.MethodDelete, "/api/v1/alerts/alert-a", "op-a", "", http.StatusForbidden, nil},
		{"delete alert-a viewer-a denied", http.MethodDelete, "/api/v1/alerts/alert-a", "viewer-a", "", http.StatusForbidden, nil},
		{"delete alert-a admin allowed", http.MethodDelete, "/api/v1/alerts/alert-a", "admin", "", http.StatusNoContent, nil},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec := f.do(tt.method, tt.path, tt.actor, tt.body)
			if rec.Code != tt.wantStatus {
				t.Fatalf("status = %d, want %d; body: %s", rec.Code, tt.wantStatus, rec.Body.String())
			}
			if tt.wantIDs != nil {
				var resp struct {
					Data []struct {
						ID string `json:"id"`
					} `json:"data"`
				}
				if err := json.NewDecoder(rec.Body).Decode(&resp); err != nil {
					t.Fatalf("decode: %v", err)
				}
				got := make([]string, len(resp.Data))
				for i, a := range resp.Data {
					got[i] = a.ID
				}
				sort.Strings(got)
				want := append([]string(nil), tt.wantIDs...)
				sort.Strings(want)
				if strings.Join(got, ",") != strings.Join(want, ",") {
					t.Errorf("alert IDs = %v, want %v", got, want)
				}
			}
		})
	}
}

func TestAccess_APIAlertHistory(t *testing.T) {
	f := newAccessFixture(t)
	defer f.cleanup()

	tests := []struct {
		name       string
		path       string
		actor      string
		wantStatus int
		wantIDs    []string
	}{
		{"unauthenticated", "/api/v1/alerts/history", "", http.StatusUnauthorized, nil},
		{"admin all", "/api/v1/alerts/history", "admin", http.StatusOK, []string{"hist-a", "hist-b"}},
		{"operator-a project a", "/api/v1/alerts/history?project_id=proj-a", "op-a", http.StatusOK, []string{"hist-a"}},
		{"operator-a unfiltered returns empty", "/api/v1/alerts/history", "op-a", http.StatusOK, []string{}},
		{"operator-a project b denied", "/api/v1/alerts/history?project_id=proj-b", "op-a", http.StatusForbidden, nil},
		{"viewer-a unfiltered returns empty", "/api/v1/alerts/history", "viewer-a", http.StatusOK, []string{}},
		{"viewer-a alert-b denied", "/api/v1/alerts/history?alert_id=alert-b", "viewer-a", http.StatusForbidden, nil},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec := f.do(http.MethodGet, tt.path, tt.actor, "")
			if rec.Code != tt.wantStatus {
				t.Fatalf("status = %d, want %d; body: %s", rec.Code, tt.wantStatus, rec.Body.String())
			}
			if tt.wantIDs == nil {
				return
			}
			var resp struct {
				Data struct {
					Items []struct {
						ID string `json:"id"`
					} `json:"items"`
				} `json:"data"`
			}
			if err := json.NewDecoder(rec.Body).Decode(&resp); err != nil {
				t.Fatalf("decode history: %v", err)
			}
			got := make([]string, len(resp.Data.Items))
			for i, item := range resp.Data.Items {
				got[i] = item.ID
			}
			sort.Strings(got)
			want := append([]string(nil), tt.wantIDs...)
			sort.Strings(want)
			if strings.Join(got, ",") != strings.Join(want, ",") {
				t.Errorf("history IDs = %v, want %v", got, want)
			}
		})
	}
}
