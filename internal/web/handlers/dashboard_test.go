package handlers

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/good-yellow-bee/blazelog/internal/features"
	"github.com/good-yellow-bee/blazelog/internal/models"
	"github.com/good-yellow-bee/blazelog/internal/storage"
	"github.com/good-yellow-bee/blazelog/internal/web/session"
)

// mockLogStorage implements storage.LogStorage for testing
type mockLogStorage struct {
	errorRates      *storage.ErrorRateResult
	topSources      []*storage.SourceCount
	volume          []*storage.VolumePoint
	httpStats       *storage.HTTPStatsResult
	httpStatsFilter *storage.AggregationFilter
}

func (m *mockLogStorage) Open() error                         { return nil }
func (m *mockLogStorage) Close() error                        { return nil }
func (m *mockLogStorage) Migrate() error                      { return nil }
func (m *mockLogStorage) Ping(ctx context.Context) error      { return nil }
func (m *mockLogStorage) Logs() storage.LogRepository         { return &mockLogRepo{mock: m} }

type mockLogRepo struct {
	mock *mockLogStorage
}

func (r *mockLogRepo) InsertBatch(ctx context.Context, entries []*storage.LogRecord) error {
	return nil
}

func (r *mockLogRepo) Query(ctx context.Context, filter *storage.LogFilter) (*storage.LogQueryResult, error) {
	return &storage.LogQueryResult{}, nil
}

func (r *mockLogRepo) Count(ctx context.Context, filter *storage.LogFilter) (int64, error) {
	return 0, nil
}

func (r *mockLogRepo) DeleteBefore(ctx context.Context, before time.Time) (int64, error) {
	return 0, nil
}

func (r *mockLogRepo) GetErrorRates(ctx context.Context, filter *storage.AggregationFilter) (*storage.ErrorRateResult, error) {
	if r.mock.errorRates != nil {
		return r.mock.errorRates, nil
	}
	return &storage.ErrorRateResult{}, nil
}

func (r *mockLogRepo) GetTopSources(ctx context.Context, filter *storage.AggregationFilter, limit int) ([]*storage.SourceCount, error) {
	return r.mock.topSources, nil
}

func (r *mockLogRepo) GetLogVolume(ctx context.Context, filter *storage.AggregationFilter, interval string) ([]*storage.VolumePoint, error) {
	return r.mock.volume, nil
}

func (r *mockLogRepo) GetHTTPStats(ctx context.Context, filter *storage.AggregationFilter) (*storage.HTTPStatsResult, error) {
	r.mock.httpStatsFilter = filter
	return r.mock.httpStats, nil
}

func (r *mockLogRepo) GetByID(ctx context.Context, id string) (*storage.LogRecord, error) {
	return nil, nil
}

func (r *mockLogRepo) GetContext(ctx context.Context, filter *storage.ContextFilter) (*storage.ContextResult, error) {
	return &storage.ContextResult{}, nil
}

func (r *mockLogRepo) CountByProject(ctx context.Context, projectID string) (int64, error) {
	return 0, nil
}

func (r *mockLogRepo) DeleteByProject(ctx context.Context, projectID string) (int64, error) {
	return 0, nil
}

func (r *mockLogRepo) DeleteProject(ctx context.Context, projectID string, deleteRecord func() error) (int64, error) {
	return 0, deleteRecord()
}

func (r *mockLogRepo) CountByProjectText(ctx context.Context, projectID, text string) (int64, error) {
	return 0, nil
}

func (r *mockLogRepo) DeleteByProjectText(ctx context.Context, projectID, text string) (int64, error) {
	return 0, nil
}

func TestHandler_HasLogStorage(t *testing.T) {
	// Test that handler can be created with nil logStorage
	h := NewHandler(nil, nil, nil, "csrf")
	if h == nil {
		t.Fatal("expected non-nil handler")
	}
}

func TestHandler_WithLogStorage(t *testing.T) {
	mock := &mockLogStorage{
		errorRates: &storage.ErrorRateResult{
			TotalLogs:    1000,
			ErrorCount:   50,
			WarningCount: 100,
			ErrorRate:    0.05,
		},
	}
	h := NewHandler(nil, mock, nil, "csrf")
	if h == nil {
		t.Fatal("expected non-nil handler")
	}
}

