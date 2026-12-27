package cmd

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

func TestCLI_DBConvertRotateVerifyRollback(t *testing.T) {
	dir := t.TempDir()
	dbDir := filepath.Join(dir, "db")
	if err := os.MkdirAll(dbDir, 0o700); err != nil {
		t.Fatal(err)
	}
	dbPath := filepath.Join(dbDir, "blazelog.db")

	keyV1 := "synthetic-cli-convert-key-v1-32B!"
	keyV2 := "synthetic-cli-convert-key-v2-32B!"
	bkpKey := "synthetic-cli-backup-key-32bytes!"
	masterKey := "synthetic-cli-master-key-32bytes!"

	// Create a plain v1 SQLite database via raw sqlite3.
	plainDB, err := sql.Open("sqlite3", "file:"+dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := plainDB.ExecContext(context.Background(), `
		CREATE TABLE schema_migrations (version INTEGER PRIMARY KEY, name TEXT NOT NULL, applied_at DATETIME NOT NULL);
		CREATE TABLE users (id TEXT PRIMARY KEY, username TEXT UNIQUE NOT NULL, email TEXT UNIQUE NOT NULL, password_hash TEXT NOT NULL, role TEXT NOT NULL DEFAULT 'viewer', created_at DATETIME NOT NULL, updated_at DATETIME NOT NULL);
		CREATE TABLE projects (id TEXT PRIMARY KEY, name TEXT UNIQUE NOT NULL, description TEXT, created_at DATETIME NOT NULL, updated_at DATETIME NOT NULL);
		CREATE TABLE project_users (project_id TEXT NOT NULL, user_id TEXT NOT NULL, role TEXT NOT NULL DEFAULT 'viewer', PRIMARY KEY (project_id, user_id), FOREIGN KEY (project_id) REFERENCES projects(id) ON DELETE CASCADE, FOREIGN KEY (user_id) REFERENCES users(id) ON DELETE CASCADE);
		CREATE TABLE alerts (id TEXT PRIMARY KEY, name TEXT NOT NULL, description TEXT, type TEXT NOT NULL, condition_json TEXT NOT NULL, severity TEXT NOT NULL, window_ns INTEGER NOT NULL, cooldown_ns INTEGER NOT NULL, notify_json TEXT NOT NULL, enabled INTEGER NOT NULL DEFAULT 1, project_id TEXT, created_at DATETIME NOT NULL, updated_at DATETIME NOT NULL, FOREIGN KEY (project_id) REFERENCES projects(id) ON DELETE SET NULL);
		CREATE TABLE connections (id TEXT PRIMARY KEY, name TEXT NOT NULL, type TEXT NOT NULL, host TEXT, port INTEGER, user TEXT, credentials_encrypted BLOB, status TEXT NOT NULL DEFAULT 'unknown', last_tested_at DATETIME, project_id TEXT, created_at DATETIME NOT NULL, updated_at DATETIME NOT NULL, FOREIGN KEY (project_id) REFERENCES projects(id) ON DELETE SET NULL);
		INSERT INTO schema_migrations VALUES (1, 'initial_schema', '2026-12-26T10:00:00Z');
		INSERT INTO projects VALUES ('p1', 'cli-proj', 'desc', '2026-12-26T10:00:00Z', '2026-12-26T10:00:00Z');
	`); err != nil {
		plainDB.Close()
		t.Fatal(err)
	}
	if err := plainDB.Close(); err != nil {
		t.Fatal(err)
	}

	execCmd := func(args ...string) (string, error) {
		var buf bytes.Buffer
		rootCmd.SetOut(&buf)
		rootCmd.SetErr(&buf)
		rootCmd.SetArgs(args)
		defer func() {
			rootCmd.SetArgs(nil)
			rootCmd.SetOut(nil)
			rootCmd.SetErr(nil)
			resetFlags(args)
		}()
		err := rootCmd.Execute()
		return buf.String(), err
	}

	t.Setenv("BLAZELOG_DB_KEY", keyV1)
	t.Setenv("BLAZELOG_BACKUP_KEY", bkpKey)
	t.Setenv("BLAZELOG_MASTER_KEY", masterKey)

	if runtime.GOOS == "windows" {
		for _, badArgs := range [][]string{
			{"db", "convert", "--db", dbPath, "--backup-dir", filepath.Join(dir, "bkp")},
			{"db", "rotate-key", "--db", dbPath, "--backup-dir", filepath.Join(dir, "bkp")},
			{"db", "resume", "--db", dbPath},
			{"db", "abort", "--db", dbPath},
			{"db", "rollback", "--backup-dir", filepath.Join(dir, "bkp"), "--target-dir", filepath.Join(dir, "tgt"), "--accept-data-loss"},
		} {
			out, err := execCmd(badArgs...)
			if err == nil || !strings.Contains(err.Error(), "unsupported") {
				t.Fatalf("%v on Windows: expected unsupported error, got err=%v out=%s", badArgs, err, out)
			}
		}
		encDB := filepath.Join(dir, "win-init.db")
		if out, err := execCmd("db", "init", "--db", encDB); err != nil {
			t.Fatalf("db init on Windows failed: %v\n%s", err, out)
		}
		if out, err := execCmd("db", "verify", "--db", encDB); err != nil {
			t.Fatalf("db verify on Windows failed: %v\n%s", err, out)
		}
		return
	}

	// 1. Convert plain -> encrypted
	bkpConv := filepath.Join(dir, "bkp-conv")
	workDir := filepath.Join(dir, "work")
	out, err := execCmd("db", "convert", "--db", dbPath, "--backup-dir", bkpConv, "--work-dir", workDir, "--key-id", "v1")
	if err != nil {
		t.Fatalf("db convert failed: %v\n%s", err, out)
	}
	if !strings.Contains(out, "converted and verified") {
		t.Fatalf("unexpected convert output: %s", out)
	}
	if strings.Contains(out, keyV1) || strings.Contains(out, bkpKey) || strings.Contains(out, masterKey) {
		t.Fatalf("secret leaked in convert output: %s", out)
	}

	// 2. Second convert reports already encrypted and exits 0.
	out, err = execCmd("db", "convert", "--db", dbPath, "--backup-dir", filepath.Join(dir, "bkp-conv-2"), "--work-dir", workDir)
	if err != nil {
		t.Fatalf("second db convert on already encrypted DB should succeed neutrally, got: %v\n%s", err, out)
	}
	if !strings.Contains(out, "already encrypted") {
		t.Fatalf("expected already encrypted message, got: %s", out)
	}

	// 3. db verify passes.
	out, err = execCmd("db", "verify", "--db", dbPath)
	if err != nil {
		t.Fatalf("db verify failed: %v\n%s", err, out)
	}

	// 4. db rotate-key v1 -> v2
	t.Setenv("BLAZELOG_OLD_DB_KEY", keyV1)
	t.Setenv("BLAZELOG_DB_KEY", keyV2)
	bkpRot := filepath.Join(dir, "bkp-rot")
	out, err = execCmd("db", "rotate-key", "--db", dbPath, "--backup-dir", bkpRot, "--work-dir", workDir, "--old-key-id", "v1", "--key-id", "v2")
	if err != nil {
		t.Fatalf("db rotate-key failed: %v\n%s", err, out)
	}
	if strings.Contains(out, keyV1) || strings.Contains(out, keyV2) || strings.Contains(out, bkpKey) || strings.Contains(out, masterKey) {
		t.Fatalf("secret leaked in rotate-key output: %s", out)
	}

	// 5. db rollback of rotation restores old v1 generation into clean target dir.
	out, err = execCmd("db", "rollback", "--backup-dir", bkpRot, "--target-dir", filepath.Join(dir, "rb-v1"), "--db", dbPath)
	if err != nil {
		t.Fatalf("db rollback failed: %v\n%s", err, out)
	}
	if !strings.Contains(out, "restored and verified") {
		t.Fatalf("unexpected rollback output: %s", out)
	}
}

func TestCLI_DBCommandsRefuseStrayArguments(t *testing.T) {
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
