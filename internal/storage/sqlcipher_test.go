package storage

import (
	"bytes"
	"context"
	"database/sql"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/mattn/go-sqlite3"

	"github.com/good-yellow-bee/blazelog/internal/models"
)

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
	for _, want := range []string{"HAS_CODEC", "TEMP_STORE=3"} {
		if !opts[want] {
			t.Errorf("missing required compile option %s", want)
		}
	}
}

func TestSQLCipher_WrongMissingRightKey(t *testing.T) {
	tmpDir := t.TempDir()
	dbPath := filepath.Join(tmpDir, "keys.db")
	masterKey := []byte("synthetic-master-key-32-bytes!!!")
	rightKey := []byte("synthetic-right-db-key-32-bytes!")
	wrongKey := []byte("synthetic-wrong-db-key-32-bytes!")

	// Create and populate with right key
	store := NewSQLiteStorage(dbPath, masterKey, rightKey)
	if err := store.Open(); err != nil {
		t.Fatalf("open with right key: %v", err)
	}
	if err := store.Migrate(); err != nil {
		t.Fatalf("migrate: %v", err)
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

	// Missing key must fail
	noKeyStore := NewSQLiteStorage(dbPath, masterKey, nil)
	if err := noKeyStore.Open(); err == nil {
		noKeyStore.Close()
		t.Fatal("expected error with missing key, got nil")
	}

	// Wrong key must fail
	wrongStore := NewSQLiteStorage(dbPath, masterKey, wrongKey)
	if err := wrongStore.Open(); err == nil {
		wrongStore.Close()
		t.Fatal("expected error with wrong key, got nil")
	}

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

func TestSQLCipher_KeySetBeforeFirstRead(t *testing.T) {
	tmpDir := t.TempDir()
	dbPath := filepath.Join(tmpDir, "keyhook.db")
	key := []byte("synthetic-keyhook-32-bytes-long!")

	// Create encrypted DB
	store := NewSQLiteStorage(dbPath, []byte("synthetic-master-key-32-bytes!!!"), key)
	if err := store.Open(); err != nil {
		t.Fatalf("open: %v", err)
	}
	if err := store.Migrate(); err != nil {
		t.Fatalf("migrate: %v", err)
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
	conn, err := drv.Open("file:" + dbPath)
	if err != nil {
		t.Fatalf("drv.Open with KeyHook: %v", err)
	}
	_ = conn.Close()
	if len(order) != 2 || order[0] != "KeyHook" || order[1] != "ConnectHook" {
		t.Fatalf("unexpected hook order: %v", order)
	}

	// Setting the key only in ConnectHook (too late: after go-sqlite3's internal PRAGMAs)
	// MUST fail with "file is not a database", proving KeyHook is required before the first read.
	lateDrv := &sqlite3.SQLiteDriver{
		ConnectHook: func(conn *sqlite3.SQLiteConn) error {
			return conn.Key(key)
		},
	}
	if lateConn, err := lateDrv.Open("file:" + dbPath); err == nil {
		_ = lateConn.Close()
		t.Fatal("expected late key in ConnectHook to fail during Open")
	} else {
		t.Logf("late key in ConnectHook rejected during Open as expected: %v", err)
	}
}

func TestSQLCipher_PlainSQLiteCannotReadAndMarkersAbsent(t *testing.T) {
	tmpDir := t.TempDir()
	sqliteTmpDir := filepath.Join(tmpDir, "sqlitetmp")
	if err := os.MkdirAll(sqliteTmpDir, 0o700); err != nil {
		t.Fatalf("mkdir sqlitetmp: %v", err)
	}
	t.Setenv("SQLITE_TMPDIR", sqliteTmpDir)

	markerTable := "SYNTHETIC_TABLE_MARKER_88f1c9a0e4b2d713f509a2c6"
	markerWAL := "SYNTHETIC_WAL_ONLY_MARKER_99a4e7b1c2d8f034e612b8d4"
	markerTemp := "SYNTHETIC_TEMP_SORT_MARKER_77c3d5e9a1b4f208c631a9e2"
	sqliteHeader := []byte("SQLite format 3\x00")

	// Positive control: prove markers ARE detectable in a plain SQLite file
	plainPath := filepath.Join(tmpDir, "plain.db")
	plainDB, err := sql.Open("sqlite3", "file:"+plainPath)
	if err != nil {
		t.Fatalf("open plain: %v", err)
	}
	if _, err := plainDB.Exec("CREATE TABLE t (v TEXT); INSERT INTO t VALUES (?)", markerTable); err != nil {
		t.Fatalf("plain insert: %v", err)
	}
	_ = plainDB.Close()
	plainBytes, err := os.ReadFile(plainPath)
	if err != nil {
		t.Fatalf("read plain: %v", err)
	}
	if !bytes.Contains(plainBytes, sqliteHeader) || !bytes.Contains(plainBytes, []byte(markerTable)) {
		t.Fatal("positive control failed: plain SQLite should contain header and marker")
	}

	// Encrypted DB
	encPath := filepath.Join(tmpDir, "encrypted.db")
	key := []byte("synthetic-enc-key-32-bytes-long!")
	store := NewSQLiteStorage(encPath, []byte("synthetic-master-key-32-bytes!!!"), key)
	if err := store.Open(); err != nil {
		t.Fatalf("open encrypted: %v", err)
	}
	if err := store.Migrate(); err != nil {
		t.Fatalf("migrate encrypted: %v", err)
	}
	ctx := context.Background()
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
	if _, err := store.db.ExecContext(ctx, "PRAGMA wal_checkpoint(TRUNCATE)"); err != nil {
		t.Fatalf("checkpoint: %v", err)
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

	// While DB is open with active WAL, inspect DB, WAL, SHM, and temp dir!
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
		if bytes.Contains(data, sqliteHeader) {
			t.Errorf("%s contains plaintext SQLite header!", filepath.Base(f))
		}
		for _, m := range []string{markerTable, markerWAL, markerTemp} {
			if bytes.Contains(data, []byte(m)) {
				t.Errorf("%s contains plaintext marker %s!", filepath.Base(f), m)
			}
		}
	}

	// Verify no temp files leaked into SQLITE_TMPDIR
	entries, err := os.ReadDir(sqliteTmpDir)
	if err != nil {
		t.Fatalf("readdir sqlitetmp: %v", err)
	}
	for _, e := range entries {
		data, _ := os.ReadFile(filepath.Join(sqliteTmpDir, e.Name()))
		for _, m := range []string{markerTable, markerWAL, markerTemp} {
			if bytes.Contains(data, []byte(m)) {
				t.Errorf("temp file %s contains plaintext marker!", e.Name())
			}
		}
	}

	if err := store.Close(); err != nil {
		t.Fatalf("close encrypted: %v", err)
	}

	// Verify system plain sqlite3 CLI cannot read the encrypted file
	if sqlite3Bin, err := exec.LookPath("sqlite3"); err == nil {
		out, err := exec.Command(sqlite3Bin, encPath, "SELECT count(*) FROM sqlite_schema;").CombinedOutput()
		if err == nil {
			t.Fatalf("plain sqlite3 unexpectedly read encrypted DB! output=%s", string(out))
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
	tmpDir := t.TempDir()
	plainPath := filepath.Join(tmpDir, "source-plain.db")
	encPath := filepath.Join(tmpDir, "exported-enc.db")

	// Include quotes and semicolons in key to prove bound parameter safety (no SQL injection)
	trickyKey := []byte("synthetic'key;with\"special=chars+32B!")

	// Create plain SQLite source DB with BlazeLog schema + user_version + application_id
	plainDB, err := sql.Open("sqlite3", "file:"+plainPath)
	if err != nil {
		t.Fatalf("open plain source: %v", err)
	}
	if err := runMigrations(plainDB); err != nil {
		t.Fatalf("migrate plain source: %v", err)
	}
	if _, err := plainDB.Exec("PRAGMA user_version = 42; PRAGMA application_id = 123456;"); err != nil {
		t.Fatalf("set versions: %v", err)
	}
	if _, err := plainDB.Exec(
		"INSERT INTO users (id, username, email, password_hash, role, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?, ?)",
		"uid-export-1", "exportuser", "export@synthetic.test", "hash-export", "admin", time.Now(), time.Now(),
	); err != nil {
		t.Fatalf("insert plain user: %v", err)
	}

	// Export using ATTACH DATABASE ? AS encrypted KEY ? with bound parameters!
	if _, err := plainDB.Exec("ATTACH DATABASE ? AS encrypted KEY ?", encPath, string(trickyKey)); err != nil {
		t.Fatalf("ATTACH with bound KEY parameter failed: %v", err)
	}
	if _, err := plainDB.Exec("SELECT sqlcipher_export('encrypted')"); err != nil {
		t.Fatalf("sqlcipher_export failed: %v", err)
	}
	if _, err := plainDB.Exec("PRAGMA encrypted.user_version = 42; PRAGMA encrypted.application_id = 123456;"); err != nil {
		t.Fatalf("copy versions: %v", err)
	}
	if _, err := plainDB.Exec("DETACH DATABASE encrypted"); err != nil {
		t.Fatalf("DETACH failed: %v", err)
	}
	if err := plainDB.Close(); err != nil {
		t.Fatalf("close plain: %v", err)
	}

	// Verify exported file has no plaintext header
	raw, err := os.ReadFile(encPath)
	if err != nil {
		t.Fatalf("read exported: %v", err)
	}
	if bytes.Contains(raw, []byte("SQLite format 3\x00")) {
		t.Fatal("exported DB still has plaintext SQLite header!")
	}

	// Open exported DB with SQLiteStorage using trickyKey
	store := NewSQLiteStorage(encPath, []byte("synthetic-master-key-32-bytes!!!"), trickyKey)
	if err := store.Open(); err != nil {
		t.Fatalf("open exported DB: %v", err)
	}
	defer store.Close()

	ctx := context.Background()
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
	fkRows, err := store.db.QueryContext(ctx, "PRAGMA foreign_key_check")
	if err != nil {
		t.Fatalf("foreign_key_check: %v", err)
	}
	defer fkRows.Close()
	if fkRows.Next() {
		t.Fatal("foreign_key_check reported violation")
	}

	u, err := store.Users().GetByUsername(ctx, "exportuser")
	if err != nil || u == nil || u.Email != "export@synthetic.test" {
		t.Fatalf("exported user mismatch: %+v err=%v", u, err)
	}
}

func TestSQLCipher_Reconnects(t *testing.T) {
	store, cleanup := setupTestDB(t)
	defer cleanup()

	// Force a new physical connection on every query by setting max idle to 0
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
		var cnt int
		if err := store.db.QueryRowContext(ctx, "SELECT count(*) FROM schema_migrations").Scan(&cnt); err != nil {
			t.Fatalf("reconnect %d query: %v", i, err)
		}
		if cnt == 0 {
			t.Fatalf("reconnect %d expected migrations > 0", i)
		}
	}
}

func TestSQLCipher_DamagedPageDetected(t *testing.T) {
	tmpDir := t.TempDir()
	dbPath := filepath.Join(tmpDir, "damaged.db")
	key := []byte("synthetic-damage-key-32-bytes!!!")

	store := NewSQLiteStorage(dbPath, []byte("synthetic-master-key-32-bytes!!!"), key)
	if err := store.Open(); err != nil {
		t.Fatalf("open: %v", err)
	}
	if err := store.Migrate(); err != nil {
		t.Fatalf("migrate: %v", err)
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
	if _, err := store.db.ExecContext(ctx, "PRAGMA wal_checkpoint(TRUNCATE)"); err != nil {
		t.Fatalf("checkpoint: %v", err)
	}
	if err := store.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}

	// Flip a byte in page 2 (page size 4096)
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

	// Reopen and verify cipher_integrity_check detects the damaged page!
	reopen := NewSQLiteStorage(dbPath, []byte("synthetic-master-key-32-bytes!!!"), key)
	if err := reopen.Open(); err != nil {
		// Opening itself might fail if page 2 is needed; that also proves detection!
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
		if err := rows.Scan(&msg); err == nil {
			findings = append(findings, msg)
		}
	}
	if len(findings) == 0 {
		t.Fatal("expected PRAGMA cipher_integrity_check to detect damaged page 2, got 0 findings")
	}
	t.Logf("damaged page detected by cipher_integrity_check: %v", findings)
}
