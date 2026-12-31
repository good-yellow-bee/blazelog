package web

import (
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

	"golang.org/x/crypto/bcrypt"

	"github.com/good-yellow-bee/blazelog/internal/features"
	"github.com/good-yellow-bee/blazelog/internal/models"
	"github.com/good-yellow-bee/blazelog/internal/storage"
	"github.com/good-yellow-bee/blazelog/internal/web/session"
)

type webInMemoryLogRepo struct {
	storage.LogRepository // methods the access tests don't use
	records               []*storage.LogRecord
}

func webMatchesProject(recordProjectID, filterProjectID string, filterProjectIDs []string, includeUnassigned bool) bool {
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

func (r *webInMemoryLogRepo) InsertBatch(ctx context.Context, entries []*storage.LogRecord) error {
	return nil
}

func (r *webInMemoryLogRepo) Query(ctx context.Context, filter *storage.LogFilter) (*storage.LogQueryResult, error) {
	var matched []*storage.LogRecord
	for _, rec := range r.records {
		if webMatchesProject(rec.ProjectID, filter.ProjectID, filter.ProjectIDs, filter.IncludeUnassigned) {
			matched = append(matched, rec)
		}
	}
	return &storage.LogQueryResult{Entries: matched, Total: int64(len(matched))}, nil
}

func (r *webInMemoryLogRepo) Count(ctx context.Context, filter *storage.LogFilter) (int64, error) {
	res, err := r.Query(ctx, filter)
	if err != nil {
		return 0, err
	}
	return res.Total, nil
}

func (r *webInMemoryLogRepo) DeleteBefore(ctx context.Context, before time.Time) (int64, error) {
	return 0, nil
}

func (r *webInMemoryLogRepo) CountByProject(ctx context.Context, projectID string) (int64, error) {
	return 0, nil
}

func (r *webInMemoryLogRepo) DeleteByProject(ctx context.Context, projectID string) (int64, error) {
	return 0, nil
}

func (r *webInMemoryLogRepo) DeleteProject(ctx context.Context, projectID string, deleteRecord func() error) (int64, error) {
	return 0, deleteRecord()
}

func (r *webInMemoryLogRepo) CountByProjectText(ctx context.Context, projectID, text string) (int64, error) {
	return 0, nil
}

func (r *webInMemoryLogRepo) DeleteByProjectText(ctx context.Context, projectID, text string) (int64, error) {
	return 0, nil
}

func (r *webInMemoryLogRepo) GetErrorRates(ctx context.Context, filter *storage.AggregationFilter) (*storage.ErrorRateResult, error) {
	var total, errs int64
	for _, rec := range r.records {
		if webMatchesProject(rec.ProjectID, filter.ProjectID, filter.ProjectIDs, filter.IncludeUnassigned) {
			total++
			if rec.Level == "error" {
				errs++
			}
		}
	}
	return &storage.ErrorRateResult{TotalLogs: total, ErrorCount: errs}, nil
}

func (r *webInMemoryLogRepo) GetTopSources(ctx context.Context, filter *storage.AggregationFilter, limit int) ([]*storage.SourceCount, error) {
	return []*storage.SourceCount{}, nil
}

func (r *webInMemoryLogRepo) GetLogVolume(ctx context.Context, filter *storage.AggregationFilter, interval string) ([]*storage.VolumePoint, error) {
	return []*storage.VolumePoint{}, nil
}

func (r *webInMemoryLogRepo) GetHTTPStats(ctx context.Context, filter *storage.AggregationFilter) (*storage.HTTPStatsResult, error) {
	return &storage.HTTPStatsResult{}, nil
}

func (r *webInMemoryLogRepo) GetByID(ctx context.Context, id string) (*storage.LogRecord, error) {
	for _, rec := range r.records {
		if rec.ID == id {
			return rec, nil
		}
	}
	return nil, nil
}

func (r *webInMemoryLogRepo) GetContext(ctx context.Context, filter *storage.ContextFilter) (*storage.ContextResult, error) {
	target, _ := r.GetByID(ctx, filter.TargetID)
	if target == nil {
		return nil, nil
	}
	return &storage.ContextResult{Target: target}, nil
}

type webInMemoryLogStorage struct {
	repo *webInMemoryLogRepo
}

func (s *webInMemoryLogStorage) Open() error                    { return nil }
func (s *webInMemoryLogStorage) Close() error                   { return nil }
func (s *webInMemoryLogStorage) Migrate() error                 { return nil }
func (s *webInMemoryLogStorage) Ping(ctx context.Context) error { return nil }
func (s *webInMemoryLogStorage) Logs() storage.LogRepository    { return s.repo }

type webAccessFixture struct {
	server   *Server
	router   http.Handler
	sessions map[string]string
	cleanup  func()
}

func newWebAccessFixture(t *testing.T) *webAccessFixture {
	t.Helper()

	// The rules of the switched off functions are tested too.
	features.Alerts, features.SSHConnections = true, true
	t.Cleanup(func() { features.Alerts, features.SSHConnections = false, false })

	dbPath := filepath.Join(t.TempDir(), "blazelog-web-access.db")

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
	ctx := context.Background()

	for _, p := range []*models.Project{
		{ID: "proj-a", Name: "project-a", CreatedAt: now, UpdatedAt: now},
		{ID: "proj-b", Name: "project-b", CreatedAt: now, UpdatedAt: now},
	} {
		if err := store.Projects().Create(ctx, p); err != nil {
			t.Fatalf("create project %s: %v", p.ID, err)
		}
	}

	hash, err := bcrypt.GenerateFromPassword([]byte("ValidPassword123!"), bcrypt.MinCost)
	if err != nil {
		t.Fatalf("hash password: %v", err)
	}
	makeUser := func(id, username string, role models.Role) *models.User {
		u := &models.User{
			ID:           id,
			Username:     username,
			Email:        username + "@test.com",
			PasswordHash: string(hash),
			Role:         role,
			CreatedAt:    now,
			UpdatedAt:    now,
		}
		if err := store.Users().Create(ctx, u); err != nil {
			t.Fatalf("create user %s: %v", username, err)
		}
		return u
	}

	uAdmin := makeUser("u-admin", "admin", models.RoleAdmin)
	uOpA := makeUser("u-op-a", "op-a", models.RoleOperator)
	uOpNone := makeUser("u-op-none", "op-none", models.RoleOperator)
	uViewerA := makeUser("u-viewer-a", "viewer-a", models.RoleViewer)
	uViewerNone := makeUser("u-viewer-none", "viewer-none", models.RoleViewer)

	if err := store.Projects().AddUser(ctx, "proj-a", uOpA.ID, models.RoleOperator); err != nil {
		t.Fatalf("add op-a to proj-a: %v", err)
	}
	if err := store.Projects().AddUser(ctx, "proj-a", uViewerA.ID, models.RoleViewer); err != nil {
		t.Fatalf("add viewer-a to proj-a: %v", err)
	}

	// Seed enabled alerts for dashboard active alerts counts
	for _, a := range []*models.AlertRule{
		{ID: "alert-a", Name: "alert-a", Type: models.AlertTypePattern, Condition: "error", Severity: models.SeverityHigh, Window: 5 * time.Minute, Cooldown: 10 * time.Minute, Notify: []string{}, Enabled: true, ProjectID: "proj-a", CreatedAt: now, UpdatedAt: now},
		{ID: "alert-b", Name: "alert-b", Type: models.AlertTypePattern, Condition: "error", Severity: models.SeverityHigh, Window: 5 * time.Minute, Cooldown: 10 * time.Minute, Notify: []string{}, Enabled: true, ProjectID: "proj-b", CreatedAt: now, UpdatedAt: now},
		{ID: "alert-u", Name: "alert-u", Type: models.AlertTypePattern, Condition: "error", Severity: models.SeverityLow, Window: 5 * time.Minute, Cooldown: 10 * time.Minute, Notify: []string{}, Enabled: true, ProjectID: "", CreatedAt: now, UpdatedAt: now},
	} {
		if err := store.Alerts().Create(ctx, a); err != nil {
			t.Fatalf("create alert %s: %v", a.ID, err)
		}
	}

	logStore := &webInMemoryLogStorage{
		repo: &webInMemoryLogRepo{
			records: []*storage.LogRecord{
				{ID: "log-a", ProjectID: "proj-a", Timestamp: now.Add(-5 * time.Minute), Level: "error", Message: "error in project a"},
				{ID: "log-b", ProjectID: "proj-b", Timestamp: now.Add(-4 * time.Minute), Level: "error", Message: "error in project b"},
				{ID: "log-u", ProjectID: "", Timestamp: now.Add(-3 * time.Minute), Level: "info", Message: "unassigned log"},
			},
		},
	}

	sessStore := session.NewStore(time.Hour)
	t.Cleanup(func() { sessStore.Close() })
	sessions := map[string]string{}
	for key, u := range map[string]*models.User{
		"admin":       uAdmin,
		"op-a":        uOpA,
		"op-none":     uOpNone,
		"viewer-a":    uViewerA,
		"viewer-none": uViewerNone,
	} {
		s, err := sessStore.Create(u.ID, u.Username, string(u.Role))
		if err != nil {
			t.Fatalf("create session for %s: %v", key, err)
		}
		sessions[key] = s.ID
	}

	webSrv := NewServerWithSessions(store, logStore, "test-csrf-secret-32-bytes-long!!", nil, sessStore, false, 0, 0, 0)

	return &webAccessFixture{
		server:   webSrv,
		router:   webSrv.Routes(),
		sessions: sessions,
		cleanup:  func() {},
	}
}

func (f *webAccessFixture) get(path, actor string) *httptest.ResponseRecorder {
	req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, path, nil)
	if actor != "" {
		req.AddCookie(&http.Cookie{Name: "session_id", Value: f.sessions[actor]})
	}
	rec := httptest.NewRecorder()
	f.router.ServeHTTP(rec, req)
	return rec
}

