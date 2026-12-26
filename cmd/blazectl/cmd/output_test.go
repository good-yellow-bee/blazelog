package cmd

import (
	"bytes"
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/good-yellow-bee/blazelog/internal/models"
	"github.com/good-yellow-bee/blazelog/internal/security"
	"github.com/good-yellow-bee/blazelog/internal/storage"
)

type fullDisk struct{}

func (fullDisk) Write([]byte) (int, error) { return 0, errors.New("disk is full") }

// agentStore makes a database with one project and returns a runner of agent commands.
func agentStore(t *testing.T) (*storage.SQLiteStorage, func(stdin string, args ...string) (string, error)) {
	t.Helper()
	t.Setenv("BLAZELOG_DB_KEY", "test-db-key")
	path := filepath.Join(t.TempDir(), "test.db")
	store := storage.NewSQLiteStorage(path, nil, []byte("test-db-key"))
	if err := store.Open(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	if err := store.Migrate(); err != nil {
		t.Fatal(err)
	}
	if err := store.Projects().Create(context.Background(), models.NewProject("shop", "")); err != nil {
		t.Fatal(err)
	}
	return store, func(stdin string, args ...string) (string, error) {
		agentName, agentID, agentProjects, agentForce = "", "", nil, false
		var out bytes.Buffer
		rootCmd.SetIn(strings.NewReader(stdin))
		rootCmd.SetOut(&out)
		if stdin == "full disk" {
			rootCmd.SetOut(fullDisk{})
		}
		rootCmd.SetErr(&bytes.Buffer{})
		rootCmd.SetArgs(append([]string{"agent", "--db", path}, args...))
		defer func() {
			rootCmd.SetArgs(nil)
			rootCmd.SetIn(nil)
			rootCmd.SetOut(nil)
			rootCmd.SetErr(nil)
		}()
		err := rootCmd.Execute()
		return out.String(), err
	}
}

func TestLostAgentKeyIsAnError(t *testing.T) {
	_, run := agentStore(t)
	for _, args := range [][]string{{"create", "--name", "one", "--project", "shop"}, {"renew-key", "--name", "one"}} {
		if _, err := run("full disk", args...); err == nil || !strings.Contains(err.Error(), "renew-key") {
			t.Errorf("%s: %v", args[0], err)
		}
	}
}

func TestAgentRemovalNeedsAPlainYes(t *testing.T) {
	store, run := agentStore(t)
	if _, err := run("", "create", "--name", "one", "--project", "shop"); err != nil {
		t.Fatal(err)
	}
	for _, answer := range []string{"y extra\n", "\n", ""} {
		out, err := run(answer, "remove", "--name", "one")
		agents, listErr := store.Agents().List(context.Background())
		if err != nil || listErr != nil || len(agents) != 1 || !strings.Contains(out, "Canceled.") {
			t.Fatalf("%q: %v, %v, %d agents, %q", answer, err, listErr, len(agents), out)
		}
	}
	if _, err := run("y", "remove", "--name", "one"); err != nil {
		t.Fatal(err)
	}
	if agents, err := store.Agents().List(context.Background()); err != nil || len(agents) != 0 {
		t.Errorf("%d agents left, %v", len(agents), err)
	}
}

func TestCertThatEndsWithItsCAIsAnnounced(t *testing.T) {
	dir := t.TempDir()
	if err := security.GenerateCA(dir, 30); err != nil {
		t.Fatal(err)
	}
	for days, warned := range map[string]bool{"365": true, "7": false} {
		var stderr bytes.Buffer
		rootCmd.SetOut(&bytes.Buffer{})
		rootCmd.SetErr(&stderr)
		rootCmd.SetArgs([]string{"cert", "agent", "--ca-dir", dir, "--name", "a" + days, "--out", dir, "--valid-days", days})
		err := rootCmd.Execute()
		rootCmd.SetArgs(nil)
		rootCmd.SetOut(nil)
		rootCmd.SetErr(nil)
		if err != nil || strings.Contains(stderr.String(), "ends with its CA") != warned {
			t.Errorf("%s days: %v, %q", days, err, stderr.String())
		}
	}
}
