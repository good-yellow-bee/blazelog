package cmd

import (
	"bytes"
	"context"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/good-yellow-bee/blazelog/internal/models"
	"github.com/good-yellow-bee/blazelog/internal/storage"
)

func TestAgentCommands(t *testing.T) {
	t.Setenv("BLAZELOG_DB_KEY", "test-db-key")
	path := filepath.Join(t.TempDir(), "test.db")
	store := storage.NewSQLiteStorage(path, nil, []byte("test-db-key"))
	if err := store.Open(); err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := store.Migrate(); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	for _, id := range []string{"a", "b"} {
		project := models.NewProject("shop-"+id, "")
		project.ID = "id-" + id
		if err := store.Projects().Create(ctx, project); err != nil {
			t.Fatal(err)
		}
	}

	run := func(args ...string) (string, error) {
		agentName, agentID, agentProjects, agentForce = "", "", nil, false
		var out, info bytes.Buffer
		rootCmd.SetOut(&out)
		rootCmd.SetErr(&info)
		rootCmd.SetArgs(append([]string{"agent", "--db", path}, args...))
		defer func() {
			rootCmd.SetArgs(nil)
			rootCmd.SetOut(nil)
			rootCmd.SetErr(nil)
		}()
		err := rootCmd.Execute()
		return strings.TrimSpace(out.String()), err
	}
	projects := func(key string) []string {
		t.Helper()
		agent, err := store.Agents().GetByKeyHash(ctx, models.HashAgentKey(key))
		if err != nil {
			t.Fatal(err)
		}
		if agent == nil {
			return nil
		}
		return agent.ProjectIDs
	}

	if _, err := run("create", "--name", "one", "--project", "nowhere"); err == nil {
		t.Error("an unknown project must be refused")
	}
	key, err := run("create", "--name", "one", "--project", "shop-a", "--project", "id-b")
	if err != nil || !slices.Equal(projects(key), []string{"id-a", "id-b"}) {
		t.Fatalf("create: output %q, %v, projects %v", key, err, projects(key))
	}
	if _, err := run("set-projects", "--name", "one", "--project", "shop-b"); err != nil || !slices.Equal(projects(key), []string{"id-b"}) {
		t.Errorf("set-projects: %v, projects %v", err, projects(key))
	}
	if list, err := run("list"); err != nil || !strings.Contains(list, "shop-b") || strings.Contains(list, "shop-a") {
		t.Errorf("list: %q, %v", list, err)
	}
	renewed, err := run("renew-key", "--name", "one")
	if err != nil || projects(key) != nil || projects(renewed) == nil {
		t.Errorf("renew-key: %q, %v", renewed, err)
	}
	if _, err := run("remove", "--name", "one", "--force"); err != nil || projects(renewed) != nil {
		t.Errorf("remove: %v", err)
	}
	if _, err := run("remove", "--name", "one", "--force"); err == nil {
		t.Error("removing an unknown agent must fail")
	}
}