func TestAccess_WebDashboardStats(t *testing.T) {
	f := newWebAccessFixture(t)
	defer f.cleanup()

	tests := []struct {
		name       string
		actor      string
		query      string
		wantStatus int
		wantLogs   int64
		wantAlerts int
	}{
		{"unauthenticated redirects", "", "", http.StatusFound, 0, 0},
		{"admin all", "admin", "", http.StatusOK, 3, 3},
		{"admin project b", "admin", "?project_id=proj-b", http.StatusOK, 1, 1},
		{"operator-a default", "op-a", "", http.StatusOK, 1, 1},
		{"operator-a project a", "op-a", "?project_id=proj-a", http.StatusOK, 1, 1},
		{"operator-a project b denied", "op-a", "?project_id=proj-b", http.StatusForbidden, 0, 0},
		{"operator-none default", "op-none", "", http.StatusOK, 0, 0},
		{"operator-none project a denied", "op-none", "?project_id=proj-a", http.StatusForbidden, 0, 0},
		{"viewer-a default", "viewer-a", "", http.StatusOK, 1, 1},
		{"viewer-a project b denied", "viewer-a", "?project_id=proj-b", http.StatusForbidden, 0, 0},
		{"viewer-none default", "viewer-none", "", http.StatusOK, 0, 0},
		{"viewer-none project a denied", "viewer-none", "?project_id=proj-a", http.StatusForbidden, 0, 0},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec := f.get("/dashboard/stats"+tt.query, tt.actor)
			if rec.Code != tt.wantStatus {
				t.Fatalf("status = %d, want %d; body: %s", rec.Code, tt.wantStatus, rec.Body.String())
			}
			if tt.wantStatus != http.StatusOK {
				return
			}
			var stats struct {
				TotalLogs    int64 `json:"total_logs"`
				ActiveAlerts int   `json:"active_alerts"`
			}
			if err := json.NewDecoder(rec.Body).Decode(&stats); err != nil {
				t.Fatalf("decode stats: %v", err)
			}
			if stats.TotalLogs != tt.wantLogs {
				t.Errorf("total_logs = %d, want %d", stats.TotalLogs, tt.wantLogs)
			}
			if stats.ActiveAlerts != tt.wantAlerts {
				t.Errorf("active_alerts = %d, want %d", stats.ActiveAlerts, tt.wantAlerts)
			}
		})
	}
}

