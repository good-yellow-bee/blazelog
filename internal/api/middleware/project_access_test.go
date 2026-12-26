package middleware

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/good-yellow-bee/blazelog/internal/models"
	"github.com/good-yellow-bee/blazelog/internal/storage"
)

type mockProjectRepo struct {
	projectsByUser map[string][]*models.Project
	err            error
}

func (m *mockProjectRepo) Create(ctx context.Context, project *models.Project) error { return nil }
func (m *mockProjectRepo) GetByID(ctx context.Context, id string) (*models.Project, error) {
	return nil, nil
}
func (m *mockProjectRepo) GetByName(ctx context.Context, name string) (*models.Project, error) {
	return nil, nil
}
func (m *mockProjectRepo) UpdateFields(context.Context, string, string, *string, time.Time) (*models.Project, error) {
	return nil, nil
}

func (m *mockProjectRepo) Update(ctx context.Context, project *models.Project) error { return nil }
func (m *mockProjectRepo) Delete(ctx context.Context, id string) error               { return nil }
func (m *mockProjectRepo) List(ctx context.Context) ([]*models.Project, error)       { return nil, nil }
func (m *mockProjectRepo) AddUser(ctx context.Context, projectID, userID string, role models.Role) error {
	return nil
}
func (m *mockProjectRepo) RemoveUser(ctx context.Context, projectID, userID string) error {
	return nil
}
func (m *mockProjectRepo) GetUsers(ctx context.Context, projectID string) ([]*models.User, error) {
	return nil, nil
}
func (m *mockProjectRepo) GetProjectMembers(ctx context.Context, projectID string) ([]*models.ProjectMember, error) {
	return nil, nil
}
func (m *mockProjectRepo) GetProjectsForUser(ctx context.Context, userID string) ([]*models.Project, error) {
	if m.err != nil {
		return nil, m.err
	}
	return m.projectsByUser[userID], nil
}

type mockAccessStorage struct {
	projects *mockProjectRepo
}

func (m *mockAccessStorage) Open() error                                  { return nil }
func (m *mockAccessStorage) Close() error                                 { return nil }
func (m *mockAccessStorage) Migrate() error                               { return nil }
func (m *mockAccessStorage) EnsureAdminUser() error                       { return nil }
func (m *mockAccessStorage) Users() storage.UserRepository                { return nil }
func (m *mockAccessStorage) Projects() storage.ProjectRepository          { return m.projects }
func (m *mockAccessStorage) Alerts() storage.AlertRepository              { return nil }
func (m *mockAccessStorage) Connections() storage.ConnectionRepository    { return nil }
func (m *mockAccessStorage) Tokens() storage.TokenRepository              { return nil }
func (m *mockAccessStorage) AlertHistory() storage.AlertHistoryRepository { return nil }
func (m *mockAccessStorage) Agents() storage.AgentRepository              { return nil }

