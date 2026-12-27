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

	origDBInitPath, origSSHDBPath, origProjectDBPath := dbInitPath, sshDBPath, projectDBPath
	t.Cleanup(func() {
		dbInitPath = origDBInitPath
		sshDBPath = origSSHDBPath
		projectDBPath = origProjectDBPath
	})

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

	// Missing key fails without creating files
	t.Setenv("BLAZELOG_DB_KEY", "")
	if _, err := execCmd("db", "init", "--db", dbPath); err == nil {
		t.Fatal("db init succeeded without BLAZELOG_DB_KEY")
	}
	if _, err := os.Stat(dbPath); !os.IsNotExist(err) {
		t.Fatalf("db init created file without key: %v", err)
	}

	// Weak/short key fails without creating files
	t.Setenv("BLAZELOG_DB_KEY", "short-weak-key")
	if _, err := execCmd("db", "init", "--db", dbPath); err == nil {
		t.Fatal("db init accepted short weak BLAZELOG_DB_KEY")
	}
	if _, err := os.Stat(dbPath); !os.IsNotExist(err) {
		t.Fatalf("db init created file with weak key: %v", err)
	}

	// Explicit init succeeds with strong key
	t.Setenv("BLAZELOG_DB_KEY", dbKey)
	out, err := execCmd("db", "init", "--db", dbPath)
	if err != nil {
		t.Fatalf("db init failed: %v\n%s", err, out)
	}
	if !strings.Contains(out, "Initialized encrypted database") {
		t.Fatalf("unexpected db init output: %s", out)
	}

	// Second init refuses to overwrite existing file
	if _, err := execCmd("db", "init", "--db", dbPath); err == nil {
		t.Fatal("second db init unexpectedly succeeded on existing DB")
	}

	beforeBytes, err := os.ReadFile(dbPath)
	if err != nil {
		t.Fatal(err)
	}

	// Shared opening path: project, user, agent CLI commands and SSH helper reject wrong key without leaking it
	t.Setenv("BLAZELOG_DB_KEY", wrongKey)
	for name, args := range map[string][]string{
		"project list": {"project", "list", "--db", dbPath},
		"user list":    {"user", "list", "--db", dbPath},
		"agent list":   {"agent", "list", "--db", dbPath},
	} {
		out, err := execCmd(args...)
		if err == nil {
			t.Fatalf("%s accepted wrong key", name)
		}
		if strings.Contains(err.Error(), wrongKey) || strings.Contains(out, wrongKey) {
			t.Fatalf("%s leaked wrong key in error/output", name)
		}
	}

	sshDBPath = dbPath
	if s, err := openSSHDB(); err == nil {
		_ = s.Close()
		t.Fatal("openSSHDB accepted wrong key")
	} else if strings.Contains(err.Error(), wrongKey) {
		t.Fatalf("openSSHDB leaked wrong key: %v", err)
	}

	// Wrong-key attempts must leave the database file unchanged
	afterBytes, err := os.ReadFile(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(beforeBytes, afterBytes) {
		t.Fatal("wrong-key CLI attempts modified the database file")
	}

	// Right key succeeds across project, user, agent, and SSH
	t.Setenv("BLAZELOG_DB_KEY", dbKey)
	for name, args := range map[string][]string{
		"project list": {"project", "list", "--db", dbPath},
		"user list":    {"user", "list", "--db", dbPath},
		"agent list":   {"agent", "list", "--db", dbPath},
	} {
		if out, err := execCmd(args...); err != nil {
			t.Fatalf("%s with right key failed: %v\n%s", name, err, out)
		}
	}
	s, err := openSSHDB()
	if err != nil {
		t.Fatalf("openSSHDB with right key: %v", err)
	}
	_ = s.Close()
}

func TestDBInitRejectsArgs(t *testing.T) {
	if err := dbInitCmd.ValidateArgs([]string{"extra"}); err == nil {
		t.Fatal("db init accepted an argument")
	}
}
