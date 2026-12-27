package storage

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/mattn/go-sqlite3"

	"github.com/good-yellow-bee/blazelog/internal/models"
)

func dirSnapshot(t *testing.T, dir string) map[string][32]byte {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("readdir %s: %v", dir, err)
	}
	snap := make(map[string][32]byte, len(entries))
	for _, e := range entries {
		if e.IsDir() {
			snap[e.Name()+"/"] = [32]byte{}
			continue
		}
		data, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			t.Fatalf("read %s: %v", e.Name(), err)
		}
		snap[e.Name()] = sha256.Sum256(data)
	}
	return snap
}

func assertSnapshotEqual(t *testing.T, before, after map[string][32]byte) {
	t.Helper()
	if len(before) != len(after) {
		t.Fatalf("directory files changed: before=%v after=%v", keysOf(before), keysOf(after))
	}
	for name, h := range before {
		afterH, ok := after[name]
		if !ok {
			t.Fatalf("file %s disappeared", name)
		}
		if h != afterH {
			t.Fatalf("file %s bytes changed (before=%x after=%x)", name, h, afterH)
		}
	}
}

func keysOf(m map[string][32]byte) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

func TestSQLCipher_EngineAndCompileOptions(t *testing.T) {
	store, cleanup := setupTestDB(t)
	defer cleanup()

	ctx := context.Background()

	var cipherVersion, provider, providerVersion string
	if err := store.db.QueryRowContext(ctx, "PRAGMA cipher_version").Scan(&cipherVersion); err != nil {
		t.Fatalf("PRAGMA cipher_version: %v", err)
	}
	if !strings.HasPrefix(cipherVersion, "4.") {
		t.Fatalf("expected SQLCipher 4.x, got %q", cipherVersion)
	}
	if err := store.db.QueryRowContext(ctx, "PRAGMA cipher_provider").Scan(&provider); err != nil {
		t.Fatalf("PRAGMA cipher_provider: %v", err)
	}
	if provider != "openssl" {
		t.Fatalf("expected openssl provider, got %q", provider)
	}
	if err := store.db.QueryRowContext(ctx, "PRAGMA cipher_provider_version").Scan(&providerVersion); err != nil {
		t.Fatalf("PRAGMA cipher_provider_version: %v", err)
	}
	if !strings.HasPrefix(providerVersion, "OpenSSL 3.") {
		t.Fatalf("expected OpenSSL 3.x provider version, got %q", providerVersion)
	}
	t.Logf("cipher_version=%s provider=%s provider_version=%s", cipherVersion, provider, providerVersion)

	var ptHeader, tempStore int
	if err := store.db.QueryRowContext(ctx, "PRAGMA cipher_plaintext_header_size").Scan(&ptHeader); err != nil {
		t.Fatalf("PRAGMA cipher_plaintext_header_size: %v", err)
	}
	if ptHeader != 0 {
		t.Fatalf("expected plaintext header size 0, got %d", ptHeader)
	}
	if err := store.db.QueryRowContext(ctx, "PRAGMA temp_store").Scan(&tempStore); err != nil {
		t.Fatalf("PRAGMA temp_store: %v", err)
	}
	if tempStore != 2 {
		t.Fatalf("expected temp_store=2 (MEMORY), got %d", tempStore)
	}

	rows, err := store.db.QueryContext(ctx, "PRAGMA compile_options")
	if err != nil {
		t.Fatalf("PRAGMA compile_options: %v", err)
	}
	defer rows.Close()
	opts := map[string]bool{}
	for rows.Next() {
		var opt string
		if err := rows.Scan(&opt); err != nil {
			t.Fatalf("scan compile_option: %v", err)
		}
		opts[opt] = true
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate compile_options: %v", err)
	}
	for _, want := range []string{"HAS_CODEC", "TEMP_STORE=3"} {
		if !opts[want] {
			t.Errorf("missing required compile option %s", want)
		}
	}
}

func TestSQLCipher_ValidateEngineProbeRefusesNonSQLCipher(t *testing.T) {
	good := engineProbe{
		cipherVersion:         "4.22.0 community",
		cipherProvider:        "openssl",
		cipherProviderVersion: "OpenSSL 3.5.10 1 Dec 2026",
		plaintextHeaderSz:     "0",
		tempStore:             "2",
		compileOptions:        map[string]bool{"HAS_CODEC": true, "TEMP_STORE=3": true},
	}
	if err := validateEngineProbe(&good); err != nil {
		t.Fatalf("valid probe rejected: %v", err)
	}

	cases := []struct {
		name   string
		mutate func(*engineProbe)
	}{
		{"empty cipher_version (plain sqlite)", func(p *engineProbe) { p.cipherVersion = "" }},
		{"old cipher_version 3.x", func(p *engineProbe) { p.cipherVersion = "3.4.2" }},
		{"cipher_version error", func(p *engineProbe) { p.cipherVersionErr = errors.New("empty") }},
		{"non-openssl provider", func(p *engineProbe) { p.cipherProvider = "libtomcrypt" }},
		{"old openssl 1.1.1 provider version", func(p *engineProbe) { p.cipherProviderVersion = "OpenSSL 1.1.1w" }},
		{"libressl provider version", func(p *engineProbe) { p.cipherProviderVersion = "LibreSSL 3.8.2" }},
		{"non-zero plaintext header", func(p *engineProbe) { p.plaintextHeaderSz = "32" }},
		{"disk temp_store", func(p *engineProbe) { p.tempStore = "1" }},
		{"missing HAS_CODEC", func(p *engineProbe) { delete(p.compileOptions, "HAS_CODEC") }},
		{"missing TEMP_STORE=3", func(p *engineProbe) { delete(p.compileOptions, "TEMP_STORE=3") }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := good
			p.compileOptions = map[string]bool{"HAS_CODEC": true, "TEMP_STORE=3": true}
			tc.mutate(&p)
			err := validateEngineProbe(&p)
			if !errors.Is(err, ErrDatabaseEngineInvalid) {
				t.Fatalf("expected ErrDatabaseEngineInvalid, got %v", err)
			}
		})
	}
}