func TestGetDashboardStats_RequiresSession(t *testing.T) {
	h := NewHandler(nil, nil, nil, "csrf")
	req := httptest.NewRequest("GET", "/dashboard/stats", nil)
	rec := httptest.NewRecorder()
	h.GetDashboardStats(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Errorf("status = %d, want %d", rec.Code, http.StatusUnauthorized)
	}
}

func TestGetDashboardStats_WithSession(t *testing.T) {
	mock := &mockLogStorage{
		errorRates: &storage.ErrorRateResult{
			TotalLogs:    1000,
			ErrorCount:   50,
			WarningCount: 100,
			ErrorRate:    0.05,
		},
	}
	h := NewHandler(nil, mock, nil, "csrf")

	req := httptest.NewRequest("GET", "/dashboard/stats?range=24h", nil)
	sess := &session.Session{Username: "test", Role: "admin"}
	ctx := context.WithValue(req.Context(), SessionContextKey, sess)
	req = req.WithContext(ctx)

	rec := httptest.NewRecorder()
	h.GetDashboardStats(rec, req)

	if rec.Code != http.StatusOK {
		t.Errorf("status = %d, want %d", rec.Code, http.StatusOK)
	}
	if ct := rec.Header().Get("Content-Type"); ct != "application/json" {
		t.Errorf("content-type = %s, want application/json", ct)
	}
}

func TestParseTimeRange(t *testing.T) {
	tests := []struct {
		input       string
		wantDur     time.Duration
		wantInterval string
	}{
		{"15m", 15 * time.Minute, "minute"},
		{"1h", time.Hour, "minute"},
		{"6h", 6 * time.Hour, "hour"},
		{"24h", 24 * time.Hour, "hour"},
		{"7d", 7 * 24 * time.Hour, "day"},
		{"30d", 30 * 24 * time.Hour, "day"},
		{"invalid", 24 * time.Hour, "hour"}, // default
		{"", 24 * time.Hour, "hour"},        // empty default
	}

	for _, tt := range tests {
		t.Run(tt.input, func(t *testing.T) {
			start, end, interval := parseTimeRange(tt.input)
			gotDur := end.Sub(start)

			// Allow 2 second tolerance for timing
			if gotDur < tt.wantDur-2*time.Second || gotDur > tt.wantDur+2*time.Second {
				t.Errorf("duration = %v, want %v", gotDur, tt.wantDur)
			}
			if interval != tt.wantInterval {
				t.Errorf("interval = %s, want %s", interval, tt.wantInterval)
			}
		})
	}
}

type spyAlertStorage struct {
	storage.Storage
	alerts *spyAlertRepo
}

func (s *spyAlertStorage) Alerts() storage.AlertRepository { return s.alerts }

type spyAlertRepo struct {
	storage.AlertRepository
	calls int
}

func (r *spyAlertRepo) ListEnabled(ctx context.Context) ([]*models.AlertRule, error) {
	r.calls++
	return []*models.AlertRule{{ID: "a1", ProjectID: "p1", Enabled: true}}, nil
}

func (r *spyAlertRepo) ListByProject(ctx context.Context, projectID string) ([]*models.AlertRule, error) {
	r.calls++
	return []*models.AlertRule{{ID: "a1", ProjectID: projectID, Enabled: true}}, nil
}

