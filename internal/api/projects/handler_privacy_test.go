package projects

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/good-yellow-bee/blazelog/internal/models"
	"github.com/good-yellow-bee/blazelog/internal/storage"
)

type stubLogRepo struct {
	storage.LogRepository
	projectCounts map[string]int64
	textCounts    map[string]int64
	deletedProj   []string
	deletedText   []string
	deleteProjErr error // returned after the entries are deleted
}

func (s *stubLogRepo) CountByProject(_ context.Context, projectID string) (int64, error) {
	return s.projectCounts[projectID], nil
}

func (s *stubLogRepo) DeleteByProject(_ context.Context, projectID string) (int64, error) {
	n := s.projectCounts[projectID]
	delete(s.projectCounts, projectID)
	s.deletedProj = append(s.deletedProj, projectID)
	return n, s.deleteProjErr
}

func (s *stubLogRepo) DeleteProject(ctx context.Context, projectID string, deleteRecord func() error) (int64, error) {
	n, err := s.DeleteByProject(ctx, projectID)
	if err != nil {
		return n, err
	}
	return n, deleteRecord()
}

func (s *stubLogRepo) CountByProjectText(_ context.Context, projectID, text string) (int64, error) {
	return s.textCounts[projectID+":"+text], nil
}

func (s *stubLogRepo) DeleteByProjectText(_ context.Context, projectID, text string) (int64, error) {
	key := projectID + ":" + text
	n := s.textCounts[key]
	delete(s.textCounts, key)
	s.deletedText = append(s.deletedText, key)
	return n, s.deleteProjErr
}

type stubLogStorage struct {
	repo *stubLogRepo
}

func (s *stubLogStorage) Open() error                 { return nil }
func (s *stubLogStorage) Close() error                { return nil }
func (s *stubLogStorage) Migrate() error              { return nil }
func (s *stubLogStorage) Ping(context.Context) error  { return nil }
func (s *stubLogStorage) Logs() storage.LogRepository { return s.repo }

func TestDeleteProjectDeletesLogs(t *testing.T) {
	projRepo := &mockProjectRepository{
		projects: []*models.Project{{ID: "proj-1", Name: "shop-a", CreatedAt: time.Now(), UpdatedAt: time.Now()}},
	}
	store := &mockStorage{projectRepo: projRepo}
	logRepo := &stubLogRepo{projectCounts: map[string]int64{"proj-1": 42}}
	h := NewHandlerWithLogStorage(store, &stubLogStorage{repo: logRepo})

	req := httptest.NewRequestWithContext(t.Context(), http.MethodDelete, "/api/v1/projects/proj-1", nil)
	rctx := chi.NewRouteContext()
	rctx.URLParams.Add("id", "proj-1")
	req = req.WithContext(context.WithValue(req.Context(), chi.RouteCtxKey, rctx))

	rr := httptest.NewRecorder()
	h.Delete(rr, req)

	if rr.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want 204", rr.Code)
	}
	if len(logRepo.deletedProj) != 1 || logRepo.deletedProj[0] != "proj-1" {
		t.Errorf("expected DeleteByProject(proj-1), got %v", logRepo.deletedProj)
	}
	if len(projRepo.projects) != 0 {
		t.Errorf("project not deleted from SQLite")
	}
}

func TestProjectLogCountAndErase(t *testing.T) {
	projRepo := &mockProjectRepository{
		projects: []*models.Project{{ID: "proj-1", Name: "shop-a", CreatedAt: time.Now(), UpdatedAt: time.Now()}},
	}
	store := &mockStorage{projectRepo: projRepo}
	logRepo := &stubLogRepo{
		projectCounts: map[string]int64{"proj-1": 15},
		textCounts:    map[string]int64{"proj-1:test-person": 4},
	}
	h := NewHandlerWithLogStorage(store, &stubLogStorage{repo: logRepo})

	// 1. LogCount
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/v1/projects/proj-1/logs/count", nil)
	rctx := chi.NewRouteContext()
	rctx.URLParams.Add("id", "proj-1")
	req = req.WithContext(context.WithValue(req.Context(), chi.RouteCtxKey, rctx))
	rr := httptest.NewRecorder()
	h.LogCount(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("LogCount status = %d, want 200", rr.Code)
	}
	var countResp struct {
		Data LogCountResponse `json:"data"`
	}
	if err := json.NewDecoder(rr.Body).Decode(&countResp); err != nil {
		t.Fatal(err)
	}
	if countResp.Data.Count != 15 {
		t.Errorf("count = %d, want 15", countResp.Data.Count)
	}

	// 2. EraseLogs preview (confirm: false)
	body, _ := json.Marshal(EraseLogsRequest{Text: "test-person", Confirm: false})
	req = httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/v1/projects/proj-1/logs/erase", bytes.NewReader(body))
	rctx = chi.NewRouteContext()
	rctx.URLParams.Add("id", "proj-1")
	req = req.WithContext(context.WithValue(req.Context(), chi.RouteCtxKey, rctx))
	rr = httptest.NewRecorder()
	h.EraseLogs(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("EraseLogs preview status = %d, want 200", rr.Code)
	}
	var eraseResp struct {
		Data EraseLogsResponse `json:"data"`
	}
	if err := json.NewDecoder(rr.Body).Decode(&eraseResp); err != nil {
		t.Fatal(err)
	}
	if eraseResp.Data.Matching != 4 || eraseResp.Data.Deleted != 0 || eraseResp.Data.Confirmed {
		t.Errorf("unexpected preview response: %+v", eraseResp.Data)
	}
	if len(logRepo.deletedText) != 0 {
		t.Errorf("preview should not delete anything")
	}

	// 3. EraseLogs confirm (confirm: true)
	body, _ = json.Marshal(EraseLogsRequest{Text: "test-person", Confirm: true})
	req = httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/v1/projects/proj-1/logs/erase", bytes.NewReader(body))
	rctx = chi.NewRouteContext()
	rctx.URLParams.Add("id", "proj-1")
	req = req.WithContext(context.WithValue(req.Context(), chi.RouteCtxKey, rctx))
	rr = httptest.NewRecorder()
	h.EraseLogs(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("EraseLogs confirm status = %d, want 200", rr.Code)
	}
	if err := json.NewDecoder(rr.Body).Decode(&eraseResp); err != nil {
		t.Fatal(err)
	}
	if eraseResp.Data.Deleted != 4 || !eraseResp.Data.Confirmed {
		t.Errorf("unexpected confirm response: %+v", eraseResp.Data)
	}
}