func TestSQLCipher_WrongMissingRightKey(t *testing.T) {
	tmpDir := t.TempDir()
	dbPath := filepath.Join(tmpDir, "keys.db")
	masterKey := []byte("synthetic-master-key-32-bytes!!!")
	rightKey := []byte("synthetic-right-db-key-32-bytes!")
	wrongKey := []byte("synthetic-wrong-db-key-32-bytes!")

	// Initialize and populate with right key
	store := NewSQLiteStorage(dbPath, masterKey, rightKey)
	if err := store.Init(); err != nil {
		t.Fatalf("init with right key: %v", err)
	}
	ctx := context.Background()
	user := &models.User{
		ID:           uuid.New().String(),
		Username:     "keycheck-user",
		Email:        "keycheck@synthetic.test",
		PasswordHash: "synthetic-hash-value",
		Role:         models.RoleAdmin,
		CreatedAt:    time.Now(),
		UpdatedAt:    time.Now(),
	}
	if err := store.Users().Create(ctx, user); err != nil {
		t.Fatalf("create user: %v", err)
	}
	if err := store.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}

	before := dirSnapshot(t, tmpDir)

	// Missing key must fail and leave files untouched
	noKeyStore := NewSQLiteStorage(dbPath, masterKey, nil)
	if err := noKeyStore.Open(); !errors.Is(err, ErrDatabaseKeyRequired) {
		noKeyStore.Close()
		t.Fatalf("expected ErrDatabaseKeyRequired with missing key, got %v", err)
	}
	assertSnapshotEqual(t, before, dirSnapshot(t, tmpDir))

	// Wrong key must fail, never leak the key, and leave files byte-for-byte unchanged
	wrongStore := NewSQLiteStorage(dbPath, masterKey, wrongKey)
	err := wrongStore.Open()
	if err == nil {
		wrongStore.Close()
		t.Fatal("expected error with wrong key, got nil")
	}
	if strings.Contains(err.Error(), string(wrongKey)) {
		t.Fatalf("wrong key leaked in error: %v", err)
	}
	assertSnapshotEqual(t, before, dirSnapshot(t, tmpDir))

	// Right key must succeed and read user back
	reopen := NewSQLiteStorage(dbPath, masterKey, rightKey)
	if err := reopen.Open(); err != nil {
		t.Fatalf("reopen with right key: %v", err)
	}
	defer reopen.Close()
	got, err := reopen.Users().GetByUsername(ctx, "keycheck-user")
	if err != nil || got == nil || got.Email != "keycheck@synthetic.test" {
		t.Fatalf("reopen read user failed: got=%+v err=%v", got, err)
	}
}