func TestDashboard_SkipsAlertsWhenFeatureDisabled(t *testing.T) {
	prev := features.Alerts
	features.Alerts = false
	t.Cleanup(func() { features.Alerts = prev })

	alertRepo := &spyAlertRepo{}
	store := &spyAlertStorage{alerts: alertRepo}
	logStore := &mockLogStorage{
		errorRates: &storage.ErrorRateResult{TotalLogs: 10},
	}
	h := NewHandler(store, logStore, nil, "csrf")
	sess := &session.Session{UserID: "u1", Username: "admin", Role: "admin"}

	// Initial page render should not query alerts when disabled.
	pageReq := httptest.NewRequestWithContext(context.WithValue(context.Background(), SessionContextKey, sess), "GET", "/dashboard", nil)
	pageRec := httptest.NewRecorder()
	h.ShowDashboard(pageRec, pageReq)
	if pageRec.Code != http.StatusOK {
		t.Fatalf("ShowDashboard status = %d, want %d", pageRec.Code, http.StatusOK)
	}
	if alertRepo.calls != 0 {
		t.Errorf("ShowDashboard made %d alert queries when alerts feature is disabled, want 0", alertRepo.calls)
	}

	// Stats JSON endpoint should not query alerts and should return active_alerts=0.
	statsReq := httptest.NewRequestWithContext(context.WithValue(context.Background(), SessionContextKey, sess), "GET", "/dashboard/stats?range=24h", nil)
	statsRec := httptest.NewRecorder()
	h.GetDashboardStats(statsRec, statsReq)
	if statsRec.Code != http.StatusOK {
		t.Fatalf("GetDashboardStats status = %d, want %d", statsRec.Code, http.StatusOK)
	}
	if alertRepo.calls != 0 {
		t.Errorf("GetDashboardStats made %d alert queries when alerts feature is disabled, want 0", alertRepo.calls)
	}

	var resp DashboardStatsResponse
	if err := json.Unmarshal(statsRec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("unmarshal response: %v", err)
	}
	if resp.ActiveAlerts != 0 {
		t.Errorf("active_alerts = %d, want 0", resp.ActiveAlerts)
	}
}

func TestGetDashboardStats_DailyVolumeIncludesDatesAndEmptyDays(t *testing.T) {
	day1 := time.Date(2026, 3, 28, 0, 0, 0, 0, time.UTC)
	day3 := time.Date(2026, 3, 30, 0, 0, 0, 0, time.UTC)
	logStore := &mockLogStorage{
		volume: []*storage.VolumePoint{
			{Timestamp: day1, TotalCount: 12, ErrorCount: 2},
			{Timestamp: day3, TotalCount: 5, ErrorCount: 1},
		},
	}
	h := NewHandler(nil, logStore, nil, "csrf")
	sess := &session.Session{UserID: "u1", Username: "admin", Role: "admin"}

	req := httptest.NewRequestWithContext(context.WithValue(context.Background(), SessionContextKey, sess), "GET", "/dashboard/stats?range=7d", nil)
	rec := httptest.NewRecorder()
	h.GetDashboardStats(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusOK)
	}

	var resp DashboardStatsResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("unmarshal response: %v", err)
	}
	if resp.Interval != "day" {
		t.Errorf("interval = %q, want %q", resp.Interval, "day")
	}
	if len(resp.Volume) != 3 {
		t.Fatalf("len(volume) = %d, want 3 (including empty day); got %+v", len(resp.Volume), resp.Volume)
	}
	want := []VolumeData{
		{Timestamp: "2026-03-28T00:00:00Z", TotalCount: 12, ErrorCount: 2},
		{Timestamp: "2026-03-29T00:00:00Z", TotalCount: 0, ErrorCount: 0},
		{Timestamp: "2026-03-30T00:00:00Z", TotalCount: 5, ErrorCount: 1},
	}
	for i, w := range want {
		if resp.Volume[i] != w {
			t.Errorf("volume[%d] = %+v, want %+v", i, resp.Volume[i], w)
		}
	}
}

func TestGetDashboardStats_SkipsTopURIs(t *testing.T) {
	logStore := &mockLogStorage{
		httpStats: &storage.HTTPStatsResult{
			Total2xx: 100,
			Total3xx: 10,
			Total4xx: 5,
			Total5xx: 2,
		},
	}
	h := NewHandler(nil, logStore, nil, "csrf")
	sess := &session.Session{UserID: "u1", Username: "admin", Role: "admin"}

	req := httptest.NewRequestWithContext(context.WithValue(context.Background(), SessionContextKey, sess), "GET", "/dashboard/stats?range=24h", nil)
	rec := httptest.NewRecorder()
	h.GetDashboardStats(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusOK)
	}
	if logStore.httpStatsFilter == nil {
		t.Fatal("expected GetHTTPStats to be called")
	}
	if !logStore.httpStatsFilter.SkipTopURIs {
		t.Errorf("SkipTopURIs = false, want true")
	}

	var resp DashboardStatsResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("unmarshal response: %v", err)
	}
	if resp.HTTPStats == nil || resp.HTTPStats.Total2xx != 100 || resp.HTTPStats.Total5xx != 2 {
		t.Errorf("http_stats = %+v, want 2xx=100 5xx=2", resp.HTTPStats)
	}
}
