package storage

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"testing"

	"github.com/good-yellow-bee/blazelog/internal/models"
)

func addProjects(t *testing.T, store *SQLiteStorage, ids ...string) {
	t.Helper()
	for _, id := range ids {
		project := models.NewProject(id, "")
		project.ID = id
		if err := store.Projects().Create(context.Background(), project); err != nil {
			t.Fatal(err)
		}
	}
}

func TestAgentRepo(t *testing.T) {
	store, cleanup := setupTestDB(t)
	defer cleanup()
	ctx := context.Background()
	repo := store.Agents()
	addProjects(t, store, "a", "b", "c")

	agent, key, err := models.NewAgent("", "shop", []string{"b", "a", "a"})
	if err != nil {
		t.Fatal(err)
	}
	if err := repo.Create(ctx, agent); err != nil {
		t.Fatal(err)
	}
	projects := func(want ...string) {
		t.Helper()
		got, err := repo.GetByKeyHash(ctx, models.HashAgentKey(key))
		if err != nil || got == nil || got.ID != agent.ID || !slices.Equal(got.ProjectIDs, want) {
			t.Fatalf("agent %+v, %v, want projects %v", got, err, want)
		}
	}
	projects("a", "b")

	var stored string
	if err := store.DB().QueryRowContext(ctx, "SELECT key_hash FROM agents").Scan(&stored); err != nil || stored == key || stored != models.HashAgentKey(key) {
		t.Errorf("stored key %q, %v, want its hash", stored, err)
	}

	same, _, _ := models.NewAgent("", "shop", []string{"a"})
	if err := repo.Create(ctx, same); !errors.Is(err, ErrAgentExists) {
		t.Errorf("second agent of the same name: %v", err)
	}
	lost, lostKey, _ := models.NewAgent("", "lost", []string{"a", "nowhere"})
	if err := repo.Create(ctx, lost); !errors.Is(err, ErrProjectNotFound) {
		t.Errorf("agent of an unknown project: %v", err)
	}
	if got, err := repo.GetByKeyHash(ctx, models.HashAgentKey(lostKey)); got != nil || err != nil {
		t.Errorf("a failed create left %+v, %v", got, err)
	}

	if err := repo.SetProjects(ctx, agent.ID, []string{"c", "nowhere"}); !errors.Is(err, ErrProjectNotFound) {
		t.Errorf("unknown project: %v", err)
	}
	projects("a", "b")
	if err := repo.SetProjects(ctx, agent.ID, []string{"c", "b"}); err != nil {
		t.Fatal(err)
	}
	projects("b", "c")
	if err := store.Projects().Delete(ctx, "b"); err != nil {
		t.Fatal(err)
	}
	projects("c")

	oldKey := key
	key = models.NewAgentKey()
	if err := repo.SetKeyHash(ctx, agent.ID, models.HashAgentKey(key)); err != nil {
		t.Fatal(err)
	}
	projects("c")
	if got, _ := repo.GetByKeyHash(ctx, models.HashAgentKey(oldKey)); got != nil {
		t.Error("the old key still works")
	}
	if err := store.Projects().Delete(ctx, "c"); err != nil {
		t.Fatal(err)
	}
	projects() // still registered, without a project

	if err := repo.Delete(ctx, agent.ID); err != nil {
		t.Fatal(err)
	}
	if got, err := repo.GetByKeyHash(ctx, models.HashAgentKey(key)); got != nil || err != nil {
		t.Errorf("removed agent: %+v, %v", got, err)
	}
	for name, err := range map[string]error{
		"Delete": repo.Delete(ctx, "x"), "SetProjects": repo.SetProjects(ctx, "x", []string{"c"}), "SetKeyHash": repo.SetKeyHash(ctx, "x", "h"),
	} {
		if !errors.Is(err, ErrAgentNotFound) {
			t.Errorf("%s of an unknown agent: %v", name, err)
		}
	}
}

func TestMigrate_AddsAgentsToADatabaseWithData(t *testing.T) {
	all := migrations
	defer func() { migrations = all }()
	migrations = all[:3]

	path := filepath.Join(t.TempDir(), "old.db")
	initOld := func() *SQLiteStorage {
		store := NewSQLiteStorage(path, []byte("master"), []byte("key"))
		if err := store.Init(); err != nil {
			t.Fatal(err)
		}
		return store
	}
	open := func() *SQLiteStorage {
		store := NewSQLiteStorage(path, []byte("master"), []byte("key"))
		if err := store.Open(); err != nil {
			t.Fatal(err)
		}
		if err := store.Migrate(); err != nil {
			t.Fatal(err)
		}
		return store
	}
	ctx := context.Background()
	old := initOld()
	addProjects(t, old, "a", "b")
	user := models.NewUser("anna", "anna@example.com", models.RoleViewer)
	user.ID = "u"
	if _, err := old.DB().ExecContext(ctx,
		"INSERT INTO users (id, username, email, password_hash, role, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?, ?)",
		user.ID, user.Username, user.Email, user.PasswordHash, user.Role, user.CreatedAt, user.UpdatedAt,
	); err != nil {
		t.Fatal(err)
	}
	if err := old.Projects().AddUser(ctx, "a", "u", models.RoleViewer); err != nil {
		t.Fatal(err)
	}
	if _, err := old.DB().ExecContext(ctx, "SELECT 1 FROM agents"); err == nil {
		t.Fatal("the old database has the new table already")
	}
	old.Close()

	migrations = all
	for range 2 { // the second start finds nothing to do
		store := open()
		projects, err := store.Projects().List(ctx)
		if err != nil || len(projects) != 2 {
			t.Fatalf("projects %v, %v", projects, err)
		}
		if members, err := store.Projects().GetProjectMembers(ctx, "a"); err != nil || len(members) != 1 {
			t.Errorf("members %v, %v", members, err)
		}
		if agents, err := store.Agents().List(ctx); err != nil || len(agents) != 0 {
			t.Errorf("agents %v, %v, want none", agents, err)
		}
		store.Close()
	}
	store := open()
	defer store.Close()
	agent, _, _ := models.NewAgent("running-1", "shop", []string{"a"})
	if err := store.Agents().Create(ctx, agent); err != nil {
		t.Error(err)
	}
}