func TestSQLCipher_RefusalsLeaveFilesByteForByteUnchanged(t *testing.T) {
	ctx := context.Background()
	masterKey := []byte("synthetic-master-key-32-bytes!!!")
	secretKey := []byte("SYNTHETIC_SECRET_KEY_MUST_NOT_LEAK_9f8e7d6c")

	t.Run("missing file does not create anything", func(t *testing.T) {
		dir := t.TempDir()
		dbPath := filepath.Join(dir, "missing.db")
		before := dirSnapshot(t, dir)

		store := NewSQLiteStorage(dbPath, masterKey, secretKey)
		err := store.Open()
		if !errors.Is(err, ErrDatabaseNotFound) {
			t.Fatalf("expected ErrDatabaseNotFound, got %v", err)
		}
		if strings.Contains(err.Error(), string(secretKey)) {
			t.Fatalf("secret leaked in error: %v", err)
		}
		assertSnapshotEqual(t, before, dirSnapshot(t, dir))
	})

	t.Run("empty file refused unchanged", func(t *testing.T) {
		dir := t.TempDir()
		dbPath := filepath.Join(dir, "empty.db")
		if err := os.WriteFile(dbPath, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		before := dirSnapshot(t, dir)

		store := NewSQLiteStorage(dbPath, masterKey, secretKey)
		err := store.Open()
		if !errors.Is(err, ErrDatabaseEmpty) {
			t.Fatalf("expected ErrDatabaseEmpty, got %v", err)
		}
		assertSnapshotEqual(t, before, dirSnapshot(t, dir))
	})

	for _, suffix := range []string{"-wal", "-shm", "-journal"} {
		t.Run("orphaned sidecar "+suffix+" refused unchanged", func(t *testing.T) {
			dir := t.TempDir()
			dbPath := filepath.Join(dir, "orphan.db")
			if err := os.WriteFile(dbPath+suffix, []byte("orphaned-sidecar-bytes"), 0o600); err != nil {
				t.Fatal(err)
			}
			before := dirSnapshot(t, dir)

			store := NewSQLiteStorage(dbPath, masterKey, secretKey)
			err := store.Open()
			if !errors.Is(err, ErrDatabaseOrphanedSidecar) {
				t.Fatalf("expected ErrDatabaseOrphanedSidecar, got %v", err)
			}
			assertSnapshotEqual(t, before, dirSnapshot(t, dir))

			// Init must also refuse orphaned sidecars and leave them unchanged
			err = store.Init()
			if !errors.Is(err, ErrDatabaseOrphanedSidecar) {
				t.Fatalf("expected Init ErrDatabaseOrphanedSidecar, got %v", err)
			}
			assertSnapshotEqual(t, before, dirSnapshot(t, dir))
		})
	}

	t.Run("plain SQLite file refused without fallback and unchanged", func(t *testing.T) {
		dir := t.TempDir()
		plainPath := filepath.Join(dir, "plain.db")
		plainDB, err := sql.Open("sqlite3", "file:"+plainPath)
		if err != nil {
			t.Fatal(err)
		}
		if err := runMigrations(plainDB); err != nil {
			plainDB.Close()
			t.Fatal(err)
		}
		if _, err := plainDB.ExecContext(ctx,
			"INSERT INTO users (id, username, email, password_hash, role, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?, ?)",
			"u1", "plainadmin", "plain@synthetic.test", "hash", "admin", time.Now(), time.Now(),
		); err != nil {
			plainDB.Close()
			t.Fatal(err)
		}
		if err := plainDB.Close(); err != nil {
			t.Fatal(err)
		}
		before := dirSnapshot(t, dir)

		store := NewSQLiteStorage(plainPath, masterKey, secretKey)
		err = store.Open()
		if !errors.Is(err, ErrDatabasePlaintext) {
			t.Fatalf("expected ErrDatabasePlaintext, got %v", err)
		}
		if !strings.Contains(strings.ToLower(err.Error()), "conversion") {
			t.Fatalf("expected error to mention conversion, got: %v", err)
		}
		if strings.Contains(err.Error(), string(secretKey)) {
			t.Fatalf("secret leaked in error: %v", err)
		}
		assertSnapshotEqual(t, before, dirSnapshot(t, dir))
	})

	t.Run("truncated unknown format refused unchanged", func(t *testing.T) {
		dir := t.TempDir()
		badPath := filepath.Join(dir, "short.db")
		if err := os.WriteFile(badPath, []byte("not-a-valid-database-file"), 0o600); err != nil {
			t.Fatal(err)
		}
		before := dirSnapshot(t, dir)

		store := NewSQLiteStorage(badPath, masterKey, secretKey)
		err := store.Open()
		if !errors.Is(err, ErrDatabaseUnrecognized) {
			t.Fatalf("expected ErrDatabaseUnrecognized, got %v", err)
		}
		assertSnapshotEqual(t, before, dirSnapshot(t, dir))
	})

	t.Run("random 8KB unknown format refused unchanged", func(t *testing.T) {
		dir := t.TempDir()
		badPath := filepath.Join(dir, "random.db")
		buf := make([]byte, 8192)
		if _, err := rand.Read(buf); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(badPath, buf, 0o600); err != nil {
			t.Fatal(err)
		}
		before := dirSnapshot(t, dir)

		store := NewSQLiteStorage(badPath, masterKey, secretKey)
		err := store.Open()
		if err == nil {
			store.Close()
			t.Fatal("expected error opening random bytes, got nil")
		}
		if strings.Contains(err.Error(), string(secretKey)) {
			t.Fatalf("secret leaked in error: %v", err)
		}
		assertSnapshotEqual(t, before, dirSnapshot(t, dir))
	})

	t.Run("foreign encrypted SQLCipher DB without BlazeLog schema refused unchanged", func(t *testing.T) {
		dir := t.TempDir()
		foreignPath := filepath.Join(dir, "foreign.db")
		dsn, err := buildSQLiteURI(foreignPath, "rwc")
		if err != nil {
			t.Fatal(err)
		}
		foreignDB := sql.OpenDB(newSQLCipherConnector(dsn, foreignPath, secretKey, false, false))
		if _, err := foreignDB.ExecContext(ctx, "CREATE TABLE other_app (id INTEGER PRIMARY KEY)"); err != nil {
			foreignDB.Close()
			t.Fatal(err)
		}
		if err := foreignDB.Close(); err != nil {
			t.Fatal(err)
		}
		before := dirSnapshot(t, dir)

		store := NewSQLiteStorage(foreignPath, masterKey, secretKey)
		err = store.Open()
		if !errors.Is(err, ErrDatabaseUnrecognized) {
			if err == nil {
				store.Close()
			}
			t.Fatalf("expected ErrDatabaseUnrecognized for foreign schema, got %v", err)
		}
		assertSnapshotEqual(t, before, dirSnapshot(t, dir))
	})

	t.Run("foreign encrypted SQLCipher DB with outstanding WAL refused without checkpointing", func(t *testing.T) {
		dir := t.TempDir()
		foreignPath := filepath.Join(dir, "foreign-wal.db")
		dsn, err := buildSQLiteURI(foreignPath, "rwc")
		if err != nil {
			t.Fatal(err)
		}
		// Create a WAL-mode foreign SQLCipher DB and close it WITHOUT checkpointing so -wal stays on disk.
		drv := &sqlite3.SQLiteDriver{
			KeyHook: func(conn *sqlite3.SQLiteConn) error {
				if err := conn.SetNoCkptOnClose(true); err != nil {
					return err
				}
				if err := conn.Key(secretKey); err != nil {
					return err
				}
				for _, p := range []string{
					"PRAGMA cipher_compatibility = 4",
					"PRAGMA cipher_memory_security = ON",
					"PRAGMA temp_store = MEMORY",
				} {
					if _, err := conn.Exec(p, nil); err != nil {
						return err
					}
				}
				return nil
			},
			ConnectHook: func(conn *sqlite3.SQLiteConn) error {
				if _, err := conn.Exec("PRAGMA journal_mode = WAL", nil); err != nil {
					return err
				}
				_, err := conn.Exec("PRAGMA wal_autocheckpoint = 0", nil)
				return err
			},
		}
		foreignDB := sql.OpenDB(&sqlCipherConnector{dsn: dsn, drv: drv})
		if _, err := foreignDB.ExecContext(ctx, "CREATE TABLE other_app (id INTEGER PRIMARY KEY); INSERT INTO other_app VALUES (1);"); err != nil {
			_ = foreignDB.Close()
			t.Fatal(err)
		}
		if err := foreignDB.Close(); err != nil {
			t.Fatal(err)
		}
		walPath := foreignPath + "-wal"
		if info, err := os.Stat(walPath); err != nil || info.Size() == 0 {
			t.Fatalf("expected uncheckpointed WAL on foreign DB, err=%v", err)
		}
		dbBefore, err := os.ReadFile(foreignPath)
		if err != nil {
			t.Fatal(err)
		}
		walBefore, err := os.ReadFile(walPath)
		if err != nil {
			t.Fatal(err)
		}

		store := NewSQLiteStorage(foreignPath, masterKey, secretKey)
		err = store.Open()
		if !errors.Is(err, ErrDatabaseUnrecognized) {
			if err == nil {
				_ = store.Close()
			}
			t.Fatalf("expected ErrDatabaseUnrecognized for foreign schema with WAL, got %v", err)
		}
		dbAfter, err := os.ReadFile(foreignPath)
		if err != nil {
			t.Fatal(err)
		}
		walAfter, err := os.ReadFile(walPath)
		if err != nil {
			t.Fatalf("foreign DB WAL was deleted or unreadable after refusal: %v", err)
		}
		if !bytes.Equal(dbBefore, dbAfter) {
			t.Fatal("refused foreign DB main file was modified/checkpointed")
		}
		if !bytes.Equal(walBefore, walAfter) {
			t.Fatal("refused foreign DB WAL file was modified/truncated")
		}
	})

	t.Run("foreign encrypted SQLCipher DB with hot rollback journal refused unchanged", func(t *testing.T) {
		dir := t.TempDir()
		foreignPath := filepath.Join(dir, "foreign-journal.db")
		dsn, err := buildSQLiteURI(foreignPath, "rwc")
		if err != nil {
			t.Fatal(err)
		}
		// Create a rollback-journal foreign SQLCipher DB, then snapshot the hot -journal mid-transaction.
		drv := &sqlite3.SQLiteDriver{
			KeyHook: func(conn *sqlite3.SQLiteConn) error {
				if err := conn.Key(secretKey); err != nil {
					return err
				}
				for _, p := range []string{
					"PRAGMA cipher_compatibility = 4",
					"PRAGMA cipher_memory_security = ON",
					"PRAGMA temp_store = MEMORY",
				} {
					if _, err := conn.Exec(p, nil); err != nil {
						return err
					}
				}
				return nil
			},
			ConnectHook: func(conn *sqlite3.SQLiteConn) error {
				_, err := conn.Exec("PRAGMA journal_mode = DELETE", nil)
				return err
			},
		}
		foreignDB := sql.OpenDB(&sqlCipherConnector{dsn: dsn, drv: drv})
		if _, err := foreignDB.ExecContext(ctx, "CREATE TABLE other_app (id INTEGER PRIMARY KEY, v TEXT); INSERT INTO other_app VALUES (1, 'initial');"); err != nil {
			_ = foreignDB.Close()
			t.Fatal(err)
		}
		tx, err := foreignDB.BeginTx(ctx, nil)
		if err != nil {
			_ = foreignDB.Close()
			t.Fatal(err)
		}
		if _, err := tx.ExecContext(ctx, "UPDATE other_app SET v = 'uncommitted' WHERE id = 1"); err != nil {
			_ = tx.Rollback()
			_ = foreignDB.Close()
			t.Fatal(err)
		}
		// Copy both main DB and hot -journal to a sibling path to simulate an unrecovered crash state.
		dbSnap, err := os.ReadFile(foreignPath)
		if err != nil {
			_ = tx.Rollback()
			_ = foreignDB.Close()
			t.Fatal(err)
		}
		journalSnap, err := os.ReadFile(foreignPath + "-journal")
		if err != nil || len(journalSnap) == 0 {
			_ = tx.Rollback()
			_ = foreignDB.Close()
			t.Fatalf("expected non-empty hot rollback journal, err=%v len=%d", err, len(journalSnap))
		}
		_ = tx.Rollback()
		_ = foreignDB.Close()

		crashDir := t.TempDir()
		crashPath := filepath.Join(crashDir, "crashed-foreign.db")
		if err := os.WriteFile(crashPath, dbSnap, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(crashPath+"-journal", journalSnap, 0o600); err != nil {
			t.Fatal(err)
		}
		before := dirSnapshot(t, crashDir)

		store := NewSQLiteStorage(crashPath, masterKey, secretKey)
		err = store.Open()
		if !errors.Is(err, ErrDatabaseUnrecognized) {
			if err == nil {
				_ = store.Close()
			}
			t.Fatalf("expected ErrDatabaseUnrecognized for foreign DB with hot journal, got %v", err)
		}
		assertSnapshotEqual(t, before, dirSnapshot(t, crashDir))
	})

	t.Run("init resolves symlink parent with dot-dot consistently and refuses existing file", func(t *testing.T) {
		dir := t.TempDir()
		existingPath := filepath.Join(dir, "store.db")
		if err := os.WriteFile(existingPath, []byte("existing-data-do-not-overwrite"), 0o600); err != nil {
			t.Fatal(err)
		}
		subTarget := filepath.Join(dir, "sub", "target")
		if err := os.MkdirAll(subTarget, 0o700); err != nil {
			t.Fatal(err)
		}
		linkPath := filepath.Join(dir, "link")
		if err := os.Symlink(subTarget, linkPath); err != nil {
			t.Skipf("symlink not supported: %v", err)
		}
		existingBefore, err := os.ReadFile(existingPath)
		if err != nil {
			t.Fatal(err)
		}

		// Do not filepath.Join here because Go cleans ".." before Init sees the raw path.
		rawPath := linkPath + string(filepath.Separator) + ".." + string(filepath.Separator) + "store.db"
		store := NewSQLiteStorage(rawPath, masterKey, secretKey)
		err = store.Init()
		if !errors.Is(err, ErrDatabaseAlreadyExists) {
			if err == nil {
				_ = store.Close()
			}
			t.Fatalf("expected ErrDatabaseAlreadyExists for symlink dot-dot path, got %v", err)
		}
		existingAfter, err := os.ReadFile(existingPath)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(existingBefore, existingAfter) {
			t.Fatal("Init modified existing store.db via symlink dot-dot path")
		}
		if _, err := os.Stat(filepath.Join(dir, "sub", "store.db")); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("Init should not have created %s: err=%v", filepath.Join(dir, "sub", "store.db"), err)
		}
	})

	t.Run("init refuses existing file unchanged", func(t *testing.T) {
		dir := t.TempDir()
		dbPath := filepath.Join(dir, "existing.db")
		if err := os.WriteFile(dbPath, []byte("keep-me"), 0o600); err != nil {
			t.Fatal(err)
		}
		before := dirSnapshot(t, dir)

		store := NewSQLiteStorage(dbPath, masterKey, secretKey)
		err := store.Init()
		if !errors.Is(err, ErrDatabaseAlreadyExists) {
			t.Fatalf("expected ErrDatabaseAlreadyExists, got %v", err)
		}
		assertSnapshotEqual(t, before, dirSnapshot(t, dir))
	})

	t.Run("directory and symlink targets refused unchanged", func(t *testing.T) {
		dir := t.TempDir()
		subDir := filepath.Join(dir, "asdir.db")
		if err := os.Mkdir(subDir, 0o700); err != nil {
			t.Fatal(err)
		}
		store := NewSQLiteStorage(subDir, masterKey, secretKey)
		if err := store.Open(); !errors.Is(err, ErrDatabaseUnrecognized) {
			t.Fatalf("expected ErrDatabaseUnrecognized for directory, got %v", err)
		}

		realPath := filepath.Join(dir, "real.db")
		realStore := NewSQLiteStorage(realPath, masterKey, secretKey)
		if err := realStore.Init(); err != nil {
			t.Fatal(err)
		}
		_ = realStore.Close()

		linkPath := filepath.Join(dir, "link.db")
		if err := os.Symlink(realPath, linkPath); err != nil {
			t.Skipf("symlink not supported: %v", err)
		}
		realBefore, err := os.ReadFile(realPath)
		if err != nil {
			t.Fatal(err)
		}
		linkStore := NewSQLiteStorage(linkPath, masterKey, secretKey)
		if err := linkStore.Open(); !errors.Is(err, ErrDatabaseUnrecognized) {
			t.Fatalf("expected ErrDatabaseUnrecognized for symlink DB, got %v", err)
		}

		// Symlink sidecar next to valid main DB must also be refused
		walTarget := filepath.Join(dir, "wal-target")
		if err := os.WriteFile(walTarget, []byte("target-bytes"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(walTarget, realPath+"-wal"); err != nil {
			t.Fatal(err)
		}
		sideStore := NewSQLiteStorage(realPath, masterKey, secretKey)
		if err := sideStore.Open(); !errors.Is(err, ErrDatabaseUnrecognized) {
			t.Fatalf("expected ErrDatabaseUnrecognized for symlink sidecar, got %v", err)
		}
		realAfter, err := os.ReadFile(realPath)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(realBefore, realAfter) {
			t.Fatal("symlink refusal modified main DB bytes")
		}
		targetAfter, err := os.ReadFile(walTarget)
		if err != nil || string(targetAfter) != "target-bytes" {
			t.Fatalf("symlink sidecar refusal modified target: %q err=%v", targetAfter, err)
		}
	})

	t.Run("wrong key with active WAL leaves DB and WAL byte-for-byte unchanged", func(t *testing.T) {
		dir := t.TempDir()
		dbPath := filepath.Join(dir, "active-wal.db")
		wrongKey := []byte("synthetic-wrong-key-active-wal-32!")

		s := NewSQLiteStorage(dbPath, masterKey, secretKey)
		if err := s.Init(); err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		if _, err := s.db.ExecContext(ctx, "PRAGMA wal_autocheckpoint = 0"); err != nil {
			t.Fatal(err)
		}
		p := models.NewProject("wal-proj", "in active wal")
		p.ID = uuid.NewString()
		if err := s.Projects().Create(ctx, p); err != nil {
			t.Fatal(err)
		}
		walInfo, err := os.Stat(dbPath + "-wal")
		if err != nil || walInfo.Size() == 0 {
			t.Fatalf("expected non-empty active WAL, err=%v", err)
		}
		dbBefore, err := os.ReadFile(dbPath)
		if err != nil {
			t.Fatal(err)
		}
		walBefore, err := os.ReadFile(dbPath + "-wal")
		if err != nil {
			t.Fatal(err)
		}

		wrongStore := NewSQLiteStorage(dbPath, masterKey, wrongKey)
		if err := wrongStore.Open(); err == nil {
			wrongStore.Close()
			t.Fatal("expected error opening active-WAL DB with wrong key")
		}
		dbAfter, err := os.ReadFile(dbPath)
		if err != nil {
			t.Fatal(err)
		}
		walAfter, err := os.ReadFile(dbPath + "-wal")
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(dbBefore, dbAfter) {
			t.Fatal("wrong-key attempt modified main DB file while WAL was active")
		}
		if !bytes.Equal(walBefore, walAfter) {
			t.Fatal("wrong-key attempt modified active WAL file")
		}
		got, err := s.Projects().GetByName(ctx, "wal-proj")
		if err != nil || got == nil {
			t.Fatalf("live connection lost WAL project after wrong-key attempt: got=%+v err=%v", got, err)
		}
	})
}

func TestSQLCipher_SanitizeKeyErrorAndSpecialPaths(t *testing.T) {
	secret := []byte("super-secret-synthetic-key-987654321!")
	leaked := errors.Join(ErrDatabaseUnrecognized, errors.New("something failed near "+string(secret)+" at offset 1"))
	sanitized := sanitizeKeyError(leaked, secret)
	if strings.Contains(sanitized.Error(), string(secret)) {
		t.Fatalf("sanitizeKeyError failed to redact secret: %v", sanitized)
	}
	if !strings.Contains(sanitized.Error(), "[REDACTED]") {
		t.Fatalf("expected [REDACTED] marker, got: %v", sanitized)
	}
	if !errors.Is(sanitized, ErrDatabaseUnrecognized) {
		t.Fatalf("sanitizeKeyError dropped sentinel ErrDatabaseUnrecognized: %v", sanitized)
	}

	// Paths containing spaces, #, ?, % must round-trip through Init and Open cleanly
	dir := filepath.Join(t.TempDir(), "dir with spaces #1 %20")
	dbPath := filepath.Join(dir, "blaze?log#test%.db")
	store := NewSQLiteStorage(dbPath, []byte("synthetic-master-key-32-bytes!!!"), secret)
	if err := store.Init(); err != nil {
		t.Fatalf("init special path: %v", err)
	}
	if err := store.Open(); err == nil {
		t.Fatal("expected error on second Open() of already-open store")
	}
	if err := store.Close(); err != nil {
		t.Fatalf("close special path: %v", err)
	}
	if store.dbKey != nil || store.masterKey != nil {
		t.Fatal("expected Close() to clear key slices")
	}
	reopen := NewSQLiteStorage(dbPath, []byte("synthetic-master-key-32-bytes!!!"), secret)
	if err := reopen.Open(); err != nil {
		t.Fatalf("open special path: %v", err)
	}
	_ = reopen.Close()

	// Database located inside a symlinked parent directory (e.g., macOS /var -> /private/var)
	// must work (xFullPathname returns SQLITE_OK_SYMLINK).
	realParent := filepath.Join(t.TempDir(), "realparent")
	if err := os.MkdirAll(realParent, 0o700); err != nil {
		t.Fatal(err)
	}
	linkParent := filepath.Join(t.TempDir(), "linkparent")
	if err := os.Symlink(realParent, linkParent); err == nil {
		symDirDB := filepath.Join(linkParent, "symparent.db")
		s := NewSQLiteStorage(symDirDB, []byte("synthetic-master-key-32-bytes!!!"), secret)
		if err := s.Init(); err != nil {
			t.Fatalf("init under symlinked parent dir: %v", err)
		}
		_ = s.Close()
		s2 := NewSQLiteStorage(symDirDB, []byte("synthetic-master-key-32-bytes!!!"), secret)
		if err := s2.Open(); err != nil {
			t.Fatalf("open under symlinked parent dir: %v", err)
		}
		_ = s2.Close()
	}
}

func TestSQLCipher_KeySetBeforeFirstRead(t *testing.T) {
	tmpDir := t.TempDir()
	dbPath := filepath.Join(tmpDir, "keyhook.db")
	key := []byte("synthetic-keyhook-32-bytes-long!")

	// Initialize encrypted DB
	store := NewSQLiteStorage(dbPath, []byte("synthetic-master-key-32-bytes!!!"), key)
	if err := store.Init(); err != nil {
		t.Fatalf("init: %v", err)
	}
	_ = store.Close()

	// Verify KeyHook runs BEFORE ConnectHook and BEFORE any page read
	var order []string
	drv := &sqlite3.SQLiteDriver{
		KeyHook: func(conn *sqlite3.SQLiteConn) error {
			order = append(order, "KeyHook")
			return conn.Key(key)
		},
		ConnectHook: func(conn *sqlite3.SQLiteConn) error {
			order = append(order, "ConnectHook")
			return nil
		},
	}
	dsn, err := buildSQLiteURI(dbPath, "rw")
	if err != nil {
		t.Fatal(err)
	}
	conn, err := drv.Open(dsn)
	if err != nil {
		t.Fatalf("drv.Open with KeyHook: %v", err)
	}
	_ = conn.Close()
	if len(order) != 2 || order[0] != "KeyHook" || order[1] != "ConnectHook" {
		t.Fatalf("unexpected hook order: %v", order)
	}

	// Setting the key only in ConnectHook (after internal PRAGMAs) must fail during Open.
	lateDrv := &sqlite3.SQLiteDriver{
		ConnectHook: func(conn *sqlite3.SQLiteConn) error {
			return conn.Key(key)
		},
	}
	if lateConn, err := lateDrv.Open(dsn); err == nil {
		_ = lateConn.Close()
		t.Fatal("expected late key in ConnectHook to fail during Open")
	} else {
		t.Logf("late key in ConnectHook rejected during Open as expected: %v", err)
	}
}

func TestSQLCipher_PlainSQLiteCannotReadAndMarkersAbsent(t *testing.T) {
	ctx := context.Background()
	tmpDir := t.TempDir()
	sqliteTmpDir := filepath.Join(tmpDir, "sqlitetmp")
	if err := os.MkdirAll(sqliteTmpDir, 0o700); err != nil {
		t.Fatalf("mkdir sqlitetmp: %v", err)
	}
	t.Setenv("SQLITE_TMPDIR", sqliteTmpDir)

	markerTable := "SYNTHETIC_TABLE_MARKER_88f1c9a0e4b2d713f509a2c6"
	markerWAL := "SYNTHETIC_WAL_ONLY_MARKER_99a4e7b1c2d8f034e612b8d4"
	markerTemp := "SYNTHETIC_TEMP_SORT_MARKER_77c3d5e9a1b4f208c631a9e2"

	// Positive control: prove markers ARE detectable in a plain SQLite file
	plainPath := filepath.Join(tmpDir, "plain.db")
	plainDB, err := sql.Open("sqlite3", "file:"+plainPath)
	if err != nil {
		t.Fatalf("open plain: %v", err)
	}
	if _, err := plainDB.ExecContext(ctx, "CREATE TABLE t (v TEXT); INSERT INTO t VALUES (?)", markerTable); err != nil {
		t.Fatalf("plain insert: %v", err)
	}
	_ = plainDB.Close()
	plainBytes, err := os.ReadFile(plainPath)
	if err != nil {
		t.Fatalf("read plain: %v", err)
	}
	if !bytes.Contains(plainBytes, sqlitePlainHeader) || !bytes.Contains(plainBytes, []byte(markerTable)) {
		t.Fatal("positive control failed: plain SQLite should contain header and marker")
	}

	// Encrypted DB
	encPath := filepath.Join(tmpDir, "encrypted.db")
	key := []byte("synthetic-enc-key-32-bytes-long!")
	store := NewSQLiteStorage(encPath, []byte("synthetic-master-key-32-bytes!!!"), key)
	if err := store.Init(); err != nil {
		t.Fatalf("init encrypted: %v", err)
	}

	// Insert main-table marker and checkpoint it into the main DB file
	if err := store.Users().Create(ctx, &models.User{
		ID:           uuid.New().String(),
		Username:     "u1",
		Email:        markerTable + "@synthetic.test",
		PasswordHash: "hash1",
		Role:         models.RoleAdmin,
		CreatedAt:    time.Now(),
		UpdatedAt:    time.Now(),
	}); err != nil {
		t.Fatalf("create user 1: %v", err)
	}
	var busy, logFrames, checkpointed int
	if err := store.db.QueryRowContext(ctx, "PRAGMA wal_checkpoint(TRUNCATE)").Scan(&busy, &logFrames, &checkpointed); err != nil {
		t.Fatalf("checkpoint: %v", err)
	}
	if busy != 0 || logFrames < 0 || checkpointed != logFrames {
		t.Fatalf("checkpoint incomplete: busy=%d log=%d checkpointed=%d", busy, logFrames, checkpointed)
	}
	// Disable auto-checkpoint so the next committed tx stays in the active WAL
	if _, err := store.db.ExecContext(ctx, "PRAGMA wal_autocheckpoint = 0"); err != nil {
		t.Fatalf("disable autocheckpoint: %v", err)
	}
	if err := store.Users().Create(ctx, &models.User{
		ID:           uuid.New().String(),
		Username:     "u2",
		Email:        markerWAL + "@synthetic.test",
		PasswordHash: "hash2",
		Role:         models.RoleOperator,
		CreatedAt:    time.Now(),
		UpdatedAt:    time.Now(),
	}); err != nil {
		t.Fatalf("create user 2 in WAL: %v", err)
	}

	// Force temp B-tree sort/temp table with markerTemp
	if _, err := store.db.ExecContext(ctx, "CREATE TEMP TABLE tmp_sort (x TEXT)"); err != nil {
		t.Fatalf("create temp table: %v", err)
	}
	for i := 0; i < 200; i++ {
		if _, err := store.db.ExecContext(ctx, "INSERT INTO tmp_sort VALUES (?)", markerTemp); err != nil {
			t.Fatalf("insert temp: %v", err)
		}
	}
	var cnt int
	if err := store.db.QueryRowContext(ctx, "SELECT count(*) FROM (SELECT x FROM tmp_sort ORDER BY x DESC)").Scan(&cnt); err != nil {
		t.Fatalf("sort temp: %v", err)
	}
	if cnt != 200 {
		t.Fatalf("expected 200 temp rows, got %d", cnt)
	}

	// While DB is open with active WAL, inspect DB, WAL, SHM, and temp dir
	walPath := encPath + "-wal"
	walInfo, err := os.Stat(walPath)
	if err != nil || walInfo.Size() == 0 {
		t.Fatalf("expected non-empty active WAL file, err=%v", err)
	}
	t.Logf("active WAL size = %d bytes", walInfo.Size())

	for _, f := range []string{encPath, walPath, encPath + "-shm"} {
		data, err := os.ReadFile(f)
		if err != nil {
			if os.IsNotExist(err) && strings.HasSuffix(f, "-shm") {
				continue
			}
			t.Fatalf("read %s: %v", f, err)
		}
		if bytes.Contains(data, sqlitePlainHeader) {
			t.Errorf("%s contains plaintext SQLite header", filepath.Base(f))
		}
		for _, m := range []string{markerTable, markerWAL, markerTemp} {
			if bytes.Contains(data, []byte(m)) {
				t.Errorf("%s contains plaintext marker %s", filepath.Base(f), m)
			}
		}
	}

	entries, err := os.ReadDir(sqliteTmpDir)
	if err != nil {
		t.Fatalf("readdir sqlitetmp: %v", err)
	}
	for _, e := range entries {
		data, _ := os.ReadFile(filepath.Join(sqliteTmpDir, e.Name()))
		for _, m := range []string{markerTable, markerWAL, markerTemp} {
			if bytes.Contains(data, []byte(m)) {
				t.Errorf("temp file %s contains plaintext marker", e.Name())
			}
		}
	}

	if err := store.Close(); err != nil {
		t.Fatalf("close encrypted: %v", err)
	}

	// Verify system plain sqlite3 CLI cannot read the encrypted file
	if sqlite3Bin, err := exec.LookPath("sqlite3"); err == nil {
		out, err := exec.CommandContext(ctx, sqlite3Bin, encPath, "SELECT count(*) FROM sqlite_schema;").CombinedOutput()
		if err == nil {
			t.Fatalf("plain sqlite3 unexpectedly read encrypted DB: output=%s", string(out))
		}
		t.Logf("plain sqlite3 rejected encrypted DB as expected: %s", strings.TrimSpace(string(out)))
	}

	// Reopen with right key and verify BOTH markers (table + WAL) are intact
	reopen := NewSQLiteStorage(encPath, []byte("synthetic-master-key-32-bytes!!!"), key)
	if err := reopen.Open(); err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer reopen.Close()
	u1, err := reopen.Users().GetByUsername(ctx, "u1")
	if err != nil || u1 == nil || !strings.Contains(u1.Email, markerTable) {
		t.Fatalf("u1 missing after reopen: %+v err=%v", u1, err)
	}
	u2, err := reopen.Users().GetByUsername(ctx, "u2")
	if err != nil || u2 == nil || !strings.Contains(u2.Email, markerWAL) {
		t.Fatalf("u2 (WAL) missing after reopen: %+v err=%v", u2, err)
	}
}

func TestSQLCipher_ExportFromPlainFileWithBoundAttachKey(t *testing.T) {
	ctx := context.Background()
	tmpDir := t.TempDir()
	plainPath := filepath.Join(tmpDir, "source-plain.db")
	encPath := filepath.Join(tmpDir, "exported-enc.db")

	trickyKey := []byte("synthetic'key;with\"special=chars+32B!")

	plainDB, err := sql.Open("sqlite3", "file:"+plainPath)
	if err != nil {
		t.Fatalf("open plain source: %v", err)
	}
	if err := runMigrations(plainDB); err != nil {
		t.Fatalf("migrate plain source: %v", err)
	}
	if _, err := plainDB.ExecContext(ctx, "PRAGMA user_version = 42; PRAGMA application_id = 123456;"); err != nil {
		t.Fatalf("set versions: %v", err)
	}
	if _, err := plainDB.ExecContext(ctx,
		"INSERT INTO users (id, username, email, password_hash, role, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?, ?)",
		"uid-export-1", "exportuser", "export@synthetic.test", "hash-export", "admin", time.Now(), time.Now(),
	); err != nil {
		t.Fatalf("insert plain user: %v", err)
	}

	if _, err := plainDB.ExecContext(ctx, "ATTACH DATABASE ? AS encrypted KEY ?", encPath, string(trickyKey)); err != nil {
		t.Fatalf("ATTACH with bound KEY parameter failed: %v", err)
	}
	if _, err := plainDB.ExecContext(ctx, "SELECT sqlcipher_export('encrypted')"); err != nil {
		t.Fatalf("sqlcipher_export failed: %v", err)
	}
	if _, err := plainDB.ExecContext(ctx, "PRAGMA encrypted.user_version = 42; PRAGMA encrypted.application_id = 123456;"); err != nil {
		t.Fatalf("copy versions: %v", err)
	}
	if _, err := plainDB.ExecContext(ctx, "DETACH DATABASE encrypted"); err != nil {
		t.Fatalf("DETACH failed: %v", err)
	}
	if err := plainDB.Close(); err != nil {
		t.Fatalf("close plain: %v", err)
	}

	raw, err := os.ReadFile(encPath)
	if err != nil {
		t.Fatalf("read exported: %v", err)
	}
	if bytes.Contains(raw, sqlitePlainHeader) {
		t.Fatal("exported DB still has plaintext SQLite header")
	}

	store := NewSQLiteStorage(encPath, []byte("synthetic-master-key-32-bytes!!!"), trickyKey)
	if err := store.Open(); err != nil {
		t.Fatalf("open exported DB: %v", err)
	}
	defer store.Close()

	var uv, appID int
	if err := store.db.QueryRowContext(ctx, "PRAGMA user_version").Scan(&uv); err != nil || uv != 42 {
		t.Fatalf("user_version=%d err=%v, want 42", uv, err)
	}
	if err := store.db.QueryRowContext(ctx, "PRAGMA application_id").Scan(&appID); err != nil || appID != 123456 {
		t.Fatalf("application_id=%d err=%v, want 123456", appID, err)
	}
	var ic string
	if err := store.db.QueryRowContext(ctx, "PRAGMA integrity_check").Scan(&ic); err != nil || ic != "ok" {
		t.Fatalf("integrity_check=%q err=%v", ic, err)
	}
	cicRows, err := store.db.QueryContext(ctx, "PRAGMA cipher_integrity_check")
	if err != nil {
		t.Fatalf("cipher_integrity_check: %v", err)
	}
	defer cicRows.Close()
	if cicRows.Next() {
		var msg string
		_ = cicRows.Scan(&msg)
		t.Fatalf("cipher_integrity_check reported error: %s", msg)
	}
	if err := cicRows.Err(); err != nil {
		t.Fatalf("cipher_integrity_check rows error: %v", err)
	}
	fkRows, err := store.db.QueryContext(ctx, "PRAGMA foreign_key_check")
	if err != nil {
		t.Fatalf("foreign_key_check: %v", err)
	}
	defer fkRows.Close()
	if fkRows.Next() {
		t.Fatal("foreign_key_check reported violation")
	}
	if err := fkRows.Err(); err != nil {
		t.Fatalf("foreign_key_check rows error: %v", err)
	}

	u, err := store.Users().GetByUsername(ctx, "exportuser")
	if err != nil || u == nil || u.Email != "export@synthetic.test" {
		t.Fatalf("exported user mismatch: %+v err=%v", u, err)
	}
}

func TestSQLCipher_Reconnects(t *testing.T) {
	store, cleanup := setupTestDB(t)
	defer cleanup()

	store.db.SetMaxIdleConns(0)
	ctx := context.Background()

	for i := 0; i < 5; i++ {
		var fk int
		if err := store.db.QueryRowContext(ctx, "PRAGMA foreign_keys").Scan(&fk); err != nil {
			t.Fatalf("reconnect %d PRAGMA foreign_keys: %v", i, err)
		}
		if fk != 1 {
			t.Fatalf("reconnect %d expected foreign_keys=1, got %d", i, fk)
		}
		var jm string
		if err := store.db.QueryRowContext(ctx, "PRAGMA journal_mode").Scan(&jm); err != nil {
			t.Fatalf("reconnect %d PRAGMA journal_mode: %v", i, err)
		}
		if !strings.EqualFold(jm, "wal") {
			t.Fatalf("reconnect %d expected wal, got %q", i, jm)
		}
		var cnt int
		if err := store.db.QueryRowContext(ctx, "SELECT count(*) FROM schema_migrations").Scan(&cnt); err != nil {
			t.Fatalf("reconnect %d query: %v", i, err)
		}
		if cnt == 0 {
			t.Fatalf("reconnect %d expected migrations > 0", i)
		}
	}
}

func TestSQLCipher_TwoConnectionsConcurrently(t *testing.T) {
	tmpDir := t.TempDir()
	dbPath := filepath.Join(tmpDir, "concurrent.db")
	masterKey := []byte("synthetic-master-key-32-bytes!!!")
	dbKey := []byte("synthetic-concurrent-key-32bytes")

	s1 := NewSQLiteStorage(dbPath, masterKey, dbKey)
	if err := s1.Init(); err != nil {
		t.Fatalf("init s1: %v", err)
	}
	defer s1.Close()

	s2 := NewSQLiteStorage(dbPath, masterKey, dbKey)
	if err := s2.Open(); err != nil {
		t.Fatalf("open s2 while s1 open: %v", err)
	}
	defer s2.Close()

	ctx := context.Background()
	var wg sync.WaitGroup
	errCh := make(chan error, 40)

	// Connection 1 writes projects while Connection 2 concurrently reads and writes its own projects
	wg.Add(2)
	go func() {
		defer wg.Done()
		for i := 0; i < 15; i++ {
			p := models.NewProject("c1-"+uuid.NewString()[:8], "from conn 1")
			p.ID = uuid.NewString()
			if err := s1.Projects().Create(ctx, p); err != nil {
				errCh <- err
				return
			}
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < 15; i++ {
			if _, err := s2.Projects().List(ctx); err != nil {
				errCh <- err
				return
			}
			p := models.NewProject("c2-"+uuid.NewString()[:8], "from conn 2")
			p.ID = uuid.NewString()
			if err := s2.Projects().Create(ctx, p); err != nil {
				errCh <- err
				return
			}
		}
	}()
	wg.Wait()
	close(errCh)

	for err := range errCh {
		t.Fatalf("concurrent encrypted DB access failed: %v", err)
	}

	projects, err := s1.Projects().List(ctx)
	if err != nil {
		t.Fatalf("list projects: %v", err)
	}
	if len(projects) != 30 {
		t.Fatalf("expected 30 projects from both connections, got %d", len(projects))
	}
}

func TestSQLCipher_DamagedPageDetected(t *testing.T) {
	tmpDir := t.TempDir()
	dbPath := filepath.Join(tmpDir, "damaged.db")
	key := []byte("synthetic-damage-key-32-bytes!!!")

	store := NewSQLiteStorage(dbPath, []byte("synthetic-master-key-32-bytes!!!"), key)
	if err := store.Init(); err != nil {
		t.Fatalf("init: %v", err)
	}
	ctx := context.Background()
	for i := 0; i < 50; i++ {
		if err := store.Users().Create(ctx, &models.User{
			ID:           uuid.New().String(),
			Username:     "dmg-" + uuid.New().String()[:8],
			Email:        uuid.New().String() + "@synthetic.test",
			PasswordHash: strings.Repeat("h", 60),
			Role:         models.RoleViewer,
			CreatedAt:    time.Now(),
			UpdatedAt:    time.Now(),
		}); err != nil {
			t.Fatalf("create user %d: %v", i, err)
		}
	}
	var busy, logFrames, checkpointed int
	if err := store.db.QueryRowContext(ctx, "PRAGMA wal_checkpoint(TRUNCATE)").Scan(&busy, &logFrames, &checkpointed); err != nil {
		t.Fatalf("checkpoint: %v", err)
	}
	if busy != 0 || logFrames < 0 || checkpointed != logFrames {
		t.Fatalf("checkpoint incomplete: busy=%d log=%d checkpointed=%d", busy, logFrames, checkpointed)
	}
	if err := store.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}

	data, err := os.ReadFile(dbPath)
	if err != nil {
		t.Fatalf("read db: %v", err)
	}
	if len(data) < 8192 {
		t.Fatalf("expected db >= 2 pages, got %d bytes", len(data))
	}
	data[4096+100] ^= 0xFF
	if err := os.WriteFile(dbPath, data, 0o600); err != nil {
		t.Fatalf("write damaged db: %v", err)
	}

	reopen := NewSQLiteStorage(dbPath, []byte("synthetic-master-key-32-bytes!!!"), key)
	if err := reopen.Open(); err != nil {
		t.Logf("damaged page detected at Open(): %v", err)
		return
	}
	defer reopen.Close()

	rows, err := reopen.db.QueryContext(ctx, "PRAGMA cipher_integrity_check")
	if err != nil {
		t.Logf("damaged page detected by cipher_integrity_check error: %v", err)
		return
	}
	defer rows.Close()
	var findings []string
	for rows.Next() {
		var msg string
		if err := rows.Scan(&msg); err != nil {
			t.Logf("damaged page detected by cipher_integrity_check scan error: %v", err)
			return
		}
		findings = append(findings, msg)
	}
	if err := rows.Err(); err != nil {
		t.Logf("damaged page detected by cipher_integrity_check iteration error: %v", err)
		return
	}
	if len(findings) == 0 {
		t.Fatal("expected PRAGMA cipher_integrity_check to detect damaged page 2, got 0 findings")
	}
	t.Logf("damaged page detected by cipher_integrity_check: %v", findings)
}

func TestSQLCipher_KeyErrorIsNeverNil(t *testing.T) {
	db := sql.OpenDB(&sqlCipherConnector{dsn: ":memory:", drv: &sqlite3.SQLiteDriver{}})
	defer db.Close()
	conn, err := db.Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if err := conn.Raw(func(c any) error { return c.(*sqlite3.SQLiteConn).KeyV2("no-such-schema", []byte(testKeyV1)) }); err == nil {
		t.Fatal("a key that was not applied is reported as applied")
	}
}