func TestAccess_WebLogsData(t *testing.T) {
	f := newWebAccessFixture(t)
	defer f.cleanup()

	start := url.QueryEscape(time.Now().UTC().Add(-time.Hour).Format(time.RFC3339))

	tests := []struct {
		name       string
		actor      string
		query      string
		wantStatus int
		wantIDs    []string
	}{
		{"unauthenticated redirects", "", "", http.StatusFound, nil},
		{"admin all", "admin", "", http.StatusOK, []string{"log-a", "log-b", "log-u"}},
		{"operator-a default", "op-a", "", http.StatusOK, []string{"log-a"}},
		{"operator-a project b denied", "op-a", "&project_id=proj-b", http.StatusForbidden, nil},
		{"operator-none default", "op-none", "", http.StatusOK, []string{}},
		{"operator-none project a denied", "op-none", "&project_id=proj-a", http.StatusForbidden, nil},
		{"viewer-a default", "viewer-a", "", http.StatusOK, []string{"log-a"}},
		{"viewer-a project b denied", "viewer-a", "&project_id=proj-b", http.StatusForbidden, nil},
		{"viewer-none default", "viewer-none", "", http.StatusOK, []string{}},
		{"viewer-none project a denied", "viewer-none", "&project_id=proj-a", http.StatusForbidden, nil},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec := f.get("/logs/data?start="+start+tt.query, tt.actor)
			if rec.Code != tt.wantStatus {
				t.Fatalf("status = %d, want %d; body: %s", rec.Code, tt.wantStatus, rec.Body.String())
			}
			if tt.wantStatus != http.StatusOK {
				return
			}
			var resp struct {
				Items []struct {
					ID string `json:"id"`
				} `json:"items"`
			}
			if err := json.NewDecoder(rec.Body).Decode(&resp); err != nil {
				t.Fatalf("decode: %v", err)
			}
			got := make([]string, len(resp.Items))
			for i, item := range resp.Items {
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

func TestAccess_WebLogsContext(t *testing.T) {
	f := newWebAccessFixture(t)
	defer f.cleanup()

	tests := []struct {
		name       string
		actor      string
		logID      string
		wantStatus int
	}{
		{"unauthenticated redirects", "", "log-a", http.StatusFound},
		{"admin log-b", "admin", "log-b", http.StatusOK},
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
			rec := f.get("/logs/"+tt.logID+"/context", tt.actor)
			if rec.Code != tt.wantStatus {
				t.Errorf("status = %d, want %d; body: %s", rec.Code, tt.wantStatus, rec.Body.String())
			}
		})
	}
}

func TestAccess_WebLogsExport(t *testing.T) {
	f := newWebAccessFixture(t)
	defer f.cleanup()

	start := url.QueryEscape(time.Now().UTC().Add(-time.Hour).Format(time.RFC3339))

	tests := []struct {
		name       string
		actor      string
		query      string
		wantStatus int
		wantIDs    []string
	}{
		{"unauthenticated redirects", "", "", http.StatusFound, nil},
		{"admin all", "admin", "", http.StatusOK, []string{"log-a", "log-b", "log-u"}},
		{"operator-a default", "op-a", "", http.StatusOK, []string{"log-a"}},
		{"operator-a project b denied", "op-a", "&project_id=proj-b", http.StatusForbidden, nil},
		{"operator-none default", "op-none", "", http.StatusOK, []string{}},
		{"operator-none project a denied", "op-none", "&project_id=proj-a", http.StatusForbidden, nil},
		{"viewer-a default", "viewer-a", "", http.StatusOK, []string{"log-a"}},
		{"viewer-a project b denied", "viewer-a", "&project_id=proj-b", http.StatusForbidden, nil},
		{"viewer-none default", "viewer-none", "", http.StatusOK, []string{}},
		{"viewer-none project a denied", "viewer-none", "&project_id=proj-a", http.StatusForbidden, nil},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec := f.get("/logs/export?format=json&start="+start+tt.query, tt.actor)
			if rec.Code != tt.wantStatus {
				t.Fatalf("status = %d, want %d; body: %s", rec.Code, tt.wantStatus, rec.Body.String())
			}
			if tt.wantStatus != http.StatusOK {
				return
			}
			var items []struct {
				ID string `json:"id"`
			}
			if err := json.NewDecoder(rec.Body).Decode(&items); err != nil {
				t.Fatalf("decode export: %v", err)
			}
			got := make([]string, len(items))
			for i, item := range items {
				got[i] = item.ID
			}
			sort.Strings(got)
			want := append([]string(nil), tt.wantIDs...)
			sort.Strings(want)
			if strings.Join(got, ",") != strings.Join(want, ",") {
				t.Errorf("exported IDs = %v, want %v", got, want)
			}
		})
	}
}

