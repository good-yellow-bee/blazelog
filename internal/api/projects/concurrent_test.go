package projects

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/good-yellow-bee/blazelog/internal/models"
	"github.com/good-yellow-bee/blazelog/internal/storage"
)

// hookedStorage runs hook once, right after the handler has read a project.
type hookedStorage struct {
	storage.Storage
	hook func()
}

func (s *hookedStorage) Projects() storage.ProjectRepository {
	return &hookedProjects{ProjectRepository: s.Storage.Projects(), s: s}
}

type hookedProjects struct {
	storage.ProjectRepository
	s *hookedStorage
}

func (r *hookedProjects) GetByID(ctx context.Context, id string) (*models.Project, error) {
	project, err := r.ProjectRepository.GetByID(ctx, id)
	if hook := r.s.hook; hook != nil {
		r.s.hook = nil
		hook()
	}
	return project, err
}

func storeWithProject(t *testing.T) (*storage.SQLiteStorage, *models.Project) {
	t.Helper()
	store := storage.NewSQLiteStorage(filepath.Join(t.TempDir(), "p.db"),
		[]byte("test-master-key-32-bytes-long!!"), []byte("test-db-key-32-bytes-long!!!!!"))
	if err := store.Open(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	if err := store.Migrate(); err != nil {
		t.Fatal(err)
	}
	project := models.NewProject("first", "old")
	project.ID = "p1"
	if err := store.Projects().Create(context.Background(), project); err != nil {
		t.Fatal(err)
	}
	return store, project
}

func putProject(store storage.Storage, body string) *httptest.ResponseRecorder {
	rctx := chi.NewRouteContext()
	rctx.URLParams.Add("id", "p1")
	req := httptest.NewRequestWithContext(context.WithValue(context.Background(), chi.RouteCtxKey, rctx),
		http.MethodPut, "/api/v1/projects/p1", strings.NewReader(body))
	rec := httptest.NewRecorder()
	NewHandler(store).Update(rec, req)
	return rec
}

// secondReadFails lets the handler read a project once.
type secondReadFails struct {
	storage.Storage
	reads int
}

func (s *secondReadFails) Projects() storage.ProjectRepository {
	return &countedReads{ProjectRepository: s.Storage.Projects(), s: s}
}

type countedReads struct {
	storage.ProjectRepository
	s *secondReadFails
}

func (r *countedReads) GetByID(ctx context.Context, id string) (*models.Project, error) {
	if r.s.reads++; r.s.reads > 1 {
		return nil, errors.New("database is locked")
	}
	return r.ProjectRepository.GetByID(ctx, id)
}

func TestUpdate_SavedChangeIsNotAnError(t *testing.T) {
	store, _ := storeWithProject(t)
	rec := putProject(&secondReadFails{Storage: store}, `{"name":"renamed"}`)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"name":"renamed"`) {
		t.Errorf("status %d, body %s", rec.Code, rec.Body.String())
	}
}

func TestUpdate_ProjectDeletedMeanwhileIsNotFound(t *testing.T) {
	store, _ := storeWithProject(t)
	hooked := &hookedStorage{Storage: store, hook: func() {
		if err := store.Projects().Delete(context.Background(), "p1"); err != nil {
			t.Fatal(err)
		}
	}}
	if rec := putProject(hooked, `{"name":"renamed"}`); rec.Code != http.StatusNotFound {
		t.Errorf("status %d, body %s", rec.Code, rec.Body.String())
	}
}

func TestUpdate_KeepsAConcurrentChangeOfTheOtherField(t *testing.T) {
	tests := []struct{ name, body, otherName, otherDescription, wantName, wantDescription string }{
		{"rename", `{"name":"renamed"}`, "first", "their text", "renamed", "their text"},
		{"describe", `{"description":"my text"}`, "theirs", "old", "theirs", "my text"},
		{"clear the description", `{"description":""}`, "theirs", "old", "theirs", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			store, project := storeWithProject(t)
			ctx := context.Background()
			hooked := &hookedStorage{Storage: store}
			hooked.hook = func() {
				other := *project
				other.Name, other.Description = tt.otherName, tt.otherDescription
				if err := store.Projects().Update(ctx, &other); err != nil {
					t.Fatal(err)
				}
			}

			rec := putProject(hooked, tt.body)

			got, err := store.Projects().GetByID(ctx, "p1")
			if err != nil {
				t.Fatal(err)
			}
			if rec.Code != http.StatusOK || got.Name != tt.wantName || got.Description != tt.wantDescription {
				t.Errorf("status %d, name %q, description %q; want 200, %q, %q",
					rec.Code, got.Name, got.Description, tt.wantName, tt.wantDescription)
			}
			if body := rec.Body.String(); !strings.Contains(body, `"name":"`+tt.wantName+`"`) ||
				(tt.wantDescription != "" && !strings.Contains(body, tt.wantDescription)) {
				t.Errorf("answer = %s", body)
			}
		})
	}
}