func TestEraseLogsErrorsAndDeletePreservesProjectOnLogFailure(t *testing.T) {
	projRepo := &mockProjectRepository{
		projects: []*models.Project{{ID: "proj-1", Name: "shop-a", CreatedAt: time.Now(), UpdatedAt: time.Now()}},
	}
	store := &mockStorage{projectRepo: projRepo}

	// Blank text -> 400
	hNoLogs := NewHandlerWithLogStorage(store, nil)
	body, _ := json.Marshal(EraseLogsRequest{Text: "   "})
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/v1/projects/proj-1/logs/erase", bytes.NewReader(body))
	rctx := chi.NewRouteContext()
	rctx.URLParams.Add("id", "proj-1")
	req = req.WithContext(context.WithValue(req.Context(), chi.RouteCtxKey, rctx))
	rr := httptest.NewRecorder()
	hNoLogs.EraseLogs(rr, req)
	if rr.Code != http.StatusBadRequest {
		t.Errorf("blank text status = %d, want 400", rr.Code)
	}

	// Nil logStorage -> 503
	body, _ = json.Marshal(EraseLogsRequest{Text: "person"})
	req = httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/v1/projects/proj-1/logs/erase", bytes.NewReader(body))
	req = req.WithContext(context.WithValue(req.Context(), chi.RouteCtxKey, rctx))
	rr = httptest.NewRecorder()
	hNoLogs.EraseLogs(rr, req)
	if rr.Code != http.StatusServiceUnavailable {
		t.Errorf("nil logStorage status = %d, want 503", rr.Code)
	}

	// DeleteByProject failure preserves project in SQLite
	failLogRepo := &stubLogRepo{deleteProjErr: errors.New("clickhouse down")}
	hFail := NewHandlerWithLogStorage(store, &stubLogStorage{repo: failLogRepo})
	req = httptest.NewRequestWithContext(t.Context(), http.MethodDelete, "/api/v1/projects/proj-1", nil)
	req = req.WithContext(context.WithValue(req.Context(), chi.RouteCtxKey, rctx))
	rr = httptest.NewRecorder()
	hFail.Delete(rr, req)
	if rr.Code != http.StatusInternalServerError {
		t.Errorf("failed log delete status = %d, want 500", rr.Code)
	}
	if len(projRepo.projects) != 1 {
		t.Errorf("project should not be deleted when log deletion fails")
	}
}

func TestFailedDeletionAsksToRepeat(t *testing.T) {
	store := &mockStorage{projectRepo: &mockProjectRepository{projects: []*models.Project{{ID: "proj-1", Name: "shop-a"}}}}
	repo := &stubLogRepo{deleteProjErr: errors.New("clickhouse down")}
	h := NewHandlerWithLogStorage(store, &stubLogStorage{repo: repo})
	for name, handler := range map[string]http.HandlerFunc{"erase": h.EraseLogs, "delete": h.Delete} {
		rctx := chi.NewRouteContext()
		rctx.URLParams.Add("id", "proj-1")
		req := httptest.NewRequestWithContext(context.WithValue(t.Context(), chi.RouteCtxKey, rctx),
			http.MethodPost, "/", strings.NewReader(`{"text":"person","confirm":true}`))
		rr := httptest.NewRecorder()
		handler(rr, req)
		if rr.Code != http.StatusInternalServerError || !strings.Contains(rr.Body.String(), "repeat the request") {
			t.Errorf("%s: %d %s", name, rr.Code, rr.Body)
		}
	}
}