func TestGetProjectAccess(t *testing.T) {
	projA := &models.Project{ID: "proj-a", Name: "Project A"}
	projB := &models.Project{ID: "proj-b", Name: "Project B"}

	store := &mockAccessStorage{
		projects: &mockProjectRepo{
			projectsByUser: map[string][]*models.Project{
				"op-a":     {projA},
				"op-ab":    {projA, projB},
				"viewer-a": {projA},
			},
		},
	}

	tests := []struct {
		name            string
		userID          string
		role            models.Role
		wantAllProjects bool
		wantProjectIDs  []string
		wantUnassigned  bool
		wantLegacyMode  bool
	}{
		{
			name:            "admin sees all projects and unassigned",
			userID:          "admin-1",
			role:            models.RoleAdmin,
			wantAllProjects: true,
			wantUnassigned:  true,
		},
		{
			name:            "operator with single project sees only assigned project",
			userID:          "op-a",
			role:            models.RoleOperator,
			wantAllProjects: false,
			wantProjectIDs:  []string{"proj-a"},
			wantUnassigned:  false,
		},
		{
			name:            "operator with multiple projects sees only assigned projects",
			userID:          "op-ab",
			role:            models.RoleOperator,
			wantAllProjects: false,
			wantProjectIDs:  []string{"proj-a", "proj-b"},
			wantUnassigned:  false,
		},
		{
			name:            "operator with no assigned projects sees nothing",
			userID:          "op-none",
			role:            models.RoleOperator,
			wantAllProjects: false,
			wantProjectIDs:  []string{},
			wantUnassigned:  false,
		},
		{
			name:            "viewer with assigned project sees only assigned project",
			userID:          "viewer-a",
			role:            models.RoleViewer,
			wantAllProjects: false,
			wantProjectIDs:  []string{"proj-a"},
			wantUnassigned:  false,
		},
		{
			name:            "viewer with no assigned projects sees nothing",
			userID:          "viewer-none",
			role:            models.RoleViewer,
			wantAllProjects: false,
			wantProjectIDs:  []string{},
			wantUnassigned:  false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := GetProjectAccess(context.Background(), tt.userID, tt.role, store)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got.AllProjects != tt.wantAllProjects {
				t.Errorf("AllProjects = %v, want %v", got.AllProjects, tt.wantAllProjects)
			}
			if !reflect.DeepEqual(got.ProjectIDs, tt.wantProjectIDs) {
				t.Errorf("ProjectIDs = %v, want %v", got.ProjectIDs, tt.wantProjectIDs)
			}
			if got.IncludeUnassigned != tt.wantUnassigned {
				t.Errorf("IncludeUnassigned = %v, want %v", got.IncludeUnassigned, tt.wantUnassigned)
			}
			if got.LegacyMode != tt.wantLegacyMode {
				t.Errorf("LegacyMode = %v, want %v", got.LegacyMode, tt.wantLegacyMode)
			}
		})
	}
}

func TestGetProjectAccess_StorageError(t *testing.T) {
	wantErr := errors.New("database unavailable")
	store := &mockAccessStorage{
		projects: &mockProjectRepo{err: wantErr},
	}

	_, err := GetProjectAccess(context.Background(), "viewer-a", models.RoleViewer, store)
	if !errors.Is(err, wantErr) {
		t.Fatalf("error = %v, want %v", err, wantErr)
	}
}

func TestProjectAccess_CanAccessProject(t *testing.T) {
	tests := []struct {
		name      string
		access    ProjectAccess
		projectID string
		want      bool
	}{
		{
			name:      "all projects allows specific project",
			access:    ProjectAccess{AllProjects: true, IncludeUnassigned: true},
			projectID: "proj-b",
			want:      true,
		},
		{
			name:      "all projects allows unassigned",
			access:    ProjectAccess{AllProjects: true, IncludeUnassigned: false},
			projectID: "",
			want:      true,
		},
		{
			name:      "assigned project allowed",
			access:    ProjectAccess{ProjectIDs: []string{"proj-a"}, IncludeUnassigned: false},
			projectID: "proj-a",
			want:      true,
		},
		{
			name:      "unassigned project denied when not member",
			access:    ProjectAccess{ProjectIDs: []string{"proj-a"}, IncludeUnassigned: false},
			projectID: "proj-b",
			want:      false,
		},
		{
			name:      "empty project allowed when IncludeUnassigned is true",
			access:    ProjectAccess{ProjectIDs: []string{"proj-a"}, IncludeUnassigned: true},
			projectID: "",
			want:      true,
		},
		{
			name:      "empty project denied when IncludeUnassigned is false",
			access:    ProjectAccess{ProjectIDs: []string{"proj-a"}, IncludeUnassigned: false},
			projectID: "",
			want:      false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.access.CanAccessProject(tt.projectID); got != tt.want {
				t.Errorf("CanAccessProject(%q) = %v, want %v", tt.projectID, got, tt.want)
			}
		})
	}
}

