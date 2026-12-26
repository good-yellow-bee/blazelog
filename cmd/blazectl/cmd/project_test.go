package cmd

import (
	"context"
	"strings"
	"testing"

	"github.com/good-yellow-bee/blazelog/internal/models"
	"github.com/good-yellow-bee/blazelog/internal/storage"
)

// hookedProjects runs hook once, right after the command has read the project.
type hookedProjects struct {
	storage.ProjectRepository
	hook func()
}

func (r *hookedProjects) GetByName(ctx context.Context, name string) (*models.Project, error) {
	project, err := r.ProjectRepository.GetByName(ctx, name)
	if hook := r.hook; hook != nil {
		r.hook = nil
		hook()
	}
	return project, err
}

func TestProjectUpdateWritesOnlyTheChangedFields(t *testing.T) {
	text := "my text"
	for name, tt := range map[string]struct {
		newName              string
		description          *string
		otherName, otherText string
		wantName, wantText   string
	}{
		"rename":   {"renamed", nil, "shop", "their text", "renamed", "their text"},
		"describe": {"", &text, "theirs", "", "theirs", text},
	} {
		t.Run(name, func(t *testing.T) {
			store, _ := agentStore(t)
			ctx := context.Background()
			projectName, projectID = "shop", ""
			t.Cleanup(func() { projectName = "" })
			repo := &hookedProjects{ProjectRepository: store.Projects(), hook: func() {
				other, err := store.Projects().GetByName(ctx, "shop")
				if err != nil {
					t.Fatal(err)
				}
				other.Name, other.Description = tt.otherName, tt.otherText
				if err := store.Projects().Update(ctx, other); err != nil {
					t.Fatal(err)
				}
			}}
			got, err := updateProject(ctx, repo, tt.newName, tt.description)
			if err != nil || got.Name != tt.wantName || got.Description != tt.wantText {
				t.Errorf("%+v, %v; want %q, %q", got, err, tt.wantName, tt.wantText)
			}
			if stored, err := store.Projects().GetByName(ctx, tt.wantName); err != nil || stored == nil || stored.Description != tt.wantText {
				t.Errorf("stored: %+v, %v", stored, err)
			}
		})
	}
}

func TestProjectUpdateRefusesABlankName(t *testing.T) {
	store, _ := agentStore(t)
	projectName, projectID = "shop", ""
	t.Cleanup(func() { projectName = "" })
	text := "text"
	if _, err := updateProject(context.Background(), store.Projects(), "  ", &text); err == nil || !strings.Contains(err.Error(), "empty") {
		t.Errorf("err = %v", err)
	}
}
