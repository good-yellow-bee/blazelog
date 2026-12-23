package projects

import (
	"bytes"
	"context"
	"fmt"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/good-yellow-bee/blazelog/internal/models"
	"github.com/good-yellow-bee/blazelog/internal/storage"
)

type failingCountRepo struct {
	stubLogRepo
	err error
}

func (r *failingCountRepo) CountByProject(context.Context, string) (int64, error) { return 0, r.err }

type failingCountStorage struct {
	stubLogStorage
	repo *failingCountRepo
}

func (s *failingCountStorage) Logs() storage.LogRepository { return s.repo }

func countWith(ctx context.Context, err error) *httptest.ResponseRecorder {
	store := &mockStorage{projectRepo: &mockProjectRepository{projects: []*models.Project{{ID: "proj-1", Name: "shop-a"}}}}
	h := NewHandlerWithLogStorage(store, &failingCountStorage{repo: &failingCountRepo{err: err}})
	rctx := chi.NewRouteContext()
	rctx.URLParams.Add("id", "proj-1")
	req := httptest.NewRequestWithContext(context.WithValue(ctx, chi.RouteCtxKey, rctx), http.MethodGet, "/api/v1/projects/proj-1/logs/count", nil)
	rr := httptest.NewRecorder()
	h.LogCount(rr, req)
	return rr
}

func TestLogCountTooSlow(t *testing.T) {
	rr := countWith(t.Context(), fmt.Errorf("count: %w", context.DeadlineExceeded))
	if rr.Code != http.StatusGatewayTimeout || !bytes.Contains(rr.Body.Bytes(), []byte("took too long")) {
		t.Errorf("status = %d, body = %s", rr.Code, rr.Body)
	}
}

func TestLogCountClientLeft(t *testing.T) {
	var logged bytes.Buffer
	log.SetOutput(&logged)
	defer log.SetOutput(os.Stderr)

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	countWith(ctx, context.Canceled)
	if logged.Len() > 0 {
		t.Errorf("logged: %s", &logged)
	}
}

func TestDeletionRefusedWhileIndexBuilds(t *testing.T) {
	rr := httptest.NewRecorder()
	deleteLogsError(rr, 0, fmt.Errorf("delete: %w", storage.ErrIndexBuilding))
	if rr.Code != http.StatusServiceUnavailable || !bytes.Contains(rr.Body.Bytes(), []byte("try again later")) {
		t.Errorf("status = %d, body = %s", rr.Code, rr.Body)
	}
}
