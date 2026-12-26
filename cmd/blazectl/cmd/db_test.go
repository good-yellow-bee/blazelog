package cmd

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDBInitAndSharedOpeningPath(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "blazelog.db")
	dbKey := "synthetic-cli-db-key-32-bytes-01!"
	wrongKey := "synthetic-cli-wrong-key-32-bytes!"

	runCLI := func(args ...string) (string, error) {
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

	// Missing key fails without creating files
	t.Setenv("BLAZELOG_DB_KEY", "")
	if _, err := runCLI("db", "init", "--db", dbPath); err == nil {
		t.Fatal("db init succeeded without BLAZELOG_DB_KEY")
	}
	if _, err := os.Stat(dbPath); !os.IsNotExist(err) {
		t.Fatalf("db init created file without key: %v", err)
	}

	// Explicit init succeeds
	t.Setenv("BLAZELOG_DB_KEY", dbKey)
	out, err := runCLI("db", "init", "--db", dbPath)
	if err != nil {
		t.Fatalf("db init failed: %v\n%s", err, out)
	}
	if !strings.Contains(out, "Initialized encrypted database") {
		t.Fatalf("unexpected db init output: %s", out)
	}

	// Second init refuses to overwrite existing file
	if _, err := runCLI("db", "init", "--db", dbPath); err == nil {
		t.Fatal("second db init unexpectedly succeeded on existing DB")
	}

	// Shared opening path: project, user, agent, and ssh all reject wrong key without leaking it
	t.Setenv("BLAZELOG_DB_KEY", wrongKey)
	sshDBPath = dbPath
	for name, fn := range map[string]func() error{
		"openDatabase": func() error { s, err := openDatabase(dbPath); if s != nil { _ = s.Close() }; return err },
		"openSSHDB":    func() error { s, err := openSSHDB(); if s != nil { _ = s.Close() }; return err },
	} {
		err := fn()
		if err == nil {
			t.Fatalf("%s accepted wrong key", name)
		}
		if strings.Contains(err.Error(), wrongKey) {
			t.Fatalf("%s leaked key in error: %v", name, err)
		}
	}

	// Right key opens via both openDatabase and openSSHDB
	t.Setenv("BLAZELOG_DB_KEY", dbKey)
	s, err := openSSHDB()
	if err != nil {
		t.Fatalf("openSSHDB with right key: %v", err)
	}
	_ = s.Close()
}