type webFlushCancelRecorder struct {
	*httptest.ResponseRecorder
	cancel context.CancelFunc
}

func (f *webFlushCancelRecorder) Flush() {
	f.ResponseRecorder.Flush()
	if f.cancel != nil {
		f.cancel()
	}
}

func TestAccess_WebLogsStream(t *testing.T) {
	f := newWebAccessFixture(t)
	defer f.cleanup()

	tests := []struct {
		name       string
		actor      string
		query      string
		wantStatus int
	}{
		{"unauthenticated redirects", "", "", http.StatusFound},
		{"admin all", "admin", "", http.StatusOK},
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

			req := httptest.NewRequestWithContext(ctx, http.MethodGet, "/logs/stream"+tt.query, nil)
			if tt.actor != "" {
				req.AddCookie(&http.Cookie{Name: "session_id", Value: f.sessions[tt.actor]})
			}
			rec := &webFlushCancelRecorder{ResponseRecorder: httptest.NewRecorder(), cancel: cancel}
			f.router.ServeHTTP(rec, req)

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

func TestAccess_WebLogsProjects(t *testing.T) {
	f := newWebAccessFixture(t)
	defer f.cleanup()

	tests := []struct {
		name       string
		actor      string
		wantStatus int
		wantIDs    []string
	}{
		{"unauthenticated redirects", "", http.StatusFound, nil},
		{"admin sees all", "admin", http.StatusOK, []string{"proj-a", "proj-b"}},
		{"operator-a sees proj-a", "op-a", http.StatusOK, []string{"proj-a"}},
		{"operator-none sees empty", "op-none", http.StatusOK, []string{}},
		{"viewer-a sees proj-a", "viewer-a", http.StatusOK, []string{"proj-a"}},
		{"viewer-none sees empty", "viewer-none", http.StatusOK, []string{}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec := f.get("/logs/projects", tt.actor)
			if rec.Code != tt.wantStatus {
				t.Fatalf("status = %d, want %d; body: %s", rec.Code, tt.wantStatus, rec.Body.String())
			}
			if tt.wantStatus != http.StatusOK {
				return
			}
			var items []struct {
				ID string `json:"id"`
			}
			if err := json.NewDecoder(rec.Body).Decode(&items); err != nil {
				t.Fatalf("decode: %v", err)
			}
			got := make([]string, len(items))
			for i, item := range items {
				got[i] = item.ID
			}
			sort.Strings(got)
			want := append([]string(nil), tt.wantIDs...)
			sort.Strings(want)
			if strings.Join(got, ",") != strings.Join(want, ",") {
				t.Errorf("project IDs = %v, want %v", got, want)
			}
		})
	}
}

func TestAccess_WebSettingsPages(t *testing.T) {
	f := newWebAccessFixture(t)
	defer f.cleanup()

	tests := []struct {
		name       string
		path       string
		actor      string
		wantStatus int
	}{
		{"dashboard unauthenticated", "/dashboard", "", http.StatusFound},
		{"dashboard viewer", "/dashboard", "viewer-a", http.StatusOK},

		{"logs page unauthenticated", "/logs", "", http.StatusFound},
		{"logs page viewer", "/logs", "viewer-a", http.StatusOK},

		{"alerts unauthenticated", "/settings/alerts", "", http.StatusFound},
		{"alerts admin", "/settings/alerts", "admin", http.StatusOK},
		{"alerts operator", "/settings/alerts", "op-a", http.StatusOK},
		{"alerts viewer", "/settings/alerts", "viewer-a", http.StatusOK},

		{"projects unauthenticated", "/settings/projects", "", http.StatusFound},
		{"projects admin", "/settings/projects", "admin", http.StatusOK},
		{"projects operator denied", "/settings/projects", "op-a", http.StatusForbidden},
		{"projects viewer denied", "/settings/projects", "viewer-a", http.StatusForbidden},

		{"connections unauthenticated", "/settings/connections", "", http.StatusFound},
		{"connections admin", "/settings/connections", "admin", http.StatusOK},
		{"connections operator denied", "/settings/connections", "op-a", http.StatusForbidden},
		{"connections viewer denied", "/settings/connections", "viewer-a", http.StatusForbidden},

		{"users unauthenticated", "/settings/users", "", http.StatusFound},
		{"users admin", "/settings/users", "admin", http.StatusOK},
		{"users operator denied", "/settings/users", "op-a", http.StatusForbidden},
		{"users viewer denied", "/settings/users", "viewer-a", http.StatusForbidden},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec := f.get(tt.path, tt.actor)
			if rec.Code != tt.wantStatus {
				t.Errorf("GET %s as %q: status = %d, want %d", tt.path, tt.actor, rec.Code, tt.wantStatus)
			}
			if tt.wantStatus == http.StatusFound {
				if loc := rec.Header().Get("Location"); loc != "/login" {
					t.Errorf("GET %s redirect Location = %q, want /login", tt.path, loc)
				}
			}
		})
	}
}

