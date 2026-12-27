package main

import (
	"bytes"
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	_ "github.com/mattn/go-sqlite3"
)

func TestServerDBCommands_ConvertAndVerifyFromConfig(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("offline conversion is refused on Windows")
	}
	root := t.TempDir()
	dbDir := filepath.Join(root, "data")
	if err := os.MkdirAll(dbDir, 0o700); err != nil {
		t.Fatal(err)
	}
	dbPath := filepath.Join(dbDir, "blazelog.db")
	cfgPath := filepath.Join(root, "server.yaml")
	if err := os.WriteFile(cfgPath, []byte("server:\n  allow_insecure: true\ndatabase:\n  path: "+dbPath+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	plainDB, err := sql.Open("sqlite3", "file:"+dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := plainDB.ExecContext(context.Background(), `
		CREATE TABLE schema_migrations (version INTEGER PRIMARY KEY, name TEXT NOT NULL, applied_at DATETIME NOT NULL);
		CREATE TABLE users (id TEXT PRIMARY KEY, username TEXT UNIQUE NOT NULL, email TEXT UNIQUE NOT NULL, password_hash TEXT NOT NULL, role TEXT NOT NULL DEFAULT 'viewer', created_at DATETIME NOT NULL, updated_at DATETIME NOT NULL);
		CREATE TABLE projects (id TEXT PRIMARY KEY, name TEXT UNIQUE NOT NULL, description TEXT, created_at DATETIME NOT NULL, updated_at DATETIME NOT NULL);
		CREATE TABLE project_users (project_id TEXT NOT NULL, user_id TEXT NOT NULL, role TEXT NOT NULL DEFAULT 'viewer', PRIMARY KEY (project_id, user_id));
		CREATE TABLE alerts (id TEXT PRIMARY KEY, name TEXT NOT NULL, description TEXT, type TEXT NOT NULL, condition_json TEXT NOT NULL, severity TEXT NOT NULL, window_ns INTEGER NOT NULL, cooldown_ns INTEGER NOT NULL, notify_json TEXT NOT NULL, enabled INTEGER NOT NULL DEFAULT 1, project_id TEXT, created_at DATETIME NOT NULL, updated_at DATETIME NOT NULL);
		CREATE TABLE connections (id TEXT PRIMARY KEY, name TEXT NOT NULL, type TEXT NOT NULL, host TEXT, port INTEGER, user TEXT, credentials_encrypted BLOB, status TEXT NOT NULL DEFAULT 'unknown', last_tested_at DATETIME, project_id TEXT, created_at DATETIME NOT NULL, updated_at DATETIME NOT NULL);
		INSERT INTO schema_migrations VALUES (1, 'initial_schema', '2026-12-26T10:00:00Z');
	`); err != nil {
		plainDB.Close()
		t.Fatal(err)
	}
	_ = plainDB.Close()

	t.Setenv("BLAZELOG_DB_KEY", "synthetic-server-db-key-32bytes!")
	t.Setenv("BLAZELOG_BACKUP_KEY", "synthetic-server-bkp-key-32bytes")

	origCfg, origProfile := configFile, profile
	t.Cleanup(func() {
		configFile = origCfg
		profile = origProfile
	})

	runServerCLI := func(args ...string) (string, error) {
		var buf bytes.Buffer
		rootCmd.SetOut(&buf)
		rootCmd.SetErr(&buf)
		rootCmd.SetArgs(args)
		defer func() {
			rootCmd.SetArgs(nil)
			rootCmd.SetOut(nil)
			rootCmd.SetErr(nil)
		}()
		err := rootCmd.Execute()
		return buf.String(), err
	}

	out, err := runServerCLI("-c", cfgPath, "db", "convert",
		"--backup-dir", filepath.Join(root, "bkp"),
		"--work-dir", filepath.Join(root, "work"),
	)
	if err != nil {
		t.Fatalf("blazelog-server db convert failed: %v\n%s", err, out)
	}
	if !strings.Contains(out, "converted and verified") {
		t.Fatalf("unexpected output: %s", out)
	}

	out, err = runServerCLI("-c", cfgPath, "db", "verify")
	if err != nil {
		t.Fatalf("blazelog-server db verify failed: %v\n%s", err, out)
	}
	if !strings.Contains(out, "verification passed") {
		t.Fatalf("unexpected verify output: %s", out)
	}

	// Rotate key and rollback via blazelog-server -c <cfg> db ...
	t.Setenv("BLAZELOG_OLD_DB_KEY", "synthetic-server-db-key-32bytes!")
	t.Setenv("BLAZELOG_DB_KEY", "synthetic-server-db-key-v2-32B!!")
	rotBkp := filepath.Join(root, "bkp-rot")
	out, err = runServerCLI("-c", cfgPath, "db", "rotate-key",
		"--backup-dir", rotBkp,
		"--work-dir", filepath.Join(root, "work"),
	)
	if err != nil {
		t.Fatalf("blazelog-server db rotate-key failed: %v\n%s", err, out)
	}
	out, err = runServerCLI("-c", cfgPath, "db", "rollback",
		"--backup-dir", rotBkp,
		"--target-dir", filepath.Join(root, "rb-v1"),
	)
	if err != nil {
		t.Fatalf("blazelog-server db rollback failed: %v\n%s", err, out)
	}
	if !strings.Contains(out, "restored and verified") {
		t.Fatalf("unexpected rollback output: %s", out)
	}
}

func TestServerDBCommands_RefuseStrayArguments(t *testing.T) {
	for _, name := range []string{"convert", "rotate-key", "resume", "abort", "rollback", "verify"} {
		cmd, _, err := rootCmd.Find([]string{"db", name})
		if err != nil {
			t.Fatal(err)
		}
		if err := cmd.ValidateArgs([]string{"false"}); err == nil {
			t.Errorf("db %s ignores a stray argument", name)
		}
	}
}
