package handlers

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"log"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/good-yellow-bee/blazelog/internal/models"
	"github.com/good-yellow-bee/blazelog/internal/storage"
	"github.com/good-yellow-bee/blazelog/internal/web/session"
)

var errStorage = errors.New("storage broke")

// brokenLogStorage fails every read; it answers pings unless it is down.
type brokenLogStorage struct {
	mockLogStorage
	down   bool
	filter *storage.LogFilter // of the last query
	err    error              // of queries, errStorage if unset
}

func (s *brokenLogStorage) Ping(context.Context) error {
	if s.down {
		return errStorage
	}
	return nil
}

func (s *brokenLogStorage) Logs() storage.LogRepository { return &brokenLogRepo{store: s} }

type brokenLogRepo struct {
	mockLogRepo
	store *brokenLogStorage
}

func (r *brokenLogRepo) Query(_ context.Context, filter *storage.LogFilter) (*storage.LogQueryResult, error) {
	copied := *filter
	r.store.filter = &copied
	return nil, cmp.Or(r.store.err, errStorage)
}

func (r *brokenLogRepo) GetErrorRates(context.Context, *storage.AggregationFilter) (*storage.ErrorRateResult, error) {
	return nil, errStorage
}

// brokenStorage cannot tell which projects an account has.
type brokenStorage struct{ storage.Storage }

func (brokenStorage) Projects() storage.ProjectRepository { return brokenProjects{} }

type brokenProjects struct{ storage.ProjectRepository }

func (brokenProjects) GetProjectsForUser(context.Context, string) ([]*models.Project, error) {
	return nil, errStorage
}

func signedIn(ctx context.Context, target string) *http.Request {
	ctx = context.WithValue(ctx, SessionContextKey, &session.Session{Username: "test", Role: "viewer"})
	return httptest.NewRequestWithContext(ctx, http.MethodGet, target, nil)
}

func capturedLog(t *testing.T) *bytes.Buffer {
	var logged bytes.Buffer
	log.SetOutput(&logged)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	return &logged
}

func TestDashboardStatsWithoutLogStorage(t *testing.T) {
	rec := httptest.NewRecorder()
	NewHandler(nil, nil, nil, "csrf").GetDashboardStats(rec, signedIn(t.Context(), "/dashboard/stats"))
	if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), logStorageNotSetUp) {
		t.Errorf("status = %d, body = %s", rec.Code, rec.Body)
	}
}

func TestDashboardShowsNoCountsItDoesNotKnow(t *testing.T) {
	for name, logs := range map[string]storage.LogStorage{"missing": nil, "failing": &brokenLogStorage{}} {
		rec := httptest.NewRecorder()
		NewHandler(nil, logs, nil, "csrf").ShowDashboard(rec, signedIn(t.Context(), "/dashboard"))
		if n := strings.Count(rec.Body.String(), ">–</dd>"); n != 3 {
			t.Errorf("%s log storage: %d of 3 counts are a dash", name, n)
		}
	}
}

func TestStreamWithoutLogStorageSaysSo(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	rec := httptest.NewRecorder()
	NewHandler(nil, nil, nil, "csrf").StreamLogs(rec, signedIn(ctx, "/logs/stream"))
	if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), logStorageNotSetUp) {
		t.Errorf("status = %d, body = %s", rec.Code, rec.Body)
	}
}

func TestStreamUsesSearchModeAndSaysStorageIsDown(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	logs := &brokenLogStorage{down: true}
	rec := httptest.NewRecorder()
	serveStream(t, logs, rec, signedIn(ctx, "/logs/stream?q=a.b&search_mode=substring"))
	if !strings.Contains(rec.Body.String(), "event: close") || !strings.Contains(rec.Body.String(), logStorageUnreachable) {
		t.Errorf("body = %q", rec.Body)
	}
	if logs.filter == nil || logs.filter.SearchMode != storage.SearchModeSubstring {
		t.Errorf("filter = %+v, want substring mode", logs.filter)
	}
}

func TestProjectAccessFailureIsLogged(t *testing.T) {
	h := NewHandler(brokenStorage{}, nil, nil, "csrf")
	for target, handle := range map[string]http.HandlerFunc{
		"/dashboard":                              h.ShowDashboard,
		"/dashboard/stats":                        h.GetDashboardStats,
		"/logs/data?start=2024-01-01T00:00:00Z":   h.GetLogsData,
		"/logs/export?start=2024-01-01T00:00:00Z": h.ExportLogs,
		"/logs/projects":                          h.GetProjects,
		"/logs/stream?start=2024-01-01T00:00:00Z": h.StreamLogs,
	} {
		logged := capturedLog(t)
		rec := httptest.NewRecorder()
		handle(rec, signedIn(t.Context(), target))
		if rec.Code != http.StatusInternalServerError || !strings.Contains(logged.String(), errStorage.Error()) {
			t.Errorf("%s: status = %d, log = %q", target, rec.Code, logged)
		}
	}
}

func TestQueryErrorAfterTheClientLeftIsNotLogged(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	logged := capturedLog(t)
	h := NewHandler(nil, &brokenLogStorage{down: true}, nil, "csrf")
	h.queryError(ctx, httptest.NewRecorder(), context.Canceled)
	if logged.Len() > 0 {
		t.Errorf("logged: %s", logged)
	}
}

func TestStreamAppliesFilterExpression(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	logs := &brokenLogStorage{down: true}
	h := NewHandler(nil, logs, nil, "csrf")
	serveStream(t, h.logStorage, httptest.NewRecorder(), signedIn(ctx, "/logs/stream?level=info&q=x&filter="+url.QueryEscape(`level == "error"`)))
	if f := logs.filter; f == nil || f.FilterSQL == "" || f.Level != "" || f.MessageContains != "" {
		t.Errorf("filter = %+v, want only the expression", f)
	}

	rec := httptest.NewRecorder()
	serveStream(t, h.logStorage, rec, signedIn(ctx, "/logs/stream?filter=nonsense"))
	if rec.Code != http.StatusBadRequest {
		t.Errorf("status = %d, body = %q", rec.Code, rec.Body)
	}
}

func TestStreamStopsOnAFilterStorageRefuses(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	rec := httptest.NewRecorder()
	h := NewHandler(nil, &brokenLogStorage{err: storage.ErrFilter}, nil, "csrf")
	serveStream(t, h.logStorage, rec, signedIn(ctx, "/logs/stream?filter="+url.QueryEscape(`level == "error"`)))
	if ctx.Err() != nil || !strings.Contains(rec.Body.String(), "event: close") {
		t.Errorf("body = %q", rec.Body)
	}
}

func TestLargePagesWaitForAPlace(t *testing.T) {
	for range 2 {
		hold, err := storage.HoldPage(t.Context(), 1000)
		if err != nil {
			t.Fatal(err)
		}
		defer hold.Release()
	}
	logs := &brokenLogStorage{}
	h := NewHandler(nil, logs, nil, "csrf")
	for target, handle := range map[string]http.HandlerFunc{
		"/logs/data?per_page=1000&start=2024-01-01T00:00:00Z": h.GetLogsData,
		"/logs/export?start=2024-01-01T00:00:00Z":             h.ExportLogs,
	} {
		ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
		rec := httptest.NewRecorder()
		handle(rec, signedIn(ctx, target))
		cancel()
		if rec.Code != http.StatusGatewayTimeout || logs.filter != nil {
			t.Errorf("%s: status = %d, filter = %+v, want 504 and no query", target, rec.Code, logs.filter)
		}
	}
}