func TestErasureRefusedByAFailingChangeIsUnavailable(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want string
	}{
		{storage.ErrLogsStuck, "server log"},
		{storage.ErrMutationsUnreadable, "system.mutations"},
	} {
		rr := httptest.NewRecorder()
		deleteLogsError(rr, tc.err)
		if rr.Code != http.StatusServiceUnavailable || !strings.Contains(rr.Body.String(), ErrCodeLogStorageUnavailable) || !strings.Contains(rr.Body.String(), tc.want) {
			t.Errorf("%v: %d %s", tc.err, rr.Code, rr.Body)
		}
	}
}

func TestEraseLogsOfADeletedProject(t *testing.T) {
	repo := &stubLogRepo{
		projectCounts: map[string]int64{"gone": 2},
		textCounts:    map[string]int64{"gone:person": 1},
	}
	h := NewHandlerWithLogStorage(&mockStorage{projectRepo: &mockProjectRepository{}}, &stubLogStorage{repo: repo})
	for id, want := range map[string]int{"gone": http.StatusOK, "never-there": http.StatusNotFound} {
		rctx := chi.NewRouteContext()
		rctx.URLParams.Add("id", id)
		req := httptest.NewRequestWithContext(context.WithValue(t.Context(), chi.RouteCtxKey, rctx),
			http.MethodPost, "/", strings.NewReader(`{"text":"person","confirm":true}`))
		rr := httptest.NewRecorder()
		h.EraseLogs(rr, req)
		if rr.Code != want {
			t.Errorf("%s: %d %s", id, rr.Code, rr.Body)
		}
	}
	if len(repo.deletedText) != 1 || repo.deletedText[0] != "gone:person" {
		t.Errorf("erased %v", repo.deletedText)
	}
}

type awayLogRepo struct{ storage.LogRepository }

func (awayLogRepo) CountByProject(context.Context, string) (int64, error) {
	return 0, errors.New("connection refused")
}

type awayLogStorage struct {
	storage.LogStorage
	pingErr error
}

func (s awayLogStorage) Ping(context.Context) error  { return s.pingErr }
func (s awayLogStorage) Logs() storage.LogRepository { return awayLogRepo{} }

func TestLogCountWithoutANumberIsAnError(t *testing.T) {
	store := &mockStorage{projectRepo: &mockProjectRepository{
		projects: []*models.Project{{ID: "proj-1", Name: "shop-a"}},
	}}
	for name, tt := range map[string]struct {
		logs   storage.LogStorage
		status int
		code   string
	}{
		"no log storage": {nil, http.StatusServiceUnavailable, ErrCodeLogStorageNotConfigured},
		"storage down":   {awayLogStorage{pingErr: errors.New("connection refused")}, http.StatusServiceUnavailable, ErrCodeLogStorageUnavailable},
		"failed query":   {awayLogStorage{}, http.StatusInternalServerError, errCodeInternalError},
	} {
		t.Run(name, func(t *testing.T) {
			rctx := chi.NewRouteContext()
			rctx.URLParams.Add("id", "proj-1")
			req := httptest.NewRequestWithContext(context.WithValue(t.Context(), chi.RouteCtxKey, rctx),
				http.MethodGet, "/api/v1/projects/proj-1/logs/count", nil)
			rr := httptest.NewRecorder()
			NewHandlerWithLogStorage(store, tt.logs).LogCount(rr, req)

			var body errorResponse
			if err := json.NewDecoder(rr.Body).Decode(&body); err != nil {
				t.Fatal(err)
			}
			if rr.Code != tt.status || body.Error.Code != tt.code {
				t.Errorf("status = %d, code = %q, want %d %q", rr.Code, body.Error.Code, tt.status, tt.code)
			}
		})
	}
}

func TestDeleteProjectRetryAfterRecordError(t *testing.T) {
	projects := &mockProjectRepository{
		projects:    []*models.Project{{ID: "proj-1", Name: "shop-a"}},
		deleteError: errors.New("record unavailable"),
	}
	logs := &stubLogRepo{projectCounts: map[string]int64{"proj-1": 1}}
	h := NewHandlerWithLogStorage(&mockStorage{projectRepo: projects}, &stubLogStorage{repo: logs})
	route := chi.NewRouteContext()
	route.URLParams.Add("id", "proj-1")
	req := httptest.NewRequestWithContext(context.WithValue(t.Context(), chi.RouteCtxKey, route), http.MethodDelete, "/", nil)
	rr := httptest.NewRecorder()
	h.Delete(rr, req)
	if rr.Code != http.StatusInternalServerError || !strings.Contains(rr.Body.String(), "internal server error") {
		t.Fatalf("record error: %d %s", rr.Code, rr.Body)
	}
	if len(projects.projects) != 1 || logs.projectCounts["proj-1"] != 0 {
		t.Fatal("expected only the project record to remain")
	}
	projects.deleteError = nil
	rr = httptest.NewRecorder()
	h.Delete(rr, req)
	if rr.Code != http.StatusNoContent || len(projects.projects) != 0 {
		t.Fatalf("retry: %d, %d projects left", rr.Code, len(projects.projects))
	}
}