func extractStatCardValue(body, title string) string {
	marker := ">" + title + "</dt>"
	idx := strings.Index(body, marker)
	if idx == -1 {
		return ""
	}
	rest := body[idx+len(marker):]
	ddStart := strings.Index(rest, "<dd")
	if ddStart == -1 {
		return ""
	}
	rest = rest[ddStart:]
	gt := strings.Index(rest, ">")
	if gt == -1 {
		return ""
	}
	rest = rest[gt+1:]
	ddEnd := strings.Index(rest, "</dd>")
	if ddEnd == -1 {
		return ""
	}
	return strings.TrimSpace(rest[:ddEnd])
}

func TestAccess_WebDashboardInitialHTML(t *testing.T) {
	f := newWebAccessFixture(t)
	defer f.cleanup()

	tests := []struct {
		name       string
		actor      string
		wantLogs   string
		wantErrors string
		wantAlerts string
	}{
		{"admin sees all projects", "admin", "3", "2", "3"},
		{"operator-a sees only project a", "op-a", "1", "1", "1"},
		{"operator-none sees zero counts", "op-none", "0", "0", "0"},
		{"viewer-a sees only project a", "viewer-a", "1", "1", "1"},
		{"viewer-none sees zero counts", "viewer-none", "0", "0", "0"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec := f.get("/dashboard", tt.actor)
			if rec.Code != http.StatusOK {
				t.Fatalf("GET /dashboard status = %d, want %d", rec.Code, http.StatusOK)
			}
			body := rec.Body.String()
			if got := extractStatCardValue(body, "Total Logs"); got != tt.wantLogs {
				t.Errorf("Total Logs = %q, want %q", got, tt.wantLogs)
			}
			if got := extractStatCardValue(body, "Errors"); got != tt.wantErrors {
				t.Errorf("Errors = %q, want %q", got, tt.wantErrors)
			}
			if got := extractStatCardValue(body, "Active Alerts"); got != tt.wantAlerts {
				t.Errorf("Active Alerts = %q, want %q", got, tt.wantAlerts)
			}
		})
	}
}