func TestProjectAccess_ApplyToLogFilter(t *testing.T) {
	tests := []struct {
		name               string
		access             ProjectAccess
		requestedProjectID string
		wantErr            error
		wantProjectID      string
		wantProjectIDs     []string
		wantUnassigned     bool
	}{
		{
			name:               "all projects with no requested project applies no restriction",
			access:             ProjectAccess{AllProjects: true, IncludeUnassigned: true},
			requestedProjectID: "",
			wantProjectID:      "",
			wantProjectIDs:     nil,
			wantUnassigned:     false,
		},
		{
			name:               "all projects with requested project filters to that project",
			access:             ProjectAccess{AllProjects: true, IncludeUnassigned: true},
			requestedProjectID: "proj-b",
			wantProjectID:      "proj-b",
		},
		{
			name:               "scoped access with allowed requested project",
			access:             ProjectAccess{ProjectIDs: []string{"proj-a"}, IncludeUnassigned: false},
			requestedProjectID: "proj-a",
			wantProjectID:      "proj-a",
		},
		{
			name:               "scoped access with disallowed requested project returns error",
			access:             ProjectAccess{ProjectIDs: []string{"proj-a"}, IncludeUnassigned: false},
			requestedProjectID: "proj-b",
			wantErr:            ErrProjectAccessDenied,
		},
		{
			name:               "scoped access without requested project applies multi-project filter",
			access:             ProjectAccess{ProjectIDs: []string{"proj-a"}, IncludeUnassigned: true},
			requestedProjectID: "",
			wantProjectIDs:     []string{"proj-a"},
			wantUnassigned:     true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			filter := &storage.LogFilter{}
			err := tt.access.ApplyToLogFilter(filter, tt.requestedProjectID)
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("error = %v, want %v", err, tt.wantErr)
			}
			if tt.wantErr != nil {
				if err.Error() != "no access to project" {
					t.Errorf("error message = %q, want %q", err.Error(), "no access to project")
				}
				return
			}
			if filter.ProjectID != tt.wantProjectID {
				t.Errorf("ProjectID = %q, want %q", filter.ProjectID, tt.wantProjectID)
			}
			if !reflect.DeepEqual(filter.ProjectIDs, tt.wantProjectIDs) {
				t.Errorf("ProjectIDs = %v, want %v", filter.ProjectIDs, tt.wantProjectIDs)
			}
			if filter.IncludeUnassigned != tt.wantUnassigned {
				t.Errorf("IncludeUnassigned = %v, want %v", filter.IncludeUnassigned, tt.wantUnassigned)
			}
		})
	}
}

func TestProjectAccess_ApplyToAggregationFilter(t *testing.T) {
	tests := []struct {
		name               string
		access             ProjectAccess
		requestedProjectID string
		wantErr            error
		wantProjectID      string
		wantProjectIDs     []string
		wantUnassigned     bool
	}{
		{
			name:               "all projects with no requested project applies no restriction",
			access:             ProjectAccess{AllProjects: true, IncludeUnassigned: true},
			requestedProjectID: "",
		},
		{
			name:               "all projects with requested project filters to that project",
			access:             ProjectAccess{AllProjects: true, IncludeUnassigned: true},
			requestedProjectID: "proj-a",
			wantProjectID:      "proj-a",
		},
		{
			name:               "scoped access with allowed requested project",
			access:             ProjectAccess{ProjectIDs: []string{"proj-a"}, IncludeUnassigned: false},
			requestedProjectID: "proj-a",
			wantProjectID:      "proj-a",
		},
		{
			name:               "scoped access with disallowed requested project returns error",
			access:             ProjectAccess{ProjectIDs: []string{"proj-a"}, IncludeUnassigned: false},
			requestedProjectID: "proj-b",
			wantErr:            ErrProjectAccessDenied,
		},
		{
			name:               "scoped access without requested project applies multi-project filter",
			access:             ProjectAccess{ProjectIDs: []string{"proj-a"}, IncludeUnassigned: true},
			requestedProjectID: "",
			wantProjectIDs:     []string{"proj-a"},
			wantUnassigned:     true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			filter := &storage.AggregationFilter{}
			err := tt.access.ApplyToAggregationFilter(filter, tt.requestedProjectID)
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("error = %v, want %v", err, tt.wantErr)
			}
			if tt.wantErr != nil {
				return
			}
			if filter.ProjectID != tt.wantProjectID {
				t.Errorf("ProjectID = %q, want %q", filter.ProjectID, tt.wantProjectID)
			}
			if !reflect.DeepEqual(filter.ProjectIDs, tt.wantProjectIDs) {
				t.Errorf("ProjectIDs = %v, want %v", filter.ProjectIDs, tt.wantProjectIDs)
			}
			if filter.IncludeUnassigned != tt.wantUnassigned {
				t.Errorf("IncludeUnassigned = %v, want %v", filter.IncludeUnassigned, tt.wantUnassigned)
			}
		})
	}
}
