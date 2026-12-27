package storage

import (
	"bytes"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/mattn/go-sqlite3"

	"github.com/good-yellow-bee/blazelog/internal/models"
	"github.com/good-yellow-bee/blazelog/internal/security"
)

const (
	testMasterKey = "SYNTHETIC_MASTER_KEY_DO_NOT_LEAK_32B!!"
	testKeyV1     = "SYNTHETIC_DB_KEY_V1_DO_NOT_LEAK_32B!!"
	testKeyV2     = "SYNTHETIC_DB_KEY_V2_DO_NOT_LEAK_32B!!"
	testBackupKey = "SYNTHETIC_BKP_KEY_DO_NOT_LEAK_32B!!!!"
	testRowSecret = "SYNTHETIC_CELL_SENTINEL_NEVER_LOG_9f8e7d"
)

// createRichPlainDB builds a plain SQLite database at dbPath at schemaVersion (1..len(migrations))
// populated with every table present at that version, diverse SQLite storage classes, SSH
// credentials encrypted with masterKey, and (when leaveActiveWAL is true) a committed row existing
// solely in -wal plus a rolled-back row.
func createRichPlainDB(t *testing.T, dbPath string, schemaVersion int, leaveActiveWAL bool) {
	t.Helper()
	ctx := context.Background()

	db, err := sql.Open("sqlite3", "file:"+dbPath)
	if err != nil {
		t.Fatalf("open plain db: %v", err)
	}
	db.SetMaxOpenConns(1)
	defer db.Close()

	if _, err := db.ExecContext(ctx, "PRAGMA auto_vacuum = FULL"); err != nil {
		t.Fatalf("set auto_vacuum: %v", err)
	}
	if _, err := db.ExecContext(ctx, "PRAGMA foreign_keys = ON"); err != nil {
		t.Fatalf("enable fk: %v", err)
	}
	if _, err := db.ExecContext(ctx, `
		CREATE TABLE IF NOT EXISTS schema_migrations (
			version INTEGER PRIMARY KEY,
			name TEXT NOT NULL,
			applied_at DATETIME NOT NULL
		)
	`); err != nil {
		t.Fatalf("create schema_migrations: %v", err)
	}
	for _, m := range migrations {
		if m.Version > schemaVersion {
			break
		}
		if _, err := db.ExecContext(ctx, m.Up); err != nil {
			t.Fatalf("apply migration %d: %v", m.Version, err)
		}
		if _, err := db.ExecContext(ctx,
			"INSERT INTO schema_migrations (version, name, applied_at) VALUES (?, ?, ?)",
			m.Version, m.Name, "2026-12-26 10:00:00+00:00",
		); err != nil {
			t.Fatalf("record migration %d: %v", m.Version, err)
		}
	}

	if _, err := db.ExecContext(ctx, "PRAGMA user_version = 77; PRAGMA application_id = 987654;"); err != nil {
		t.Fatalf("set pragmas: %v", err)
	}

	// Populate v1 tables including NULL, TEXT, non-canonical DATETIME text, INTEGER, BLOB with NUL bytes, composite PK.
	if _, err := db.ExecContext(ctx,
		"INSERT INTO users (id, username, email, password_hash, role, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?, ?)",
		"user-1", "alice", testRowSecret+"@synthetic.test", "$2a$12$synthetichashvalue1", "admin",
		"2026-12-26T10:15:30.123456Z", "not-a-canonical-date-string",
	); err != nil {
		t.Fatalf("insert user-1: %v", err)
	}
	if _, err := db.ExecContext(ctx,
		"INSERT INTO users (id, username, email, password_hash, role, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?, ?)",
		"user-2", "bob", "bob@synthetic.test", "$2a$12$synthetichashvalue2", "operator",
		"2026-12-26 11:00:00+01:00", "2026-12-26 11:00:00+01:00",
	); err != nil {
		t.Fatalf("insert user-2: %v", err)
	}
	if _, err := db.ExecContext(ctx,
		"INSERT INTO projects (id, name, description, created_at, updated_at) VALUES (?, ?, ?, ?, ?)",
		"proj-1", "shop-alpha", "alpha desc", "2026-12-26T10:00:00Z", "2026-12-26T10:00:00Z",
	); err != nil {
		t.Fatalf("insert proj-1: %v", err)
	}
	if _, err := db.ExecContext(ctx,
		"INSERT INTO projects (id, name, description, created_at, updated_at) VALUES (?, ?, ?, ?, ?)",
		"proj-2", "shop-beta", nil, "2026-12-26T10:00:00Z", "2026-12-26T10:00:00Z",
	); err != nil {
		t.Fatalf("insert proj-2: %v", err)
	}
	// Composite PK project_users
	for _, pu := range [][3]string{
		{"proj-1", "user-1", "admin"},
		{"proj-1", "user-2", "operator"},
		{"proj-2", "user-1", "viewer"},
	} {
		if _, err := db.ExecContext(ctx,
			"INSERT INTO project_users (project_id, user_id, role) VALUES (?, ?, ?)",
			pu[0], pu[1], pu[2],
		); err != nil {
			t.Fatalf("insert project_users: %v", err)
		}
	}
	if _, err := db.ExecContext(ctx,
		`INSERT INTO alerts (id, name, description, type, condition_json, severity, window_ns, cooldown_ns, notify_json, enabled, project_id, created_at, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		"alert-1", "high-5xx", nil, "threshold", `{"threshold":10}`, "high", int64(60e9), int64(300e9), `["email"]`, 1, "proj-1",
		"2026-12-26T10:00:00Z", "2026-12-26T10:00:00Z",
	); err != nil {
		t.Fatalf("insert alert-1: %v", err)
	}

	// Encrypted SSH credentials stored with BLAZELOG_MASTER_KEY + raw binary BLOB row + NULL credentials row.
	sshPlain := []byte(`{"password":"synthetic-ssh-password-42","key_passphrase":"synthetic-passphrase"}`)
	encCreds, err := security.Encrypt(sshPlain, []byte(testMasterKey))
	if err != nil {
		t.Fatalf("encrypt ssh creds: %v", err)
	}
	encCredsJSON, err := json.Marshal(encCreds)
	if err != nil {
		t.Fatalf("marshal ssh creds: %v", err)
	}
	if _, err := db.ExecContext(ctx,
		`INSERT INTO connections (id, name, type, host, port, user, credentials_encrypted, status, last_tested_at, project_id, created_at, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		"conn-1", "prod-ssh", "ssh", "127.0.0.1", 2222, "deploy", encCredsJSON, "ok", "2026-12-26T10:05:00Z", "proj-1",
		"2026-12-26T10:00:00Z", "2026-12-26T10:00:00Z",
	); err != nil {
		t.Fatalf("insert conn-1: %v", err)
	}
	if _, err := db.ExecContext(ctx,
		`INSERT INTO connections (id, name, type, host, port, user, credentials_encrypted, status, last_tested_at, project_id, created_at, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		"conn-2", "local-no-creds", "local", nil, nil, nil, nil, "unknown", nil, nil,
		"2026-12-26T10:00:00Z", "2026-12-26T10:00:00Z",
	); err != nil {
		t.Fatalf("insert conn-2: %v", err)
	}

	if schemaVersion >= 2 {
		if _, err := db.ExecContext(ctx,
			`INSERT INTO refresh_tokens (id, user_id, token_hash, expires_at, created_at, revoked, revoked_at)
			 VALUES (?, ?, ?, ?, ?, ?, ?)`,
			"rt-1", "user-1", "sha256-synthetic-token-hash", "2027-01-01T00:00:00Z", "2026-12-26T10:00:00Z", 0, nil,
		); err != nil {
			t.Fatalf("insert refresh_tokens: %v", err)
		}
	}
	if schemaVersion >= 3 {
		if _, err := db.ExecContext(ctx,
			`INSERT INTO alert_history (id, alert_id, alert_name, severity, message, matched_logs, notified_at, project_id, created_at)
			 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			"ah-1", "alert-1", "high-5xx", "high", "synthetic alert message", 42, "2026-12-26T10:10:00Z", "proj-1", "2026-12-26T10:10:00Z",
		); err != nil {
			t.Fatalf("insert alert_history: %v", err)
		}
	}
	if schemaVersion >= 4 {
		if _, err := db.ExecContext(ctx,
			`INSERT INTO agents (id, name, key_hash, created_at, updated_at) VALUES (?, ?, ?, ?, ?)`,
			"agent-1", "shop-node-1", "sha256-synthetic-agent-key-hash", "2026-12-26T10:00:00Z", "2026-12-26T10:00:00Z",
		); err != nil {
			t.Fatalf("insert agents: %v", err)
		}
		if _, err := db.ExecContext(ctx,
			`INSERT INTO agent_projects (agent_id, project_id) VALUES (?, ?), (?, ?)`,
			"agent-1", "proj-1", "agent-1", "proj-2",
		); err != nil {
			t.Fatalf("insert agent_projects: %v", err)
		}
	}

	if !leaveActiveWAL {
		return
	}

	// Switch to WAL, checkpoint base data, disable autocheckpoint, then commit one WAL-only user
	// and roll back another user, closing without checkpointing so -wal holds them.
	if _, err := db.ExecContext(ctx, "PRAGMA journal_mode = WAL"); err != nil {
		t.Fatalf("enable WAL: %v", err)
	}
	if _, err := db.ExecContext(ctx, "PRAGMA wal_checkpoint(TRUNCATE)"); err != nil {
		t.Fatalf("checkpoint base: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("close base db: %v", err)
	}

	dsn, err := buildSQLiteURI(dbPath, "rw")
	if err != nil {
		t.Fatal(err)
	}
	drv := &sqlite3.SQLiteDriver{
		KeyHook: func(conn *sqlite3.SQLiteConn) error {
			return conn.SetNoCkptOnClose(true)
		},
		ConnectHook: func(conn *sqlite3.SQLiteConn) error {
			_, err := conn.Exec("PRAGMA wal_autocheckpoint = 0", nil)
			return err
		},
	}
	walDB := sql.OpenDB(&sqlCipherConnector{dsn: dsn, drv: drv})
	walDB.SetMaxOpenConns(1)
	if _, err := walDB.ExecContext(ctx,
		"INSERT INTO users (id, username, email, password_hash, role, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?, ?)",
		"user-wal-committed", "wal_committed", "wal-committed@synthetic.test", "$2a$12$walhash", "viewer",
		"2026-12-26T12:00:00Z", "2026-12-26T12:00:00Z",
	); err != nil {
		_ = walDB.Close()
		t.Fatalf("insert WAL committed user: %v", err)
	}
	tx, err := walDB.BeginTx(ctx, nil)
	if err != nil {
		_ = walDB.Close()
		t.Fatalf("begin rollback tx: %v", err)
	}
	if _, err := tx.ExecContext(ctx,
		"INSERT INTO users (id, username, email, password_hash, role, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?, ?)",
		"user-wal-rolledback", "wal_rolledback", "wal-rolledback@synthetic.test", "$2a$12$rbhash", "viewer",
		"2026-12-26T12:01:00Z", "2026-12-26T12:01:00Z",
	); err != nil {
		_ = tx.Rollback()
		_ = walDB.Close()
		t.Fatalf("insert rolled back user: %v", err)
	}
	if err := tx.Rollback(); err != nil {
		_ = walDB.Close()
		t.Fatalf("rollback tx: %v", err)
	}
	if err := walDB.Close(); err != nil {
		t.Fatalf("close walDB: %v", err)
	}

	walInfo, err := os.Stat(dbPath + "-wal")
	if err != nil || walInfo.Size() == 0 {
		t.Fatalf("expected non-empty active -wal file, err=%v", err)
	}
}

func assertNoSecretsOrValuesInDir(t *testing.T, dir string, forbidden ...string) {
	t.Helper()
	err := filepath.Walk(dir, func(p string, info os.FileInfo, err error) error {
		if err != nil || info.IsDir() {
			return err
		}
		if !strings.HasSuffix(p, ".json") && !strings.HasSuffix(p, ".log") {
			return nil
		}
		data, rerr := os.ReadFile(p)
		if rerr != nil {
			return rerr
		}
		for _, secret := range forbidden {
			if secret != "" && bytes.Contains(data, []byte(secret)) {
				t.Errorf("forbidden secret/value %q leaked into %s", secret, p)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk %s: %v", dir, err)
	}
}

func TestDBConvert_FullContentComparisonWALAndSSH(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("offline conversion is refused on Windows; tested separately")
	}
	ctx := context.Background()
	root := t.TempDir()
	dbDir := filepath.Join(root, "db")
	backupDir := filepath.Join(root, "backup")
	workDir := filepath.Join(root, "work")
	if err := os.MkdirAll(dbDir, 0o700); err != nil {
		t.Fatal(err)
	}

	dbPath := filepath.Join(dbDir, "blazelog.db")
	createRichPlainDB(t, dbPath, len(migrations), true)

	// Confirm plain DB is refused by normal Open() before conversion.
	preOpen := NewSQLiteStorage(dbPath, []byte(testMasterKey), []byte(testKeyV1))
	if err := preOpen.Open(); !errors.Is(err, ErrDatabasePlaintext) {
		_ = preOpen.Close()
		t.Fatalf("expected ErrDatabasePlaintext before conversion, got %v", err)
	}

	res, err := ConvertDatabase(ctx, &ConvertOptions{
		DBPath:    dbPath,
		BackupDir: backupDir,
		WorkDir:   workDir,
		KeyID:     "v1",
		NewDBKey:  []byte(testKeyV1),
		BackupKey: []byte(testBackupKey),
		MasterKey: []byte(testMasterKey),
	})
	if err != nil {
		t.Fatalf("ConvertDatabase failed: %v", err)
	}
	if res.SchemaVersion != len(migrations) {
		t.Fatalf("schema_version=%d, want %d", res.SchemaVersion, len(migrations))
	}
	if res.SSHCredentialsChecked != 1 {
		t.Fatalf("ssh_creds_checked=%d, want 1", res.SSHCredentialsChecked)
	}
	if res.TableCounts["users"] != 3 {
		t.Fatalf("users count=%d, want 3 (2 base + 1 WAL committed)", res.TableCounts["users"])
	}

	// Ensure no active operation marker remains, backup dir is intact (never auto-deleted),
	// and zero secrets/cell values appear in any JSON state/manifest/audit file.
	if _, err := os.Lstat(opStateMarkerPath(dbPath)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected operation marker removed after completion, got err=%v", err)
	}
	if _, err := os.Stat(filepath.Join(backupDir, backupManifestName)); err != nil {
		t.Fatalf("expected cold backup manifest retained in %s: %v", backupDir, err)
	}
	assertNoSecretsOrValuesInDir(t, backupDir, testMasterKey, testKeyV1, testBackupKey, testRowSecret)
	assertNoSecretsOrValuesInDir(t, dbDir, testMasterKey, testKeyV1, testBackupKey, testRowSecret)

	// Confirm encrypted DB has no plaintext SQLite header or plaintext row marker.
	raw, err := os.ReadFile(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(raw, sqlitePlainHeader) || bytes.Contains(raw, []byte(testRowSecret)) {
		t.Fatal("converted database still contains plaintext header or row data")
	}

	// Reopen via normal SQLiteStorage.Open() and verify WAL committed row, absence of rolled-back row,
	// pragmas, and SSH credential decryption with unchanged BLAZELOG_MASTER_KEY.
	store := NewSQLiteStorage(dbPath, []byte(testMasterKey), []byte(testKeyV1))
	if err := store.Open(); err != nil {
		t.Fatalf("Open() converted DB failed: %v", err)
	}
	defer store.Close()

	uWal, err := store.Users().GetByUsername(ctx, "wal_committed")
	if err != nil || uWal == nil {
		t.Fatalf("expected WAL committed user present, got %+v err=%v", uWal, err)
	}
	uRb, err := store.Users().GetByUsername(ctx, "wal_rolledback")
	if err != nil || uRb != nil {
		t.Fatalf("expected rolled-back user absent, got %+v err=%v", uRb, err)
	}
	conn, err := store.Connections().GetByID(ctx, "conn-1")
	if err != nil || conn == nil {
		t.Fatalf("get conn-1: %+v err=%v", conn, err)
	}
	decrypted, err := store.Connections().DecryptCredentials(conn.CredentialsEncrypted)
	if err != nil {
		t.Fatalf("DecryptCredentials with unchanged MASTER_KEY failed: %v", err)
	}
	if !strings.Contains(string(decrypted), "synthetic-ssh-password-42") {
		t.Fatal("decrypted SSH credentials mismatch")
	}
	var uv, appID int64
	var av int
	var jm string
	_ = store.DB().QueryRowContext(ctx, "PRAGMA user_version").Scan(&uv)
	_ = store.DB().QueryRowContext(ctx, "PRAGMA application_id").Scan(&appID)
	_ = store.DB().QueryRowContext(ctx, "PRAGMA auto_vacuum").Scan(&av)
	_ = store.DB().QueryRowContext(ctx, "PRAGMA journal_mode").Scan(&jm)
	if uv != 77 || appID != 987654 || av != 1 || !strings.EqualFold(jm, "wal") {
		t.Fatalf("unexpected pragmas after convert: uv=%d appID=%d av=%d jm=%q", uv, appID, av, jm)
	}

	// Verify standalone VerifyDatabase succeeds on the converted database.
	vRes, err := VerifyDatabase(ctx, VerifyOptions{
		DBPath:    dbPath,
		DBKey:     []byte(testKeyV1),
		MasterKey: []byte(testMasterKey),
	})
	if err != nil {
		t.Fatalf("VerifyDatabase failed: %v", err)
	}
	if vRes.LogicalDigest != res.LogicalDigest {
		t.Fatalf("verify logical digest mismatch: got %s, want %s", vRes.LogicalDigest, res.LogicalDigest)
	}
}

func TestDBCompare_DetectsSubtleTypeDateAndBlobDifferencesWithoutLeakingValues(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	dbA := filepath.Join(dir, "a.db")
	dbB := filepath.Join(dir, "b.db")

	setup := func(path string, dtVal any, blobVal []byte, numVal any) *sql.DB {
		db, err := sql.Open("sqlite3", "file:"+path)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.ExecContext(ctx, "CREATE TABLE t (id TEXT PRIMARY KEY, dt DATETIME, b BLOB, n BLOB)"); err != nil {
			t.Fatal(err)
		}
		if _, err := db.ExecContext(ctx, "INSERT INTO t VALUES ('k1', ?, ?, ?)", dtVal, blobVal, numVal); err != nil {
			t.Fatal(err)
		}
		return db
	}

	// Non-canonical DATETIME strings that go-sqlite3's time parser would both collapse to zero time.
	a1 := setup(dbA, "bad-date-AAA-"+testRowSecret, []byte{0x00, 0x01, 0xFF}, int64(1))
	defer a1.Close()
	b1 := setup(dbB, "bad-date-BBB-"+testRowSecret, []byte{0x00, 0x01, 0xFF}, int64(1))
	defer b1.Close()

	err := compareDatabasesFull(ctx, a1, b1)
	if err == nil {
		t.Fatal("expected compareDatabasesFull to detect distinct non-canonical DATETIME strings")
	}
	if strings.Contains(err.Error(), testRowSecret) {
		t.Fatalf("cell value leaked in comparison error: %v", err)
	}

	// Integer 1 vs Text "1" storage class difference.
	dbC := filepath.Join(dir, "c.db")
	c1 := setup(dbC, "bad-date-AAA-"+testRowSecret, []byte{0x00, 0x01, 0xFF}, "1")
	defer c1.Close()
	if err := compareDatabasesFull(ctx, a1, c1); err == nil {
		t.Fatal("expected compareDatabasesFull to detect integer vs text storage class difference")
	}

	// Single-bit BLOB difference.
	dbD := filepath.Join(dir, "d.db")
	d1 := setup(dbD, "bad-date-AAA-"+testRowSecret, []byte{0x00, 0x01, 0xFE}, int64(1))
	defer d1.Close()
	if err := compareDatabasesFull(ctx, a1, d1); err == nil {
		t.Fatal("expected compareDatabasesFull to detect single-bit BLOB difference")
	}

	// REAL float precision difference & float 1.0 vs integer 1 & NULL vs empty string.
	dbE := filepath.Join(dir, "e.db")
	e1 := setup(dbE, "bad-date-AAA-"+testRowSecret, []byte{0x00, 0x01, 0xFF}, float64(1.0))
	defer e1.Close()
	if err := compareDatabasesFull(ctx, a1, e1); err == nil {
		t.Fatal("expected compareDatabasesFull to detect integer 1 vs real 1.0")
	}
	dbF := filepath.Join(dir, "f.db")
	f1 := setup(dbF, "bad-date-AAA-"+testRowSecret, []byte{0x00, 0x01, 0xFF}, float64(1.000001))
	defer f1.Close()
	if err := compareDatabasesFull(ctx, e1, f1); err == nil {
		t.Fatal("expected compareDatabasesFull to detect REAL value difference")
	}
	dbG := filepath.Join(dir, "g.db")
	g1 := setup(dbG, nil, []byte{0x00, 0x01, 0xFF}, int64(1))
	defer g1.Close()
	dbH := filepath.Join(dir, "h.db")
	h1 := setup(dbH, "", []byte{0x00, 0x01, 0xFF}, int64(1))
	defer h1.Close()
	if err := compareDatabasesFull(ctx, g1, h1); err == nil {
		t.Fatal("expected compareDatabasesFull to detect NULL vs empty string")
	}
}

func TestDBConvert_AllSchemaVersionsAndOrphans(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("offline conversion is refused on Windows")
	}
	ctx := context.Background()

	// Test every supported schema version 1..len(migrations).
	for v := 1; v <= len(migrations); v++ {
		t.Run(fmt.Sprintf("schema_v%d", v), func(t *testing.T) {
			root := t.TempDir()
			dbDir := filepath.Join(root, "db")
			_ = os.MkdirAll(dbDir, 0o700)
			dbPath := filepath.Join(dbDir, "blazelog.db")
			createRichPlainDB(t, dbPath, v, true)

			res, err := ConvertDatabase(ctx, &ConvertOptions{
				DBPath:    dbPath,
				BackupDir: filepath.Join(root, "backup"),
				WorkDir:   filepath.Join(root, "work"),
				NewDBKey:  []byte(testKeyV1),
				BackupKey: []byte(testBackupKey),
				MasterKey: []byte(testMasterKey),
			})
			if err != nil {
				t.Fatalf("convert schema v%d failed: %v", v, err)
			}
			// Schema must NOT be upgraded during conversion itself.
			if res.SchemaVersion != v {
				t.Fatalf("schema version changed during conversion: got %d, want %d", res.SchemaVersion, v)
			}
			// Live DB can then be opened and migrated to latest by server startup.
			store := NewSQLiteStorage(dbPath, []byte(testMasterKey), []byte(testKeyV1))
			if err := store.Open(); err != nil {
				t.Fatalf("open converted v%d: %v", v, err)
			}
			if err := store.Migrate(); err != nil {
				_ = store.Close()
				t.Fatalf("migrate converted v%d: %v", v, err)
			}
			_ = store.Close()
		})
	}

	// Test v5 with orphaned project_id rows AND a rowid gap (proving FK violation matching uses PK, not rowid).
	t.Run("v5_with_migration6_orphans_converts_cleanly", func(t *testing.T) {
		root := t.TempDir()
		dbDir := filepath.Join(root, "db")
		_ = os.MkdirAll(dbDir, 0o700)
		dbPath := filepath.Join(dbDir, "blazelog.db")
		createRichPlainDB(t, dbPath, 5, false)

		plainDB, err := sql.Open("sqlite3", "file:"+dbPath)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = plainDB.ExecContext(ctx, "PRAGMA foreign_keys = OFF")
		// Delete an existing project_users row to introduce a hidden rowid gap before inserting the orphan.
		if _, err := plainDB.ExecContext(ctx, "DELETE FROM project_users WHERE project_id = 'proj-1' AND user_id = 'user-1'"); err != nil {
			plainDB.Close()
			t.Fatal(err)
		}
		_, err = plainDB.ExecContext(ctx, "INSERT INTO project_users (project_id, user_id, role) VALUES ('deleted-proj', 'user-1', 'viewer')")
		if err != nil {
			plainDB.Close()
			t.Fatal(err)
		}
		_, err = plainDB.ExecContext(ctx, "INSERT INTO agent_projects (agent_id, project_id) VALUES ('agent-1', 'deleted-proj')")
		if err != nil {
			plainDB.Close()
			t.Fatal(err)
		}
		_ = plainDB.Close()

		res, err := ConvertDatabase(ctx, &ConvertOptions{
			DBPath:    dbPath,
			BackupDir: filepath.Join(root, "backup"),
			WorkDir:   filepath.Join(root, "work"),
			NewDBKey:  []byte(testKeyV1),
			BackupKey: []byte(testBackupKey),
			MasterKey: []byte(testMasterKey),
		})
		if err != nil {
			t.Fatalf("expected v5 with migration-6 orphans and rowid gap to convert cleanly, got: %v", err)
		}
		if res.FKViolationCounts["project_users->projects"] != 1 || res.FKViolationCounts["agent_projects->projects"] != 1 {
			t.Fatalf("expected recorded migration-6 orphan counts, got: %+v", res.FKViolationCounts)
		}
	})

	// Test v6 with pre-existing user FK orphan: blocked by default, succeeds with AllowExistingFKOrphans.
	t.Run("v6_with_legacy_user_orphan_requires_explicit_flag", func(t *testing.T) {
		root := t.TempDir()
		dbDir := filepath.Join(root, "db")
		_ = os.MkdirAll(dbDir, 0o700)
		dbPath := filepath.Join(dbDir, "blazelog.db")
		createRichPlainDB(t, dbPath, 6, false)

		plainDB, err := sql.Open("sqlite3", "file:"+dbPath)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = plainDB.ExecContext(ctx, "PRAGMA foreign_keys = OFF")
		_, err = plainDB.ExecContext(ctx, "INSERT INTO refresh_tokens (id, user_id, token_hash, expires_at, created_at) VALUES ('rt-orphan', 'deleted-user', 'hash-orphan', '2027-01-01T00:00:00Z', '2026-12-26T10:00:00Z')")
		if err != nil {
			plainDB.Close()
			t.Fatal(err)
		}
		_ = plainDB.Close()

		_, err = ConvertDatabase(ctx, &ConvertOptions{
			DBPath:    dbPath,
			BackupDir: filepath.Join(root, "backup1"),
			WorkDir:   filepath.Join(root, "work1"),
			NewDBKey:  []byte(testKeyV1),
			BackupKey: []byte(testBackupKey),
			MasterKey: []byte(testMasterKey),
		})
		if err == nil || !strings.Contains(err.Error(), "allow-existing-fk-orphans") {
			t.Fatalf("expected FK orphan error pointing to --allow-existing-fk-orphans, got %v", err)
		}
		// Clean up failed pre-swap marker via AbortDatabaseOperation.
		if err := AbortDatabaseOperation(ctx, AbortOptions{DBPath: dbPath}); err != nil {
			t.Fatalf("abort after rejected FK check: %v", err)
		}

		res, err := ConvertDatabase(ctx, &ConvertOptions{
			DBPath:                 dbPath,
			BackupDir:              filepath.Join(root, "backup2"),
			WorkDir:                filepath.Join(root, "work2"),
			NewDBKey:               []byte(testKeyV1),
			BackupKey:              []byte(testBackupKey),
			MasterKey:              []byte(testMasterKey),
			AllowExistingFKOrphans: true,
		})
		if err != nil {
			t.Fatalf("convert with AllowExistingFKOrphans failed: %v", err)
		}
		if res.FKViolationCounts["refresh_tokens->users"] != 1 {
			t.Fatalf("expected refresh_tokens->users=1, got %+v", res.FKViolationCounts)
		}
	})

	// Reject schema gaps, unknown newer version, and foreign tables.
	t.Run("rejects_schema_gap_unknown_version_and_foreign_table", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			sql  string
		}{
			{"version_gap", "DELETE FROM schema_migrations WHERE version = 2"},
			{"newer_version", "INSERT INTO schema_migrations (version, name, applied_at) VALUES (99, 'future', '2026-12-26T10:00:00Z')"},
			{"foreign_table", "CREATE TABLE foreign_extra (id INTEGER PRIMARY KEY)"},
			{"foreign_table_like_internal", "CREATE TABLE sqliteXnote (id INTEGER PRIMARY KEY)"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				root := t.TempDir()
				dbDir := filepath.Join(root, "db")
				_ = os.MkdirAll(dbDir, 0o700)
				dbPath := filepath.Join(dbDir, "blazelog.db")
				createRichPlainDB(t, dbPath, 6, false)

				plainDB, err := sql.Open("sqlite3", "file:"+dbPath)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := plainDB.ExecContext(ctx, tc.sql); err != nil {
					plainDB.Close()
					t.Fatal(err)
				}
				_ = plainDB.Close()

				_, err = ConvertDatabase(ctx, &ConvertOptions{
					DBPath:    dbPath,
					BackupDir: filepath.Join(root, "backup"),
					WorkDir:   filepath.Join(root, "work"),
					NewDBKey:  []byte(testKeyV1),
					BackupKey: []byte(testBackupKey),
					MasterKey: []byte(testMasterKey),
				})
				if !errors.Is(err, ErrDatabaseUnrecognized) {
					t.Fatalf("expected ErrDatabaseUnrecognized for %s, got %v", tc.name, err)
				}
			})
		}
	})
}

func TestDBConvert_AlreadyEncryptedAndUnknownUntouched(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("offline conversion is refused on Windows")
	}
	ctx := context.Background()

	t.Run("already_encrypted_reported_and_untouched", func(t *testing.T) {
		root := t.TempDir()
		dbDir := filepath.Join(root, "db")
		_ = os.MkdirAll(dbDir, 0o700)
		dbPath := filepath.Join(dbDir, "blazelog.db")

		store := NewSQLiteStorage(dbPath, []byte(testMasterKey), []byte(testKeyV1))
		if err := store.Init(); err != nil {
			t.Fatal(err)
		}
		_ = store.Close()

		before := dirSnapshot(t, dbDir)
		res, err := ConvertDatabase(ctx, &ConvertOptions{
			DBPath:    dbPath,
			BackupDir: filepath.Join(root, "backup"),
			WorkDir:   filepath.Join(root, "work"),
			NewDBKey:  []byte(testKeyV1),
			BackupKey: []byte(testBackupKey),
		})
		if !errors.Is(err, ErrDatabaseAlreadyEncrypted) || res == nil || !res.AlreadyEncrypted {
			t.Fatalf("expected ErrDatabaseAlreadyEncrypted, got res=%+v err=%v", res, err)
		}
		assertSnapshotEqual(t, before, dirSnapshot(t, dbDir))
	})

	t.Run("unknown_random_file_refused_untouched", func(t *testing.T) {
		root := t.TempDir()
		dbDir := filepath.Join(root, "db")
		_ = os.MkdirAll(dbDir, 0o700)
		dbPath := filepath.Join(dbDir, "unknown.db")
		buf := make([]byte, 8192)
		_, _ = rand.Read(buf)
		if err := os.WriteFile(dbPath, buf, 0o600); err != nil {
			t.Fatal(err)
		}
		before := dirSnapshot(t, dbDir)

		_, err := ConvertDatabase(ctx, &ConvertOptions{
			DBPath:    dbPath,
			BackupDir: filepath.Join(root, "backup"),
			WorkDir:   filepath.Join(root, "work"),
			NewDBKey:  []byte(testKeyV1),
			BackupKey: []byte(testBackupKey),
		})
		if !errors.Is(err, ErrDatabaseUnrecognized) {
			t.Fatalf("expected ErrDatabaseUnrecognized, got %v", err)
		}
		assertSnapshotEqual(t, before, dirSnapshot(t, dbDir))
	})
}

func TestDBRotateKey_FullAndProofOfOldKeyRejection(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("offline rotation is refused on Windows")
	}
	ctx := context.Background()
	root := t.TempDir()
	dbDir := filepath.Join(root, "db")
	_ = os.MkdirAll(dbDir, 0o700)
	dbPath := filepath.Join(dbDir, "blazelog.db")
	createRichPlainDB(t, dbPath, len(migrations), true)

	convRes, err := ConvertDatabase(ctx, &ConvertOptions{
		DBPath:    dbPath,
		BackupDir: filepath.Join(root, "backup-conv"),
		WorkDir:   filepath.Join(root, "work-conv"),
		KeyID:     "v1",
		NewDBKey:  []byte(testKeyV1),
		BackupKey: []byte(testBackupKey),
		MasterKey: []byte(testMasterKey),
	})
	if err != nil {
		t.Fatalf("initial convert: %v", err)
	}

	// Wrong / identical / swapped key checks before real rotation.
	if _, err := RotateDatabaseKey(ctx, &RotateKeyOptions{
		DBPath:    dbPath,
		BackupDir: filepath.Join(root, "backup-same"),
		WorkDir:   filepath.Join(root, "work-same"),
		OldDBKey:  []byte(testKeyV1),
		NewDBKey:  []byte(testKeyV1),
		BackupKey: []byte(testBackupKey),
	}); err == nil {
		t.Fatal("expected error when old and new keys are identical")
	}
	if _, err := RotateDatabaseKey(ctx, &RotateKeyOptions{
		DBPath:    dbPath,
		BackupDir: filepath.Join(root, "backup-swap"),
		WorkDir:   filepath.Join(root, "work-swap"),
		OldDBKey:  []byte(testKeyV2),
		NewDBKey:  []byte(testKeyV1),
		BackupKey: []byte(testBackupKey),
	}); !errors.Is(err, ErrDatabaseAlreadyEncrypted) {
		t.Fatalf("expected ErrDatabaseAlreadyEncrypted when keys are swapped, got %v", err)
	}

	// Real rotation v1 -> v2.
	rotBackup := filepath.Join(root, "backup-rot")
	rotRes, err := RotateDatabaseKey(ctx, &RotateKeyOptions{
		DBPath:    dbPath,
		BackupDir: rotBackup,
		WorkDir:   filepath.Join(root, "work-rot"),
		OldKeyID:  "v1",
		NewKeyID:  "v2",
		OldDBKey:  []byte(testKeyV1),
		NewDBKey:  []byte(testKeyV2),
		BackupKey: []byte(testBackupKey),
		MasterKey: []byte(testMasterKey),
	})
	if err != nil {
		t.Fatalf("RotateDatabaseKey failed: %v", err)
	}
	if rotRes.LogicalDigest != convRes.LogicalDigest {
		t.Fatalf("logical digest changed across rotation: %s vs %s", rotRes.LogicalDigest, convRes.LogicalDigest)
	}

	// Old key v1 must NOT open the new DB.
	oldTry := NewSQLiteStorage(dbPath, []byte(testMasterKey), []byte(testKeyV1))
	if err := oldTry.Open(); err == nil {
		_ = oldTry.Close()
		t.Fatal("old key v1 unexpectedly opened rotated DB")
	}

	// New key v2 opens the new DB and SSH credentials decrypt cleanly.
	newStore := NewSQLiteStorage(dbPath, []byte(testMasterKey), []byte(testKeyV2))
	if err := newStore.Open(); err != nil {
		t.Fatalf("new key v2 open failed: %v", err)
	}
	conn, err := newStore.Connections().GetByID(ctx, "conn-1")
	if err != nil || conn == nil {
		_ = newStore.Close()
		t.Fatalf("get conn-1 after rotation: %v", err)
	}
	if _, err := newStore.Connections().DecryptCredentials(conn.CredentialsEncrypted); err != nil {
		_ = newStore.Close()
		t.Fatalf("SSH credentials failed after rotation: %v", err)
	}
	_ = newStore.Close()

	// Rollback of rotation proves old key v1 STILL opens the restored old copy!
	rollbackDir := filepath.Join(root, "rollback-v1")
	rbRes, err := RollbackDatabase(ctx, &RollbackOptions{
		BackupDir: rotBackup,
		TargetDir: rollbackDir,
		DBPath:    dbPath,
		NewDBKey:  []byte(testKeyV2),
		OldDBKey:  []byte(testKeyV1),
		BackupKey: []byte(testBackupKey),
		MasterKey: []byte(testMasterKey),
	})
	if err != nil {
		t.Fatalf("rollback of rotation failed: %v", err)
	}
	oldRestored := NewSQLiteStorage(rbRes.DBPath, []byte(testMasterKey), []byte(testKeyV1))
	if err := oldRestored.Open(); err != nil {
		t.Fatalf("old key v1 failed to open rolled-back old copy: %v", err)
	}
	_ = oldRestored.Close()
}

func TestDBConvert_InterruptBeforeAndAfterEveryStepAndBetweenRenameAndDirSync(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("offline conversion is refused on Windows")
	}
	ctx := context.Background()
	errInjected := errors.New("injected power loss")

	steps := []DBOperationStep{
		StepLocked,
		StepColdCopyStarted,
		StepColdCopyVerified,
		StepTrialRestoreVerified,
		StepOriginalCheckpointStarted,
		StepCheckpointVerified,
		StepExportStarted,
		StepExportDone,
		StepTargetVerified,
		StepSwapPrepared,
		StepSwapped,
		StepPostSwapVerified,
		StepCompleted,
	}

	type faultCase struct {
		name            string
		hooks           *convertHooks
		expectAbortOnly bool
		wipeWorkDir     bool
	}

	var cases []faultCase
	for _, st := range steps {
		st := st
		cases = append(cases, faultCase{
			name: "before_" + string(st),
			hooks: &convertHooks{beforeStep: func(s DBOperationStep) error {
				if s == st {
					return errInjected
				}
				return nil
			}},
			expectAbortOnly: st == StepLocked || st == StepColdCopyStarted || st == StepColdCopyVerified,
		})
		cases = append(cases, faultCase{
			name: "after_" + string(st),
			hooks: &convertHooks{afterStep: func(s DBOperationStep) error {
				if s == st {
					return errInjected
				}
				return nil
			}},
			expectAbortOnly: st == StepLocked || st == StepColdCopyStarted,
			wipeWorkDir:     st == StepExportDone || st == StepSwapPrepared,
		})
	}
	cases = append(cases, faultCase{
		name:  "between_rename_and_fsync_dir",
		hooks: &convertHooks{afterRenameBeforeDirSync: func() error { return errInjected }},
	})

	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			dbDir := filepath.Join(root, "db")
			_ = os.MkdirAll(dbDir, 0o700)
			dbPath := filepath.Join(dbDir, "blazelog.db")
			createRichPlainDB(t, dbPath, len(migrations), true)

			backupDir := filepath.Join(root, "backup")
			workDir := filepath.Join(root, "work")
			stateFile := filepath.Join(root, "state", "op.json")

			_, err := ConvertDatabase(ctx, &ConvertOptions{
				DBPath:    dbPath,
				BackupDir: backupDir,
				WorkDir:   workDir,
				StateFile: stateFile,
				KeyID:     "v1",
				NewDBKey:  []byte(testKeyV1),
				BackupKey: []byte(testBackupKey),
				MasterKey: []byte(testMasterKey),
				hooks:     tc.hooks,
			})
			if !errors.Is(err, errInjected) {
				t.Fatalf("expected injected error, got %v", err)
			}

			// If interrupted before StepLocked even wrote the marker, DB is still untouched plain.
			if tc.name == "before_locked" {
				if _, serr := os.Lstat(opStateMarkerPath(dbPath)); !errors.Is(serr, os.ErrNotExist) {
					t.Fatalf("expected no marker before_locked, got %v", serr)
				}
				return
			}

			// Normal Open() MUST refuse while operation marker exists.
			normalOpen := NewSQLiteStorage(dbPath, []byte(testMasterKey), []byte(testKeyV1))
			if oerr := normalOpen.Open(); !errors.Is(oerr, ErrDatabaseOperationInProgress) {
				_ = normalOpen.Close()
				t.Fatalf("expected ErrDatabaseOperationInProgress during interruption %s, got %v", tc.name, oerr)
			}

			if tc.expectAbortOnly {
				// Resume must refuse incomplete cold copy; Abort clears marker cleanly.
				if _, rerr := ResumeDatabaseOperation(ctx, &ResumeOptions{
					DBPath:    dbPath,
					StateFile: stateFile,
					NewDBKey:  []byte(testKeyV1),
					BackupKey: []byte(testBackupKey),
					MasterKey: []byte(testMasterKey),
				}); rerr == nil {
					t.Fatalf("expected resume to refuse incomplete cold copy at %s", tc.name)
				}
				if aerr := AbortDatabaseOperation(ctx, AbortOptions{DBPath: dbPath, StateFile: stateFile}); aerr != nil {
					t.Fatalf("abort at %s failed: %v", tc.name, aerr)
				}
				// Fresh conversion with a new backup dir must now succeed.
				if _, cerr := ConvertDatabase(ctx, &ConvertOptions{
					DBPath:    dbPath,
					BackupDir: filepath.Join(root, "backup-fresh"),
					WorkDir:   workDir,
					NewDBKey:  []byte(testKeyV1),
					BackupKey: []byte(testBackupKey),
					MasterKey: []byte(testMasterKey),
				}); cerr != nil {
					t.Fatalf("fresh convert after abort at %s failed: %v", tc.name, cerr)
				}
			} else {
				if tc.wipeWorkDir {
					// Simulate missing --work-dir after crash: resume must re-restore from backupDir.
					_ = os.RemoveAll(workDir)
				}
				// Between rename and fsync(dir), Abort MUST refuse because swap already occurred!
				if tc.name == "between_rename_and_fsync_dir" || tc.name == "after_swapped" || tc.name == "after_post_swap_verified" {
					if aerr := AbortDatabaseOperation(ctx, AbortOptions{DBPath: dbPath, StateFile: stateFile}); aerr == nil {
						t.Fatalf("expected Abort to refuse after swap at %s", tc.name)
					}
				}
				res, rerr := ResumeDatabaseOperation(ctx, &ResumeOptions{
					DBPath:    dbPath,
					StateFile: stateFile,
					NewDBKey:  []byte(testKeyV1),
					BackupKey: []byte(testBackupKey),
					MasterKey: []byte(testMasterKey),
				})
				if rerr != nil {
					t.Fatalf("resume at %s failed: %v", tc.name, rerr)
				}
				if res.TableCounts["users"] != 3 {
					t.Fatalf("resume at %s lost users: got %d, want 3", tc.name, res.TableCounts["users"])
				}
			}

			// Final verification: normal Open() works, WAL-committed user + SSH creds are intact,
			// and external state file contains no secrets or cell values.
			assertNoSecretsOrValuesInDir(t, filepath.Dir(stateFile), testMasterKey, testKeyV1, testBackupKey, testRowSecret)
			store := NewSQLiteStorage(dbPath, []byte(testMasterKey), []byte(testKeyV1))
			if err := store.Open(); err != nil {
				t.Fatalf("final Open() after %s failed: %v", tc.name, err)
			}
			defer store.Close()
			u, err := store.Users().GetByUsername(ctx, "wal_committed")
			if err != nil || u == nil {
				t.Fatalf("WAL user missing after %s: %+v err=%v", tc.name, u, err)
			}
		})
	}
}

func TestDBConvert_ResumeRefusesTamperedFileInSwapWindow(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("offline conversion is refused on Windows")
	}
	ctx := context.Background()
	root := t.TempDir()
	dbDir := filepath.Join(root, "db")
	_ = os.MkdirAll(dbDir, 0o700)
	dbPath := filepath.Join(dbDir, "blazelog.db")
	createRichPlainDB(t, dbPath, len(migrations), false)

	errStop := errors.New("stop at swap_prepared")
	_, err := ConvertDatabase(ctx, &ConvertOptions{
		DBPath:    dbPath,
		BackupDir: filepath.Join(root, "backup"),
		WorkDir:   filepath.Join(root, "work"),
		NewDBKey:  []byte(testKeyV1),
		BackupKey: []byte(testBackupKey),
		MasterKey: []byte(testMasterKey),
		hooks: &convertHooks{
			afterStep: func(s DBOperationStep) error {
				if s == StepSwapPrepared {
					return errStop
				}
				return nil
			},
		},
	})
	if !errors.Is(err, errStop) {
		t.Fatalf("expected stop at swap_prepared, got %v", err)
	}

	// Overwrite dbPath with unrecognized bytes so it matches neither source nor target.
	if err := os.WriteFile(dbPath, bytes.Repeat([]byte("X"), 8192), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, rerr := ResumeDatabaseOperation(ctx, &ResumeOptions{
		DBPath:    dbPath,
		NewDBKey:  []byte(testKeyV1),
		BackupKey: []byte(testBackupKey),
		MasterKey: []byte(testMasterKey),
	}); rerr == nil {
		t.Fatal("expected resume to refuse mismatched file in swap window")
	}

	// Regression test: if StepSwapPrepared re-exports a missing staging file (creating a new SQLCipher salt
	// and new TargetCleanSHA256) and then crashes between os.Rename and syncDir, the next resume MUST
	// recognize the updated TargetCleanSHA256 and complete cleanly.
	t.Run("reexport_in_swap_prepared_persists_new_hash_before_rename", func(t *testing.T) {
		rRoot := t.TempDir()
		rDBDir := filepath.Join(rRoot, "db")
		_ = os.MkdirAll(rDBDir, 0o700)
		rDB := filepath.Join(rDBDir, "blazelog.db")
		createRichPlainDB(t, rDB, len(migrations), false)

		_, err := ConvertDatabase(ctx, &ConvertOptions{
			DBPath:    rDB,
			BackupDir: filepath.Join(rRoot, "bkp"),
			WorkDir:   filepath.Join(rRoot, "work"),
			NewDBKey:  []byte(testKeyV1),
			BackupKey: []byte(testBackupKey),
			MasterKey: []byte(testMasterKey),
			hooks: &convertHooks{
				afterStep: func(s DBOperationStep) error {
					if s == StepSwapPrepared {
						return errStop
					}
					return nil
				},
			},
		})
		if !errors.Is(err, errStop) {
			t.Fatalf("expected stop at swap_prepared, got %v", err)
		}
		// Delete staging file so first resume must re-export with a fresh random salt.
		rec, err := loadOpRecord(rDB, "")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(rec.StagingPath); err != nil {
			t.Fatal(err)
		}
		errCrash := errors.New("crash right after rename")
		_, err = ResumeDatabaseOperation(ctx, &ResumeOptions{
			DBPath:    rDB,
			NewDBKey:  []byte(testKeyV1),
			BackupKey: []byte(testBackupKey),
			MasterKey: []byte(testMasterKey),
			hooks: &convertHooks{
				afterRenameBeforeDirSync: func() error { return errCrash },
			},
		})
		if !errors.Is(err, errCrash) {
			t.Fatalf("expected crash right after rename, got %v", err)
		}
		// Second resume MUST recognize the newly persisted TargetCleanSHA256 and finish cleanly!
		if _, err := ResumeDatabaseOperation(ctx, &ResumeOptions{
			DBPath:    rDB,
			NewDBKey:  []byte(testKeyV1),
			BackupKey: []byte(testBackupKey),
			MasterKey: []byte(testMasterKey),
		}); err != nil {
			t.Fatalf("second resume after re-export + rename crash failed: %v", err)
		}
	})
}

func TestDBRollback_BeforeWritesAfterWritesAndPreSwap(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("offline rollback is refused on Windows")
	}
	ctx := context.Background()
	root := t.TempDir()
	dbDir := filepath.Join(root, "db")
	_ = os.MkdirAll(dbDir, 0o700)
	dbPath := filepath.Join(dbDir, "blazelog.db")
	createRichPlainDB(t, dbPath, len(migrations), true)

	backupDir := filepath.Join(root, "backup")
	if _, err := ConvertDatabase(ctx, &ConvertOptions{
		DBPath:    dbPath,
		BackupDir: backupDir,
		WorkDir:   filepath.Join(root, "work"),
		NewDBKey:  []byte(testKeyV1),
		BackupKey: []byte(testBackupKey),
		MasterKey: []byte(testMasterKey),
	}); err != nil {
		t.Fatalf("convert: %v", err)
	}

	// Refuses without --db and without --accept-data-loss.
	if _, err := RollbackDatabase(ctx, &RollbackOptions{
		BackupDir: backupDir,
		TargetDir: filepath.Join(root, "rb-refused-1"),
		BackupKey: []byte(testBackupKey),
		MasterKey: []byte(testMasterKey),
	}); err == nil {
		t.Fatal("expected rollback without --db or --accept-data-loss to fail")
	}

	// Succeeds cleanly before any new writes.
	rbClean := filepath.Join(root, "rb-clean")
	rbRes, err := RollbackDatabase(ctx, &RollbackOptions{
		BackupDir: backupDir,
		TargetDir: rbClean,
		DBPath:    dbPath,
		NewDBKey:  []byte(testKeyV1),
		BackupKey: []byte(testBackupKey),
		MasterKey: []byte(testMasterKey),
	})
	if err != nil {
		t.Fatalf("rollback before writes failed: %v", err)
	}
	if rbRes.TableCounts["users"] != 3 {
		t.Fatalf("expected 3 users in rolled-back plain DB, got %d", rbRes.TableCounts["users"])
	}
	// Independently open restored plain DB to confirm integrity, WAL-committed user, and SSH decryption.
	restoredPlain, err := sql.Open("sqlite3", "file:"+rbRes.DBPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := checkSQLiteIntegrity(ctx, restoredPlain); err != nil {
		_ = restoredPlain.Close()
		t.Fatalf("restored plain integrity_check: %v", err)
	}
	var walUserCnt int
	if err := restoredPlain.QueryRowContext(ctx, "SELECT count(*) FROM users WHERE username = 'wal_committed'").Scan(&walUserCnt); err != nil || walUserCnt != 1 {
		_ = restoredPlain.Close()
		t.Fatalf("expected WAL committed user in rolled-back plain DB, cnt=%d err=%v", walUserCnt, err)
	}
	if sshCnt, err := verifySSHCredentials(ctx, restoredPlain, []byte(testMasterKey)); err != nil || sshCnt != 1 {
		_ = restoredPlain.Close()
		t.Fatalf("expected SSH credentials readable in rolled-back plain DB, cnt=%d err=%v", sshCnt, err)
	}
	_ = restoredPlain.Close()

	// Test downgrade protection: tampering manifest.json to encrypted=false must be refused when BackupKey is supplied.
	tamperBkp := filepath.Join(root, "backup-tamper")
	if err := os.MkdirAll(tamperBkp, 0o700); err != nil {
		t.Fatal(err)
	}
	rawManifest, err := os.ReadFile(filepath.Join(backupDir, backupManifestName))
	if err != nil {
		t.Fatal(err)
	}
	var m BackupManifest
	if err := json.Unmarshal(rawManifest, &m); err != nil {
		t.Fatal(err)
	}
	m.Encrypted = false
	m.MAC = ""
	if err := writeJSONAtomic(filepath.Join(tamperBkp, backupManifestName), &m); err != nil {
		t.Fatal(err)
	}
	if _, err := RollbackDatabase(ctx, &RollbackOptions{
		BackupDir:      tamperBkp,
		TargetDir:      filepath.Join(root, "rb-downgrade"),
		BackupKey:      []byte(testBackupKey),
		AcceptDataLoss: true,
	}); err == nil || !strings.Contains(err.Error(), "downgrade") {
		t.Fatalf("expected manifest downgrade refusal, got %v", err)
	}

	// Pre-swap rollback after Step 5 interruption works without BLAZELOG_DB_KEY or --accept-data-loss.
	t.Run("pre_swap_step5_rollback_without_new_key", func(t *testing.T) {
		pRoot := t.TempDir()
		pDBDir := filepath.Join(pRoot, "db")
		_ = os.MkdirAll(pDBDir, 0o700)
		pDB := filepath.Join(pDBDir, "blazelog.db")
		createRichPlainDB(t, pDB, len(migrations), true)
		pBkp := filepath.Join(pRoot, "bkp")
		errStop := errors.New("stop in step 5")
		_, err := ConvertDatabase(ctx, &ConvertOptions{
			DBPath:    pDB,
			BackupDir: pBkp,
			WorkDir:   filepath.Join(pRoot, "work"),
			NewDBKey:  []byte(testKeyV1),
			BackupKey: []byte(testBackupKey),
			MasterKey: []byte(testMasterKey),
			hooks: &convertHooks{
				afterStep: func(s DBOperationStep) error {
					if s == StepOriginalCheckpointStarted {
						return errStop
					}
					return nil
				},
			},
		})
		if !errors.Is(err, errStop) {
			t.Fatalf("expected step 5 stop, got %v", err)
		}
		preRB, err := RollbackDatabase(ctx, &RollbackOptions{
			BackupDir: pBkp,
			TargetDir: filepath.Join(pRoot, "rb-step5"),
			DBPath:    pDB,
			BackupKey: []byte(testBackupKey),
			MasterKey: []byte(testMasterKey),
		})
		if err != nil {
			t.Fatalf("expected pre-swap Step 5 rollback without NewDBKey/AcceptDataLoss to succeed, got %v", err)
		}
		if preRB.TableCounts["users"] != 3 {
			t.Fatalf("expected 3 users in pre-swap rollback, got %d", preRB.TableCounts["users"])
		}

		// If an external process committed a new write to pDB during the Step 5 interruption,
		// rollback MUST refuse without --accept-data-loss (never silently drop new writes)!
		extDB, err := sql.Open("sqlite3", "file:"+pDB)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := extDB.ExecContext(ctx,
			"INSERT INTO users (id, username, email, password_hash, role, created_at, updated_at) VALUES ('u-ext-step5', 'ext_step5', 'ext5@synthetic.test', 'h', 'viewer', '2026-12-26T12:00:00Z', '2026-12-26T12:00:00Z')",
		); err != nil {
			_ = extDB.Close()
			t.Fatal(err)
		}
		_ = extDB.Close()

		if _, err := RollbackDatabase(ctx, &RollbackOptions{
			BackupDir: pBkp,
			TargetDir: filepath.Join(pRoot, "rb-step5-must-fail"),
			DBPath:    pDB,
			WorkDir:   filepath.Join(pRoot, "rb-work-check"),
			BackupKey: []byte(testBackupKey),
			MasterKey: []byte(testMasterKey),
		}); err == nil || !strings.Contains(err.Error(), "contains new writes") {
			t.Fatalf("expected explicit 'contains new writes' refusal at Step 5, got %v", err)
		}
		if _, err := RollbackDatabase(ctx, &RollbackOptions{
			BackupDir:      pBkp,
			TargetDir:      filepath.Join(pRoot, "rb-step5-accepted"),
			DBPath:         pDB,
			WorkDir:        filepath.Join(pRoot, "rb-work"),
			BackupKey:      []byte(testBackupKey),
			MasterKey:      []byte(testMasterKey),
			AcceptDataLoss: true,
		}); err != nil {
			t.Fatalf("expected Step 5 rollback with --accept-data-loss to succeed, got %v", err)
		}
	})

	// Regression test: new -wal sidecar appearing after cold copy must be detected by verifySourceSetMatchesRecord.
	t.Run("new_wal_sidecar_after_cold_copy_refuses_resume_and_preswap_rollback", func(t *testing.T) {
		wRoot := t.TempDir()
		wDBDir := filepath.Join(wRoot, "db")
		_ = os.MkdirAll(wDBDir, 0o700)
		wDB := filepath.Join(wDBDir, "blazelog.db")
		createRichPlainDB(t, wDB, len(migrations), false)
		wBkp := filepath.Join(wRoot, "bkp")

		errStop := errors.New("stop after cold copy")
		_, err := ConvertDatabase(ctx, &ConvertOptions{
			DBPath:    wDB,
			BackupDir: wBkp,
			WorkDir:   filepath.Join(wRoot, "work"),
			NewDBKey:  []byte(testKeyV1),
			BackupKey: []byte(testBackupKey),
			MasterKey: []byte(testMasterKey),
			hooks: &convertHooks{
				afterStep: func(s DBOperationStep) error {
					if s == StepColdCopyVerified {
						return errStop
					}
					return nil
				},
			},
		})
		if !errors.Is(err, errStop) {
			t.Fatalf("expected stop after cold copy, got %v", err)
		}
		// Simulate an external writer leaving a brand-new -wal sidecar not present at cold copy.
		if err := os.WriteFile(wDB+"-wal", []byte("unexpected-new-wal"), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := ResumeDatabaseOperation(ctx, &ResumeOptions{
			DBPath:    wDB,
			NewDBKey:  []byte(testKeyV1),
			BackupKey: []byte(testBackupKey),
			MasterKey: []byte(testMasterKey),
		}); err == nil || !strings.Contains(err.Error(), "unexpected sidecar") {
			t.Fatalf("expected resume to reject newly appeared -wal sidecar, got %v", err)
		}
		if _, err := RollbackDatabase(ctx, &RollbackOptions{
			BackupDir: wBkp,
			TargetDir: filepath.Join(wRoot, "rb-wal-must-fail"),
			DBPath:    wDB,
			BackupKey: []byte(testBackupKey),
			MasterKey: []byte(testMasterKey),
		}); err == nil || !strings.Contains(err.Error(), "changed after cold backup") {
			t.Fatalf("expected explicit changed-after-cold-backup refusal on rollback, got %v", err)
		}
		// Abort MUST still succeed at StepColdCopyVerified so the operator can keep the live DB + newer WAL!
		if err := AbortDatabaseOperation(ctx, AbortOptions{DBPath: wDB}); err != nil {
			t.Fatalf("expected abort to allow keeping live DB with new sidecar before swap, got %v", err)
		}
	})

	// Now perform a new write on the converted DB: simple rollback MUST refuse, explicit --accept-data-loss succeeds.
	store := NewSQLiteStorage(dbPath, []byte(testMasterKey), []byte(testKeyV1))
	if err := store.Open(); err != nil {
		t.Fatal(err)
	}
	if err := store.Users().Create(ctx, &models.User{
		ID:           uuid.NewString(),
		Username:     "post_convert_user",
		Email:        "post@synthetic.test",
		PasswordHash: "hash-post",
		Role:         models.RoleViewer,
		CreatedAt:    time.Now(),
		UpdatedAt:    time.Now(),
	}); err != nil {
		_ = store.Close()
		t.Fatal(err)
	}
	_ = store.Close()

	if _, err := RollbackDatabase(ctx, &RollbackOptions{
		BackupDir: backupDir,
		TargetDir: filepath.Join(root, "rb-after-write-refused"),
		DBPath:    dbPath,
		NewDBKey:  []byte(testKeyV1),
		BackupKey: []byte(testBackupKey),
		MasterKey: []byte(testMasterKey),
	}); err == nil {
		t.Fatal("expected rollback after new writes to refuse without --accept-data-loss")
	}

	if _, err := RollbackDatabase(ctx, &RollbackOptions{
		BackupDir:      backupDir,
		TargetDir:      filepath.Join(root, "rb-after-write-accepted"),
		DBPath:         dbPath,
		NewDBKey:       []byte(testKeyV1),
		BackupKey:      []byte(testBackupKey),
		MasterKey:      []byte(testMasterKey),
		AcceptDataLoss: true,
	}); err != nil {
		t.Fatalf("rollback with --accept-data-loss failed: %v", err)
	}
}

func TestDBConvert_FailureModesConcurrencyAndSpace(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("offline conversion is refused on Windows")
	}
	ctx := context.Background()

	t.Run("overlapping_directories_refused", func(t *testing.T) {
		root := t.TempDir()
		dbDir := filepath.Join(root, "db")
		_ = os.MkdirAll(dbDir, 0o700)
		dbPath := filepath.Join(dbDir, "blazelog.db")
		createRichPlainDB(t, dbPath, len(migrations), false)

		_, err := ConvertDatabase(ctx, &ConvertOptions{
			DBPath:    dbPath,
			BackupDir: filepath.Join(root, "work", "backup"),
			WorkDir:   filepath.Join(root, "work"),
			NewDBKey:  []byte(testKeyV1),
			BackupKey: []byte(testBackupKey),
			MasterKey: []byte(testMasterKey),
		})
		if err == nil || !strings.Contains(err.Error(), "disjoint") {
			t.Fatalf("expected disjoint directories error, got %v", err)
		}
	})

	t.Run("insufficient_disk_space_refused", func(t *testing.T) {
		root := t.TempDir()
		err := checkDiskSpaceRequirements(root, root, root, 1<<58)
		if !errors.Is(err, ErrDatabaseInsufficientSpace) {
			t.Fatalf("expected ErrDatabaseInsufficientSpace, got %v", err)
		}
	})

	t.Run("write_refused_readonly_backup_parent", func(t *testing.T) {
		if os.Geteuid() == 0 {
			t.Skip("root bypasses readonly directory checks")
		}
		root := t.TempDir()
		dbDir := filepath.Join(root, "db")
		roDir := filepath.Join(root, "readonly")
		_ = os.MkdirAll(dbDir, 0o700)
		_ = os.MkdirAll(roDir, 0o500)
		defer os.Chmod(roDir, 0o700)

		dbPath := filepath.Join(dbDir, "blazelog.db")
		createRichPlainDB(t, dbPath, len(migrations), false)

		_, err := ConvertDatabase(ctx, &ConvertOptions{
			DBPath:    dbPath,
			BackupDir: filepath.Join(roDir, "backup"),
			WorkDir:   filepath.Join(root, "work"),
			NewDBKey:  []byte(testKeyV1),
			BackupKey: []byte(testBackupKey),
			MasterKey: []byte(testMasterKey),
		})
		if err == nil {
			t.Fatal("expected error when backup parent dir is read-only")
		}
	})

	t.Run("parallel_open_store_blocks_rotate_key", func(t *testing.T) {
		root := t.TempDir()
		dbDir := filepath.Join(root, "db")
		_ = os.MkdirAll(dbDir, 0o700)
		dbPath := filepath.Join(dbDir, "blazelog.db")

		store := NewSQLiteStorage(dbPath, []byte(testMasterKey), []byte(testKeyV1))
		if err := store.Init(); err != nil {
			t.Fatal(err)
		}
		defer store.Close()

		_, err := RotateDatabaseKey(ctx, &RotateKeyOptions{
			DBPath:    dbPath,
			BackupDir: filepath.Join(root, "backup"),
			WorkDir:   filepath.Join(root, "work"),
			OldDBKey:  []byte(testKeyV1),
			NewDBKey:  []byte(testKeyV2),
			BackupKey: []byte(testBackupKey),
		})
		if !errors.Is(err, ErrDatabaseOperationInProgress) {
			t.Fatalf("expected ErrDatabaseOperationInProgress while store is open, got %v", err)
		}
	})

	t.Run("external_process_holding_wal_lock_blocks_convert", func(t *testing.T) {
		root := t.TempDir()
		dbDir := filepath.Join(root, "db")
		_ = os.MkdirAll(dbDir, 0o700)
		dbPath := filepath.Join(dbDir, "blazelog.db")
		createRichPlainDB(t, dbPath, len(migrations), true)

		readyFile := filepath.Join(root, "holder-ready")
		cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestHelperHoldPlainWALProcess$")
		cmd.Env = append(os.Environ(),
			"BLAZELOG_TEST_HOLD_WAL_DB="+dbPath,
			"BLAZELOG_TEST_HOLD_WAL_READY="+readyFile,
		)
		if err := cmd.Start(); err != nil {
			t.Fatalf("start helper process: %v", err)
		}
		defer func() {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}()

		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			if _, err := os.Stat(readyFile); err == nil {
				break
			}
			time.Sleep(25 * time.Millisecond)
		}
		if _, err := os.Stat(readyFile); err != nil {
			t.Fatal("helper process did not open WAL DB in time")
		}

		_, err := ConvertDatabase(ctx, &ConvertOptions{
			DBPath:    dbPath,
			BackupDir: filepath.Join(root, "backup"),
			WorkDir:   filepath.Join(root, "work"),
			NewDBKey:  []byte(testKeyV1),
			BackupKey: []byte(testBackupKey),
			MasterKey: []byte(testMasterKey),
		})
		if !errors.Is(err, ErrDatabaseOperationInProgress) {
			t.Fatalf("expected ErrDatabaseOperationInProgress while external WAL process holds DB, got %v", err)
		}
	})
}

// TestHelperHoldPlainWALProcess is a subprocess helper for TestDBConvert_FailureModesConcurrencyAndSpace.
func TestHelperHoldPlainWALProcess(t *testing.T) {
	dbPath := os.Getenv("BLAZELOG_TEST_HOLD_WAL_DB")
	readyFile := os.Getenv("BLAZELOG_TEST_HOLD_WAL_READY")
	if dbPath == "" || readyFile == "" {
		return
	}
	db, err := sql.Open("sqlite3", "file:"+dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var cnt int
	if err := db.QueryRowContext(context.Background(), "SELECT count(*) FROM users").Scan(&cnt); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(readyFile, []byte("ready"), 0o600)
	time.Sleep(30 * time.Second)
}

func TestSQLCipher_OpenRecoversHotRollbackJournalAndPartialWALCheckpoint(t *testing.T) {
	ctx := context.Background()
	key := []byte(testKeyV1)
	master := []byte(testMasterKey)

	t.Run("valid_blazelog_db_with_hot_rollback_journal_recovers_in_Open", func(t *testing.T) {
		dir := t.TempDir()
		dbPath := filepath.Join(dir, "hotjournal.db")

		// Initialize valid BlazeLog DB and switch to DELETE mode.
		store := NewSQLiteStorage(dbPath, master, key)
		if err := store.Init(); err != nil {
			t.Fatal(err)
		}
		if err := store.Users().Create(ctx, &models.User{
			ID:           "u-hot-1",
			Username:     "hotjournaluser",
			Email:        "hot@synthetic.test",
			PasswordHash: "hash-hot",
			Role:         models.RoleAdmin,
			CreatedAt:    time.Now(),
			UpdatedAt:    time.Now(),
		}); err != nil {
			_ = store.Close()
			t.Fatal(err)
		}
		var jm string
		if err := store.DB().QueryRowContext(ctx, "PRAGMA journal_mode = DELETE").Scan(&jm); err != nil || !strings.EqualFold(jm, "delete") {
			_ = store.Close()
			t.Fatalf("switch to DELETE: jm=%q err=%v", jm, err)
		}
		_ = store.Close()

		// Open in DELETE mode with cache_size=1 so SQLite genuinely syncs the hot -journal
		// header and spills dirty pages to the main DB before commit, then snapshot main DB +
		// hot -journal and corrupt page 1 in the main DB to prove recovery REQUIRES -journal!
		rawDB, holder, err := openEncryptedForMaintenance(dbPath, key, false, false)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := rawDB.ExecContext(ctx, "PRAGMA cache_size = 1"); err != nil {
			_ = rawDB.Close()
			holder.zeroKey()
			t.Fatal(err)
		}
		tx, err := rawDB.BeginTx(ctx, nil)
		if err != nil {
			_ = rawDB.Close()
			holder.zeroKey()
			t.Fatal(err)
		}
		if _, err := tx.ExecContext(ctx, "CREATE TABLE uncommitted_crash_table (id INTEGER PRIMARY KEY, pad TEXT)"); err != nil {
			_ = tx.Rollback()
			_ = rawDB.Close()
			holder.zeroKey()
			t.Fatal(err)
		}
		bigPad := strings.Repeat("Z", 12000)
		for i := 0; i < 6; i++ {
			if _, err := tx.ExecContext(ctx, "INSERT INTO uncommitted_crash_table VALUES (?, ?)", i, bigPad); err != nil {
				_ = tx.Rollback()
				_ = rawDB.Close()
				holder.zeroKey()
				t.Fatal(err)
			}
		}
		dbBytes, err := os.ReadFile(dbPath)
		if err != nil {
			_ = tx.Rollback()
			_ = rawDB.Close()
			holder.zeroKey()
			t.Fatal(err)
		}
		journalBytes, err := os.ReadFile(dbPath + "-journal")
		if err != nil || len(journalBytes) == 0 {
			_ = tx.Rollback()
			_ = rawDB.Close()
			holder.zeroKey()
			t.Fatalf("expected non-empty hot -journal, err=%v len=%d", err, len(journalBytes))
		}
		_ = tx.Rollback()
		_ = rawDB.Close()
		holder.zeroKey()

		// Damage page 1 in dbBytes (simulating torn page-1 write before crash; valid original page 1 is in -journal).
		for i := 100; i < 200; i++ {
			dbBytes[i] ^= 0xAA
		}
		crashDir := t.TempDir()
		crashPath := filepath.Join(crashDir, "crashed.db")
		if err := os.WriteFile(crashPath, dbBytes, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(crashPath+"-journal", journalBytes, 0o600); err != nil {
			t.Fatal(err)
		}

		// Confirm immutable=1 alone fails (proving -journal playback is truly required!).
		roCheck := NewSQLiteStorage(crashPath, master, key)
		if err := roCheck.validateReadOnly(crashPath); err == nil {
			t.Fatal("expected validateReadOnly(immutable=1) to fail on torn page 1")
		}

		// Now Open() must recover via private-copy validation and open cleanly!
		recovered := NewSQLiteStorage(crashPath, master, key)
		if err := recovered.Open(); err != nil {
			t.Fatalf("Open() failed to recover valid BlazeLog DB with hot -journal: %v", err)
		}
		defer recovered.Close()

		u, err := recovered.Users().GetByUsername(ctx, "hotjournaluser")
		if err != nil || u == nil {
			t.Fatalf("recovered user missing: %+v err=%v", u, err)
		}
		if err := checkSQLiteIntegrity(ctx, recovered.DB()); err != nil {
			t.Fatalf("integrity_check after hot-journal recovery: %v", err)
		}
	})

	t.Run("valid_blazelog_db_with_torn_page1_and_complete_wal_recovers_in_Open", func(t *testing.T) {
		dir := t.TempDir()
		dbPath := filepath.Join(dir, "tornwal.db")
		store := NewSQLiteStorage(dbPath, master, key)
		if err := store.Init(); err != nil {
			t.Fatal(err)
		}
		_ = store.Close()

		// Write a schema update (which puts a fresh page 1 into -wal) without checkpointing on close.
		dsn, err := buildSQLiteURI(dbPath, "rw")
		if err != nil {
			t.Fatal(err)
		}
		drv := &sqlite3.SQLiteDriver{
			KeyHook: func(conn *sqlite3.SQLiteConn) error {
				if err := conn.SetNoCkptOnClose(true); err != nil {
					return err
				}
				if err := conn.Key(key); err != nil {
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
				_, err := conn.Exec("PRAGMA wal_autocheckpoint = 0", nil)
				return err
			},
		}
		wdb := sql.OpenDB(&sqlCipherConnector{dsn: dsn, drv: drv})
		wdb.SetMaxOpenConns(1)
		if _, err := wdb.ExecContext(ctx, "PRAGMA user_version = 55; INSERT INTO projects (id, name, created_at, updated_at) VALUES ('p-wal-1', 'wal-proj', '2026-12-26T10:00:00Z', '2026-12-26T10:00:00Z')"); err != nil {
			_ = wdb.Close()
			t.Fatal(err)
		}
		_ = wdb.Close()

		// Corrupt page 1 of main DB while keeping complete -wal intact (simulates crash mid-checkpoint).
		dbBytes, err := os.ReadFile(dbPath)
		if err != nil {
			t.Fatal(err)
		}
		for i := 100; i < 200; i++ {
			dbBytes[i] ^= 0xFF
		}
		if err := os.WriteFile(dbPath, dbBytes, 0o600); err != nil {
			t.Fatal(err)
		}

		// Confirm immutable=1 fails on torn page 1, while Open() recovers via private copy!
		reopen := NewSQLiteStorage(dbPath, master, key)
		if err := reopen.validateReadOnly(dbPath); err == nil {
			t.Fatal("expected validateReadOnly to fail on torn page 1")
		}
		if err := reopen.Open(); err != nil {
			t.Fatalf("Open() failed on torn page 1 with valid -wal: %v", err)
		}
		defer reopen.Close()
		p, err := reopen.Projects().GetByName(ctx, "wal-proj")
		if err != nil || p == nil {
			t.Fatalf("WAL project missing after recovery: %+v err=%v", p, err)
		}
	})
}

func TestBackupCrypto_StreamingEdgeCases(t *testing.T) {
	key := []byte(testBackupKey)
	wrongKey := []byte(testKeyV1)
	dir := t.TempDir()

	sizes := []int{0, 1, 65535, 65536, 65537, 200000}
	for _, sz := range sizes {
		t.Run(fmt.Sprintf("size_%d", sz), func(t *testing.T) {
			plain := make([]byte, sz)
			_, _ = rand.Read(plain)
			encPath := filepath.Join(dir, fmt.Sprintf("f_%d.enc", sz))
			decPath := filepath.Join(dir, fmt.Sprintf("f_%d.dec", sz))

			pSHA, sSHA, pSize, err := encryptStreamToFile(bytes.NewReader(plain), encPath, key, "op-1", "test.db")
			if err != nil {
				t.Fatalf("encrypt size %d: %v", sz, err)
			}
			if pSize != int64(sz) {
				t.Fatalf("size mismatch: got %d, want %d", pSize, sz)
			}

			dpSHA, dsSHA, dpSize, err := decryptFileToFile(encPath, decPath, key, "op-1", "test.db")
			if err != nil {
				t.Fatalf("decrypt size %d: %v", sz, err)
			}
			if dpSHA != pSHA || dsSHA != sSHA || dpSize != pSize {
				t.Fatalf("hash/size mismatch on decrypt")
			}
			got, err := os.ReadFile(decPath)
			if err != nil || !bytes.Equal(got, plain) {
				t.Fatalf("decrypted bytes mismatch for size %d", sz)
			}

			// Wrong key, wrong filename AAD, wrong opID AAD must all fail.
			if _, _, _, err := decryptFileToFile(encPath, decPath+".bad1", wrongKey, "op-1", "test.db"); err == nil {
				t.Fatal("expected decrypt failure with wrong key")
			}
			if _, _, _, err := decryptFileToFile(encPath, decPath+".bad2", key, "op-1", "other.db"); err == nil {
				t.Fatal("expected decrypt failure with swapped filename AAD")
			}
			if _, _, _, err := decryptFileToFile(encPath, decPath+".bad3", key, "op-2", "test.db"); err == nil {
				t.Fatal("expected decrypt failure with swapped opID AAD")
			}
			// Partial failed outputs must be cleaned up automatically.
			for _, bad := range []string{decPath + ".bad1", decPath + ".bad2", decPath + ".bad3"} {
				if _, err := os.Lstat(bad); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("failed decrypt left partial file behind: %s", bad)
				}
			}
		})
	}
}

func TestDBConvert_SecurityStateFileCollisionsAbortAndRotateInterruptions(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("offline conversion is refused on Windows")
	}
	ctx := context.Background()

	t.Run("state_file_collisions_refused_before_any_write", func(t *testing.T) {
		root := t.TempDir()
		dbDir := filepath.Join(root, "db")
		_ = os.MkdirAll(dbDir, 0o700)
		dbPath := filepath.Join(dbDir, "blazelog.db")
		createRichPlainDB(t, dbPath, len(migrations), false)
		before := dirSnapshot(t, dbDir)

		arbitraryFile := filepath.Join(root, "existing-config.yaml")
		if err := os.WriteFile(arbitraryFile, []byte("keep-me: true\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		for name, badState := range map[string]string{
			"equals_db":      dbPath,
			"equals_wal":     dbPath + "-wal",
			"equals_dblock":  dbLockPath(dbPath),
			"inside_backup":  filepath.Join(root, "bkp", "state.json"),
			"inside_work":    filepath.Join(root, "work", "state.json"),
			"existing_dir":   dbDir,
			"arbitrary_file": arbitraryFile,
		} {
			_, err := ConvertDatabase(ctx, &ConvertOptions{
				DBPath:    dbPath,
				BackupDir: filepath.Join(root, "bkp"),
				WorkDir:   filepath.Join(root, "work"),
				StateFile: badState,
				NewDBKey:  []byte(testKeyV1),
				BackupKey: []byte(testBackupKey),
				MasterKey: []byte(testMasterKey),
			})
			if err == nil {
				t.Fatalf("case %s: expected --state-file collision to be refused", name)
			}
		}
		if got, err := os.ReadFile(arbitraryFile); err != nil || string(got) != "keep-me: true\n" {
			t.Fatalf("existing arbitrary file was modified by refused --state-file: %q err=%v", string(got), err)
		}
		// Combining --unencrypted-backup with BLAZELOG_BACKUP_KEY must fail BEFORE creating marker or backup.
		if _, err := ConvertDatabase(ctx, &ConvertOptions{
			DBPath:            dbPath,
			BackupDir:         filepath.Join(root, "bkp-contradict"),
			WorkDir:           filepath.Join(root, "work"),
			NewDBKey:          []byte(testKeyV1),
			BackupKey:         []byte(testBackupKey),
			MasterKey:         []byte(testMasterKey),
			UnencryptedBackup: true,
		}); err == nil {
			t.Fatal("expected --unencrypted-backup + BLAZELOG_BACKUP_KEY to be refused upfront")
		}
		if _, err := os.Lstat(filepath.Join(root, "bkp-contradict")); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("contradictory --unencrypted-backup + key created backup dir: err=%v", err)
		}
		assertSnapshotEqual(t, before, dirSnapshot(t, dbDir))
	})

	t.Run("abort_pre_rename_steps_and_rotate_step5_requires_old_key", func(t *testing.T) {
		for _, targetStep := range []DBOperationStep{
			StepOriginalCheckpointStarted,
			StepCheckpointVerified,
			StepExportDone,
			StepSwapPrepared,
		} {
			root := t.TempDir()
			dbDir := filepath.Join(root, "db")
			_ = os.MkdirAll(dbDir, 0o700)
			dbPath := filepath.Join(dbDir, "blazelog.db")
			createRichPlainDB(t, dbPath, len(migrations), false)
			bkpDir := filepath.Join(root, "bkp")

			errStop := errors.New("stop for abort")
			_, err := ConvertDatabase(ctx, &ConvertOptions{
				DBPath:    dbPath,
				BackupDir: bkpDir,
				WorkDir:   filepath.Join(root, "work"),
				NewDBKey:  []byte(testKeyV1),
				BackupKey: []byte(testBackupKey),
				MasterKey: []byte(testMasterKey),
				hooks: &convertHooks{
					afterStep: func(s DBOperationStep) error {
						if s == targetStep {
							return errStop
						}
						return nil
					},
				},
			})
			if !errors.Is(err, errStop) {
				t.Fatalf("step %s: expected stop error, got %v", targetStep, err)
			}
			if err := AbortDatabaseOperation(ctx, AbortOptions{DBPath: dbPath}); err != nil {
				t.Fatalf("abort at pre-rename step %s failed: %v", targetStep, err)
			}
			// Backup directory must NEVER be deleted by abort.
			if _, err := os.Stat(filepath.Join(bkpDir, backupManifestName)); err != nil {
				t.Fatalf("abort at %s unexpectedly removed backup manifest: %v", targetStep, err)
			}
		}

		// Rotate-key interrupted at Step 5 requires BLAZELOG_OLD_DB_KEY to abort, and resumes cleanly.
		root := t.TempDir()
		dbDir := filepath.Join(root, "db")
		_ = os.MkdirAll(dbDir, 0o700)
		dbPath := filepath.Join(dbDir, "blazelog.db")
		createRichPlainDB(t, dbPath, len(migrations), false)
		if _, err := ConvertDatabase(ctx, &ConvertOptions{
			DBPath:            dbPath,
			BackupDir:         filepath.Join(root, "bkp-plain"),
			WorkDir:           filepath.Join(root, "work"),
			NewDBKey:          []byte(testKeyV1),
			MasterKey:         []byte(testMasterKey),
			UnencryptedBackup: true,
		}); err != nil {
			t.Fatalf("unencrypted-backup convert failed: %v", err)
		}

		// Duplicate BackupKey == NewDBKey and wrong OldDBKey refused.
		if _, err := RotateDatabaseKey(ctx, &RotateKeyOptions{
			DBPath:    dbPath,
			BackupDir: filepath.Join(root, "bkp-bad1"),
			WorkDir:   filepath.Join(root, "work"),
			OldDBKey:  []byte(testKeyV1),
			NewDBKey:  []byte(testKeyV2),
			BackupKey: []byte(testKeyV2),
		}); err == nil {
			t.Fatal("expected duplicate BackupKey == NewDBKey refusal")
		}
		if _, err := RotateDatabaseKey(ctx, &RotateKeyOptions{
			DBPath:    dbPath,
			BackupDir: filepath.Join(root, "bkp-bad2"),
			WorkDir:   filepath.Join(root, "work"),
			OldDBKey:  []byte("SYNTHETIC_WRONG_OLD_KEY_32BYTES!"),
			NewDBKey:  []byte(testKeyV2),
			BackupKey: []byte(testBackupKey),
		}); err == nil {
			t.Fatal("expected wrong OldDBKey refusal")
		}

		errStop := errors.New("stop rotate step 5")
		_, err := RotateDatabaseKey(ctx, &RotateKeyOptions{
			DBPath:    dbPath,
			BackupDir: filepath.Join(root, "bkp-rot5"),
			WorkDir:   filepath.Join(root, "work"),
			OldDBKey:  []byte(testKeyV1),
			NewDBKey:  []byte(testKeyV2),
			BackupKey: []byte(testBackupKey),
			MasterKey: []byte(testMasterKey),
			hooks: &convertHooks{
				afterStep: func(s DBOperationStep) error {
					if s == StepOriginalCheckpointStarted {
						return errStop
					}
					return nil
				},
			},
		})
		if !errors.Is(err, errStop) {
			t.Fatalf("expected rotate stop, got %v", err)
		}
		if err := AbortDatabaseOperation(ctx, AbortOptions{DBPath: dbPath}); err == nil {
			t.Fatal("expected abort of rotate-key at Step 5 without OldDBKey to fail")
		}
		if _, err := ResumeDatabaseOperation(ctx, &ResumeOptions{
			DBPath:    dbPath,
			OldDBKey:  []byte(testKeyV1),
			NewDBKey:  []byte(testKeyV2),
			BackupKey: []byte(testBackupKey),
			MasterKey: []byte(testMasterKey),
		}); err != nil {
			t.Fatalf("resume rotate-key at Step 5 failed: %v", err)
		}
	})

	t.Run("convert_plain_db_with_hot_rollback_journal", func(t *testing.T) {
		root := t.TempDir()
		dbDir := filepath.Join(root, "db")
		_ = os.MkdirAll(dbDir, 0o700)
		srcPath := filepath.Join(root, "src.db")
		createRichPlainDB(t, srcPath, len(migrations), false)

		rawDB, err := sql.Open("sqlite3", "file:"+srcPath)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = rawDB.ExecContext(ctx, "PRAGMA journal_mode = DELETE; PRAGMA cache_size = 1;")
		tx, err := rawDB.BeginTx(ctx, nil)
		if err != nil {
			_ = rawDB.Close()
			t.Fatal(err)
		}
		bigMsg := strings.Repeat("J", 12000)
		for i := 0; i < 6; i++ {
			_, _ = tx.ExecContext(ctx,
				"INSERT INTO users (id, username, email, password_hash, role, created_at, updated_at) VALUES (?, ?, ?, ?, 'viewer', '2026-12-26T10:00:00Z', '2026-12-26T10:00:00Z')",
				fmt.Sprintf("u-uncommitted-%d", i), fmt.Sprintf("uncommitted_%d", i), fmt.Sprintf("u%d@synthetic.test", i), bigMsg,
			)
		}
		dbBytes, err := os.ReadFile(srcPath)
		if err != nil {
			_ = tx.Rollback()
			_ = rawDB.Close()
			t.Fatal(err)
		}
		jBytes, err := os.ReadFile(srcPath + "-journal")
		if err != nil || len(jBytes) == 0 {
			_ = tx.Rollback()
			_ = rawDB.Close()
			t.Fatalf("expected hot plain -journal, err=%v len=%d", err, len(jBytes))
		}
		_ = tx.Rollback()
		_ = rawDB.Close()

		dbPath := filepath.Join(dbDir, "blazelog.db")
		if err := os.WriteFile(dbPath, dbBytes, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(dbPath+"-journal", jBytes, 0o600); err != nil {
			t.Fatal(err)
		}

		res, err := ConvertDatabase(ctx, &ConvertOptions{
			DBPath:    dbPath,
			BackupDir: filepath.Join(root, "bkp"),
			WorkDir:   filepath.Join(root, "work"),
			NewDBKey:  []byte(testKeyV1),
			BackupKey: []byte(testBackupKey),
			MasterKey: []byte(testMasterKey),
		})
		if err != nil {
			t.Fatalf("convert plain DB with hot -journal failed: %v", err)
		}
		if res.TableCounts["users"] != 2 {
			t.Fatalf("expected uncommitted journal user rolled back (want 2 users, got %d)", res.TableCounts["users"])
		}
	})
}

func TestDBConvert_WindowsRefusalAndVerify(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows-specific refusal and verify test")
	}
	ctx := context.Background()
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "win.db")
	store := NewSQLiteStorage(dbPath, []byte(testMasterKey), []byte(testKeyV1))
	if err := store.Init(); err != nil {
		t.Fatal(err)
	}
	_ = store.Close()

	before := dirSnapshot(t, dir)
	if _, err := ConvertDatabase(ctx, &ConvertOptions{DBPath: dbPath, BackupDir: filepath.Join(dir, "bkp"), NewDBKey: []byte(testKeyV1), BackupKey: []byte(testBackupKey)}); !errors.Is(err, ErrDatabaseConversionUnsupportedOS) {
		t.Fatalf("ConvertDatabase on Windows: got %v, want ErrDatabaseConversionUnsupportedOS", err)
	}
	if _, err := RotateDatabaseKey(ctx, &RotateKeyOptions{DBPath: dbPath, BackupDir: filepath.Join(dir, "bkp"), OldDBKey: []byte(testKeyV1), NewDBKey: []byte(testKeyV2), BackupKey: []byte(testBackupKey)}); !errors.Is(err, ErrDatabaseConversionUnsupportedOS) {
		t.Fatalf("RotateDatabaseKey on Windows: got %v, want ErrDatabaseConversionUnsupportedOS", err)
	}
	if _, err := ResumeDatabaseOperation(ctx, &ResumeOptions{DBPath: dbPath, NewDBKey: []byte(testKeyV1)}); !errors.Is(err, ErrDatabaseConversionUnsupportedOS) {
		t.Fatalf("ResumeDatabaseOperation on Windows: got %v, want ErrDatabaseConversionUnsupportedOS", err)
	}
	if err := AbortDatabaseOperation(ctx, AbortOptions{DBPath: dbPath}); !errors.Is(err, ErrDatabaseConversionUnsupportedOS) {
		t.Fatalf("AbortDatabaseOperation on Windows: got %v, want ErrDatabaseConversionUnsupportedOS", err)
	}
	if _, err := RollbackDatabase(ctx, &RollbackOptions{BackupDir: filepath.Join(dir, "bkp"), TargetDir: filepath.Join(dir, "tgt"), AcceptDataLoss: true}); !errors.Is(err, ErrDatabaseConversionUnsupportedOS) {
		t.Fatalf("RollbackDatabase on Windows: got %v, want ErrDatabaseConversionUnsupportedOS", err)
	}
	assertSnapshotEqual(t, before, dirSnapshot(t, dir))

	if _, err := VerifyDatabase(ctx, VerifyOptions{DBPath: dbPath, DBKey: []byte(testKeyV1), MasterKey: []byte(testMasterKey)}); err != nil {
		t.Fatalf("VerifyDatabase on Windows failed: %v", err)
	}
}

func TestAbortLiveSource(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("offline conversion")
	}
	for _, step := range []DBOperationStep{StepColdCopyVerified, StepTrialRestoreVerified} {
		for _, change := range []string{"main", "wal", "checkpoint", "damaged", "foreign"} {
			t.Run(string(step)+"/"+change, func(t *testing.T) {
				ctx := t.Context()
				path := filepath.Join(t.TempDir(), "live.db")
				createRichPlainDB(t, path, len(migrations), change == "wal" || change == "checkpoint")
				stop := errors.New("stop")
				_, err := ConvertDatabase(ctx, &ConvertOptions{DBPath: path, BackupDir: t.TempDir(), WorkDir: t.TempDir(), NewDBKey: []byte(testKeyV1), BackupKey: []byte(testBackupKey), MasterKey: []byte(testMasterKey), hooks: &convertHooks{afterStep: func(s DBOperationStep) error {
					if s == step {
						return stop
					}
					return nil
				}}})
				if !errors.Is(err, stop) {
					t.Fatal(err)
				}
				if change == "damaged" {
					if err := os.Truncate(path, 64); err != nil {
						t.Fatal(err)
					}
				} else {
					drv := &sqlite3.SQLiteDriver{KeyHook: func(c *sqlite3.SQLiteConn) error { return c.SetNoCkptOnClose(change == "wal") }}
					db := sql.OpenDB(&sqlCipherConnector{dsn: "file:" + path, drv: drv})
					query := "PRAGMA user_version=741"
					if change == "foreign" {
						query = "CREATE TABLE unrelated(x)"
					}
					if _, err := db.ExecContext(ctx, query); err != nil {
						t.Fatal(err)
					}
					if err := db.Close(); err != nil {
						t.Fatal(err)
					}
					if _, err := os.Stat(path + "-wal"); (change == "wal" && err != nil) || (change == "checkpoint" && !os.IsNotExist(err)) {
						t.Fatalf("unexpected WAL state: %v", err)
					}
				}
				before, _, err := hashRegularFile(path)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := ResumeDatabaseOperation(ctx, &ResumeOptions{DBPath: path, NewDBKey: []byte(testKeyV1), BackupKey: []byte(testBackupKey), MasterKey: []byte(testMasterKey)}); err == nil {
					t.Fatal("resumed changed source")
				}
				err = AbortDatabaseOperation(ctx, AbortOptions{DBPath: path})
				bad := change == "damaged" || change == "foreign"
				if (err != nil) != bad {
					t.Fatalf("abort: %v", err)
				}
				if _, err := os.Stat(opStateMarkerPath(path)); (bad && err != nil) || (!bad && !os.IsNotExist(err)) {
					t.Fatalf("marker: %v", err)
				}
				if after, _, err := hashRegularFile(path); err != nil || before != after {
					t.Fatal("source changed")
				}
				if !bad {
					db, err := sql.Open("sqlite3", "file:"+path)
					if err != nil {
						t.Fatal(err)
					}
					defer db.Close()
					var version int
					if err := db.QueryRowContext(ctx, "PRAGMA user_version").Scan(&version); err != nil || version != 741 {
						t.Fatalf("new write: %d %v", version, err)
					}
				}
			})
		}
	}
}

// A process killed right after SQLite created its rollback journal leaves an empty file behind.
// Outside WAL mode, reading alone never removes it.
func TestDBConvert_EmptyJournalLeftByKilledProcess(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("offline conversion is refused on Windows")
	}
	ctx := context.Background()
	leaveJournal := func(dbPath string) {
		if err := os.WriteFile(dbPath+"-journal", nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	root := t.TempDir()
	dbPath := filepath.Join(root, "db", "blazelog.db")
	if err := os.Mkdir(filepath.Dir(dbPath), 0o700); err != nil {
		t.Fatal(err)
	}
	createRichPlainDB(t, dbPath, len(migrations), true)
	if _, _, err := recoverAndCheckpointToDelete(ctx, dbPath, OpConvert, nil, true, ""); err != nil {
		t.Fatal(err)
	}
	leaveJournal(dbPath)

	errKilled := errors.New("killed")
	opts := &ConvertOptions{
		DBPath: dbPath, BackupDir: filepath.Join(root, "cold-1"), WorkDir: filepath.Join(root, "work"),
		NewDBKey: []byte(testKeyV1), BackupKey: []byte(testBackupKey), MasterKey: []byte(testMasterKey),
		hooks: &convertHooks{afterStep: func(s DBOperationStep) error {
			if s == StepOriginalCheckpointStarted {
				leaveJournal(dbPath)
				return errKilled
			}
			return nil
		}},
	}
	if _, err := ConvertDatabase(ctx, opts); !errors.Is(err, errKilled) {
		t.Fatalf("convert with an empty journal: %v", err)
	}
	if _, err := ResumeDatabaseOperation(ctx, &ResumeOptions{
		DBPath: dbPath, NewDBKey: opts.NewDBKey, BackupKey: opts.BackupKey, MasterKey: opts.MasterKey,
	}); err != nil {
		t.Fatalf("resume with an empty journal: %v", err)
	}
	leaveJournal(dbPath)
	res, err := RotateDatabaseKey(ctx, &RotateKeyOptions{
		DBPath: dbPath, BackupDir: filepath.Join(root, "cold-2"), WorkDir: opts.WorkDir,
		OldDBKey: []byte(testKeyV1), NewDBKey: []byte(testKeyV2), BackupKey: opts.BackupKey, MasterKey: opts.MasterKey,
	})
	if err != nil {
		t.Fatalf("rotate with an empty journal: %v", err)
	}
	if res.TableCounts["users"] != 3 {
		t.Fatalf("users = %d, want 3", res.TableCounts["users"])
	}
	if err := assertNoSidecars(dbPath); err != nil {
		t.Fatal(err)
	}
}

func TestOpenIgnoresEmptyJournal(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "blazelog.db")
	store := NewSQLiteStorage(dbPath, []byte(testKeyV1), []byte(testMasterKey))
	if err := store.Init(); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dbPath+"-journal", nil, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("BLAZELOG_TEMP_DIR", dbPath) // a file: no place for a full copy
	store = NewSQLiteStorage(dbPath, []byte(testKeyV1), []byte(testMasterKey))
	if err := store.Open(); err != nil {
		t.Fatalf("empty journal needs a full copy of the database: %v", err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
}

// The unchanged original must become usable again even when it never passed the checks.
func TestAbortUnchangedDamagedSource(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("offline conversion")
	}
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "live.db")
	createRichPlainDB(t, path, len(migrations), false)
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteAt(bytes.Repeat([]byte{0xff}, 4096), 3*4096); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	before, _, err := hashRegularFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ConvertDatabase(ctx, &ConvertOptions{DBPath: path, BackupDir: t.TempDir(), WorkDir: t.TempDir(), NewDBKey: []byte(testKeyV1), BackupKey: []byte(testBackupKey), MasterKey: []byte(testMasterKey)}); err == nil {
		t.Fatal("converted a damaged database")
	}
	if _, err := os.Stat(opStateMarkerPath(path)); err != nil {
		t.Fatalf("marker: %v", err)
	}
	if err := AbortDatabaseOperation(ctx, AbortOptions{DBPath: path}); err != nil {
		t.Fatalf("abort: %v", err)
	}
	if after, _, err := hashRegularFile(path); err != nil || before != after {
		t.Fatalf("source changed: %v", err)
	}
	if err := checkOpMarkerAbsent(path); err != nil {
		t.Fatal(err)
	}
}

func TestDBCompare_DetectsEverySchemaAndRowDifference(t *testing.T) {
	ctx := t.Context()
	open := func(change string) *sql.DB {
		db, err := sql.Open("sqlite3", "file:"+filepath.Join(t.TempDir(), "x.db"))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = db.Close() })
		db.SetMaxOpenConns(1)
		if _, err := db.ExecContext(ctx, `
			CREATE TABLE schema_migrations (version INTEGER PRIMARY KEY, name TEXT);
			INSERT INTO schema_migrations VALUES (1,'one'),(2,'two');
			CREATE TABLE seq (id INTEGER PRIMARY KEY AUTOINCREMENT, v TEXT);
			INSERT INTO seq(v) VALUES ('a'),('b');
			CREATE TABLE pair (a TEXT, b TEXT, role TEXT, PRIMARY KEY (a, b));
			INSERT INTO pair VALUES ('p1','u1','viewer'),('p1','u2','viewer'),('p2','u1','viewer');
			CREATE INDEX pair_role ON pair(role);
			CREATE VIEW v AS SELECT a FROM pair;
			CREATE TRIGGER trg AFTER DELETE ON pair BEGIN DELETE FROM seq WHERE v = old.a; END;
			PRAGMA user_version = 5; PRAGMA application_id = 7;`+change); err != nil {
			t.Fatal(err)
		}
		return db
	}
	base := open("")
	want, err := computeLogicalSnapshot(ctx, base)
	if err != nil {
		t.Fatal(err)
	}
	for name, change := range map[string]string{
		"nothing":              "",
		"table definition":     "ALTER TABLE seq ADD COLUMN extra TEXT",
		"index definition":     "DROP INDEX pair_role; CREATE INDEX pair_role ON pair(role, a)",
		"index missing":        "DROP INDEX pair_role",
		"view definition":      "DROP VIEW v; CREATE VIEW v AS SELECT b FROM pair",
		"trigger definition":   "DROP TRIGGER trg; CREATE TRIGGER trg AFTER DELETE ON pair BEGIN DELETE FROM seq WHERE v = old.b; END",
		"trigger missing":      "DROP TRIGGER trg",
		"sequence":             "UPDATE sqlite_sequence SET seq = 9 WHERE name = 'seq'",
		"row missing":          "DROP TRIGGER trg; DELETE FROM pair WHERE a = 'p2'; CREATE TRIGGER trg AFTER DELETE ON pair BEGIN DELETE FROM seq WHERE v = old.a; END",
		"row added":            "INSERT INTO pair VALUES ('p3','u1','viewer')",
		"composite key":        "UPDATE pair SET b = 'u3' WHERE a = 'p1' AND b = 'u2'",
		"value":                "UPDATE pair SET role = 'admin' WHERE a = 'p2'",
		"migration history":    "UPDATE schema_migrations SET name = 'other' WHERE version = 2",
		"user_version":         "PRAGMA user_version = 6",
		"application_id":       "PRAGMA application_id = 8",
		"insertion order only": "DROP TRIGGER trg; DELETE FROM pair; INSERT INTO pair VALUES ('p2','u1','viewer'),('p1','u2','viewer'),('p1','u1','viewer'); CREATE TRIGGER trg AFTER DELETE ON pair BEGIN DELETE FROM seq WHERE v = old.a; END",
	} {
		t.Run(name, func(t *testing.T) {
			other := open(change)
			same := name == "nothing" || name == "insertion order only"
			if err := compareDatabasesFull(ctx, base, other); (err == nil) != same {
				t.Errorf("comparison: %v", err)
			}
			got, err := computeLogicalSnapshot(ctx, other)
			if err != nil {
				t.Fatal(err)
			}
			if (got.LogicalDigest == want.LogicalDigest) != same {
				t.Error("digest does not follow the content")
			}
		})
	}
}

func TestExactSelectReadsTablesInIndexOrder(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "blazelog.db")
	createRichPlainDB(t, dbPath, len(migrations), true)
	db, err := sql.Open("sqlite3", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx := t.Context()
	tables, err := expectedSchemaTables(len(migrations))
	if err != nil {
		t.Fatal(err)
	}
	for table := range tables {
		cols, orderCols, err := queryTableColumns(ctx, db, table)
		if err != nil {
			t.Fatal(err)
		}
		rows, err := db.QueryContext(ctx, "EXPLAIN QUERY PLAN "+buildExactSelectQuery(table, cols, orderCols))
		if err != nil {
			t.Fatal(err)
		}
		for rows.Next() {
			var id, parent, unused int
			var detail string
			if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
				t.Fatal(err)
			}
			if strings.Contains(detail, "TEMP B-TREE") {
				t.Errorf("%s is sorted in memory: %s", table, detail)
			}
		}
		if err := errors.Join(rows.Err(), rows.Close()); err != nil {
			t.Fatal(err)
		}
	}
}

// interruptAfter leaves a conversion that stopped after a step.
func interruptAfter(t *testing.T, step DBOperationStep) (dbPath, workDir string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("offline conversion is refused on Windows")
	}
	dbPath, workDir = filepath.Join(t.TempDir(), "blazelog.db"), t.TempDir()
	createRichPlainDB(t, dbPath, len(migrations), false)
	errKilled := errors.New("killed")
	if _, err := ConvertDatabase(t.Context(), &ConvertOptions{
		DBPath: dbPath, BackupDir: t.TempDir(), WorkDir: workDir,
		NewDBKey: []byte(testKeyV1), BackupKey: []byte(testBackupKey), MasterKey: []byte(testMasterKey),
		hooks: &convertHooks{afterStep: func(s DBOperationStep) error {
			if s == step {
				return errKilled
			}
			return nil
		}},
	}); !errors.Is(err, errKilled) {
		t.Fatalf("convert: %v", err)
	}
	return dbPath, workDir
}

func TestResumeAfterDeviceNumberChanged(t *testing.T) {
	dbPath, _ := interruptAfter(t, StepTargetVerified)
	rec, err := loadOpRecord(dbPath, "")
	if err != nil {
		t.Fatal(err)
	}
	rec.SourceCleanDev++ // as after a reboot
	if err := saveOpRecord(rec); err != nil {
		t.Fatal(err)
	}
	if _, err := ResumeDatabaseOperation(t.Context(), &ResumeOptions{
		DBPath: dbPath, NewDBKey: []byte(testKeyV1), BackupKey: []byte(testBackupKey), MasterKey: []byte(testMasterKey),
	}); err != nil {
		t.Fatal(err)
	}
}

func TestAbortReportsPlainCopyItCannotRemove(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores directory permissions")
	}
	dbPath, workDir := interruptAfter(t, StepTargetVerified)
	if err := os.Chmod(workDir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(workDir, 0o700) })
	if err := AbortDatabaseOperation(t.Context(), AbortOptions{DBPath: dbPath}); err == nil || !strings.Contains(err.Error(), workDir) {
		t.Fatalf("leftover working copy not reported: %v", err)
	}
	if _, err := os.Stat(opStateMarkerPath(dbPath)); err != nil {
		t.Fatalf("abort cannot be repeated: %v", err)
	}
	if err := os.Chmod(workDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := AbortDatabaseOperation(t.Context(), AbortOptions{DBPath: dbPath}); err != nil {
		t.Fatal(err)
	}
}

func TestHelperWriteProcess(t *testing.T) {
	path := os.Getenv("BLAZELOG_TEST_WRITE_DB")
	if path == "" {
		t.Skip("runs as a child process")
	}
	db, err := sql.Open("sqlite3", "file:"+path+"?mode=rw&_busy_timeout=0")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.ExecContext(t.Context(), os.Getenv("BLAZELOG_TEST_WRITE_SQL")); err != nil {
		t.Fatal(err)
	}
}

// A program that ignores the maintenance lock either fails to write or stops the conversion.
func TestConvertNeverLosesConcurrentWrite(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("offline conversion is refused on Windows")
	}
	const insert = "INSERT INTO projects (id, name, created_at, updated_at) VALUES ('late', 'late', '2026-12-26T10:00:00Z', '2026-12-26T10:00:00Z')"
	for _, step := range []DBOperationStep{StepCheckpointVerified, StepSwapped} {
		t.Run(string(step), func(t *testing.T) {
			ctx := t.Context()
			dbPath := filepath.Join(t.TempDir(), "blazelog.db")
			createRichPlainDB(t, dbPath, len(migrations), false)
			writer, err := sql.Open("sqlite3", "file:"+dbPath+"?_busy_timeout=0")
			if err != nil {
				t.Fatal(err)
			}
			defer writer.Close()
			// Enough rows to keep the original locked for a while.
			if _, err := writer.ExecContext(ctx, `WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i < 40000)
				INSERT INTO projects (id, name, created_at, updated_at) SELECT 'p'||i, 'p'||i, '2026-12-26T10:00:00Z', '2026-12-26T10:00:00Z' FROM n`); err != nil {
				t.Fatal(err)
			}
			done, written := make(chan struct{}), make(chan bool, 1)
			writeWhenUnlocked := func() {
				ok := false
				defer func() { written <- ok }()
				for locked := false; ; time.Sleep(200 * time.Microsecond) {
					select {
					case <-done:
						return
					default:
					}
					w, err := sql.Open("sqlite3", "file:"+dbPath+"?mode=rw&_busy_timeout=0")
					if err != nil {
						return
					}
					if locked {
						_, err = w.ExecContext(ctx, insert)
						ok = err == nil
					} else if _, err = w.ExecContext(ctx, "BEGIN EXCLUSIVE; ROLLBACK"); err != nil {
						locked = true
					}
					_ = w.Close()
					if ok {
						return
					}
				}
			}
			_, err = ConvertDatabase(ctx, &ConvertOptions{
				DBPath: dbPath, BackupDir: t.TempDir(), WorkDir: t.TempDir(),
				NewDBKey: []byte(testKeyV1), BackupKey: []byte(testBackupKey), MasterKey: []byte(testMasterKey),
				hooks: &convertHooks{beforeStep: func(s DBOperationStep) error {
					if s == step && step == StepCheckpointVerified {
						go writeWhenUnlocked()
					} else if s == step {
						// Another process: SQLite does not ask the kernel about locks of its own process.
						cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestHelperWriteProcess$")
						cmd.Env = append(os.Environ(), "BLAZELOG_TEST_WRITE_DB="+dbPath, "BLAZELOG_TEST_WRITE_SQL="+insert)
						out, err := cmd.CombinedOutput()
						if err != nil && !strings.Contains(string(out), "database is locked") {
							t.Errorf("the writer failed for another reason: %v: %s", err, out)
						}
						written <- err == nil
					}
					return nil
				}},
			})
			close(done)
			if err != nil {
				t.Logf("conversion stopped: %v", err)
			} else if <-written {
				t.Fatal("a committed row is missing after a successful conversion")
			}
		})
	}
}

func TestAbortKeepsNewerCommits(t *testing.T) {
	for _, step := range []DBOperationStep{StepOriginalCheckpointStarted, StepCheckpointVerified, StepTargetVerified, StepSwapPrepared} {
		t.Run(string(step), func(t *testing.T) {
			dbPath, _ := interruptAfter(t, step)
			db, err := sql.Open("sqlite3", dbPath)
			if err != nil {
				t.Fatal(err)
			}
			_, err = db.ExecContext(t.Context(), "UPDATE projects SET name = 'newer commit' WHERE id = 'proj-1'")
			if err := errors.Join(err, db.Close()); err != nil {
				t.Fatal(err)
			}
			newer, _, err := hashRegularFile(dbPath)
			if err != nil {
				t.Fatal(err)
			}
			if err := AbortDatabaseOperation(t.Context(), AbortOptions{DBPath: dbPath}); err != nil {
				t.Fatal(err)
			}
			if now, _, err := hashRegularFile(dbPath); err != nil || now != newer {
				t.Fatalf("abort changed the original: %v", err)
			}
		})
	}
}

func TestStateFileCannotBeTheMarker(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("offline conversion is refused on Windows")
	}
	dir, link := t.TempDir(), filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(dir, link); err != nil {
		t.Fatal(err)
	}
	createRichPlainDB(t, filepath.Join(dir, "blazelog.db"), len(migrations), false)
	_, err := ConvertDatabase(t.Context(), &ConvertOptions{
		DBPath: filepath.Join(link, "blazelog.db"), StateFile: filepath.Join(dir, "blazelog.db.dbop.json"), BackupDir: t.TempDir(), WorkDir: t.TempDir(),
		NewDBKey: []byte(testKeyV1), BackupKey: []byte(testBackupKey), MasterKey: []byte(testMasterKey),
	})
	if err == nil || !strings.Contains(err.Error(), "must not collide") {
		t.Fatalf("state file over the marker: %v", err)
	}
}

func resumeWith(t *testing.T, dbPath, stateFile, newKey string) error {
	t.Helper()
	_, err := ResumeDatabaseOperation(t.Context(), &ResumeOptions{
		DBPath: dbPath, StateFile: stateFile, NewDBKey: []byte(newKey), BackupKey: []byte(testBackupKey), MasterKey: []byte(testMasterKey),
	})
	return err
}

func fileSHA(t *testing.T, path string) string {
	t.Helper()
	sha, _, err := hashRegularFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return sha
}

func TestResumeNeedsIntactBackupBeforeSwap(t *testing.T) {
	damage := []func(dir string) error{
		func(dir string) error { return os.Remove(filepath.Join(dir, backupManifestName)) },
		func(dir string) error { return os.Remove(filepath.Join(dir, "blazelog.db.enc")) },
		func(dir string) error {
			return os.WriteFile(filepath.Join(dir, "blazelog.db.enc"), []byte("damaged"), 0o600)
		},
	}
	for i, step := range []DBOperationStep{StepColdCopyVerified, StepTrialRestoreVerified, StepOriginalCheckpointStarted, StepCheckpointVerified, StepExportStarted, StepExportDone, StepTargetVerified, StepSwapPrepared} {
		t.Run(string(step), func(t *testing.T) {
			t.Parallel()
			dbPath, _ := interruptAfter(t, step)
			rec, err := loadOpRecord(dbPath, "")
			if err != nil {
				t.Fatal(err)
			}
			if err := damage[i%len(damage)](rec.BackupDir); err != nil {
				t.Fatal(err)
			}
			before := fileSHA(t, dbPath)
			if err := resumeWith(t, dbPath, "", testKeyV1); err == nil || !strings.Contains(err.Error(), "cold backup") {
				t.Fatalf("resume without a usable backup: %v", err)
			}
			if fileSHA(t, dbPath) != before {
				t.Fatal("the original changed")
			}
			if err := AbortDatabaseOperation(t.Context(), AbortOptions{DBPath: dbPath}); err != nil {
				t.Fatalf("abort: %v", err)
			}
		})
	}
}

func TestResumeRefusesKeysTheOperationDidNotStartWith(t *testing.T) {
	for _, step := range []DBOperationStep{StepColdCopyVerified, StepCheckpointVerified, StepExportStarted, StepTargetVerified, StepSwapPrepared} {
		t.Run(string(step), func(t *testing.T) {
			t.Parallel()
			dbPath, _ := interruptAfter(t, step)
			rec, err := loadOpRecord(dbPath, "")
			if err != nil {
				t.Fatal(err)
			}
			_ = os.Remove(rec.StagingPath) // the export is then made again, with the key given to resume
			before := fileSHA(t, dbPath)
			for _, key := range []string{testBackupKey, testKeyV2} {
				if err := resumeWith(t, dbPath, "", key); err == nil || !strings.Contains(err.Error(), "BLAZELOG_DB_KEY") {
					t.Errorf("resume with another key: %v", err)
				}
			}
			if fileSHA(t, dbPath) != before {
				t.Fatal("the original changed")
			}
			if err := resumeWith(t, dbPath, "", testKeyV1); err != nil {
				t.Fatal(err)
			}
			raw, err := os.ReadFile(filepath.Join(rec.BackupDir, backupAuditRecordName))
			if err != nil || strings.Contains(string(raw), "new_key_check") {
				t.Fatalf("the finished record keeps the check value of the key: %v", err)
			}
		})
	}
}

func TestOperationRecordMustBelongToTheActiveOperation(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("offline conversion is refused on Windows")
	}
	ctx := t.Context()
	dbPath, state := filepath.Join(t.TempDir(), "blazelog.db"), filepath.Join(t.TempDir(), "op.json")
	createRichPlainDB(t, dbPath, len(migrations), false)
	if _, err := ConvertDatabase(ctx, &ConvertOptions{
		DBPath: dbPath, StateFile: state, BackupDir: t.TempDir(), WorkDir: t.TempDir(),
		NewDBKey: []byte(testKeyV1), BackupKey: []byte(testBackupKey), MasterKey: []byte(testMasterKey),
	}); err != nil {
		t.Fatal(err)
	}
	earlier, err := os.ReadFile(state)
	if err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(t.TempDir(), "earlier.json")
	if err := os.WriteFile(other, earlier, 0o600); err != nil {
		t.Fatal(err)
	}

	errKilled := errors.New("killed")
	for _, external := range []bool{true, false} {
		opts := &RotateKeyOptions{
			DBPath: dbPath, BackupDir: t.TempDir(), WorkDir: t.TempDir(),
			OldDBKey: []byte(testKeyV1), NewDBKey: []byte(testKeyV2), BackupKey: []byte(testBackupKey), MasterKey: []byte(testMasterKey),
			hooks: &convertHooks{afterStep: func(s DBOperationStep) error {
				if s == StepCheckpointVerified {
					return errKilled
				}
				return nil
			}},
		}
		given := other
		if external {
			opts.StateFile, given = state, state
		}
		if _, err := RotateDatabaseKey(ctx, opts); !errors.Is(err, errKilled) {
			t.Fatal(err)
		}
		current, _ := os.ReadFile(state)
		if err := os.WriteFile(state, earlier, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := resumeWith(t, dbPath, given, testKeyV1); err == nil || !strings.Contains(err.Error(), "state file") {
			t.Errorf("external=%v: resume with the record of an earlier operation: %v", external, err)
		}
		if err := AbortDatabaseOperation(ctx, AbortOptions{DBPath: dbPath, StateFile: given, OldDBKey: []byte(testKeyV1)}); err == nil || !strings.Contains(err.Error(), "state file") {
			t.Errorf("external=%v: abort with the record of an earlier operation: %v", external, err)
		}
		if err := checkOpMarkerAbsent(dbPath); err == nil {
			t.Fatalf("external=%v: the interrupted operation was released", external)
		}
		if external {
			if err := os.WriteFile(state, current, 0o600); err != nil {
				t.Fatal(err)
			}
		}
		if err := AbortDatabaseOperation(ctx, AbortOptions{DBPath: dbPath, OldDBKey: []byte(testKeyV1)}); err != nil {
			t.Fatal(err)
		}
	}
}

// Another operation that takes the lock during Init must never lose the database under it.
func TestInitHoldsTheMaintenanceLock(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "blazelog.db")
	release, stopped := make(chan struct{}), make(chan bool)
	go func() {
		for {
			select {
			case <-release:
				stopped <- false
				return
			default:
			}
			if _, err := os.Stat(dbPath); err != nil {
				continue
			}
			if lock, err := acquireDBLock(dbLockPath(dbPath), true, true, -1, -1); err == nil {
				<-release
				_ = lock.Close()
				stopped <- true
				return
			}
		}
	}()
	store := NewSQLiteStorage(dbPath, []byte(testMasterKey), []byte(testKeyV1))
	initErr := store.Init()
	_ = store.Close()
	close(release)
	taken := <-stopped
	t.Logf("lock taken by the other operation: %v, Init: %v", taken, initErr)
	if initErr != nil && !taken {
		t.Fatal(initErr)
	}
	again := NewSQLiteStorage(dbPath, []byte(testMasterKey), []byte(testKeyV1))
	defer again.Close()
	if err := again.Open(); err != nil {
		t.Fatalf("the new database is gone or incomplete: %v", err)
	}
}

func TestBackupDirectorySync(t *testing.T) {
	root := t.TempDir()
	parent := filepath.Join(root, "a")
	child := filepath.Join(parent, "b")
	leaf := filepath.Join(child, "backup")
	var got []string
	err := ensureDirSynced(leaf, 0o700, func(dir string) error {
		got = append(got, dir)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{leaf, child, parent, root}; !slices.Equal(got, want) {
		t.Fatalf("synced %v, want %v", got, want)
	}
}

func TestDBConvertCancelAcrossSwap(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("offline conversion is refused on Windows")
	}
	for _, step := range []DBOperationStep{StepLocked, StepSwapPrepared, StepSwapped} {
		t.Run(string(step), func(t *testing.T) {
			root := t.TempDir()
			dbPath := filepath.Join(root, "db", "test.db")
			if err := os.Mkdir(filepath.Dir(dbPath), 0o700); err != nil {
				t.Fatal(err)
			}
			createRichPlainDB(t, dbPath, len(migrations), true)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			work := filepath.Join(root, "work")
			res, err := ConvertDatabase(ctx, &ConvertOptions{
				DBPath: dbPath, BackupDir: filepath.Join(root, "backup"), WorkDir: work,
				KeyID: "v1", NewDBKey: []byte(testKeyV1), BackupKey: []byte(testBackupKey), MasterKey: []byte(testMasterKey),
				hooks: &convertHooks{beforeStep: func(s DBOperationStep) error {
					if s == StepLocked && step == StepLocked {
						cancel()
					}
					return nil
				}, afterStep: func(s DBOperationStep) error {
					if s == step {
						cancel()
					}
					return nil
				}},
			})
			if ctx.Err() == nil {
				t.Fatalf("did not reach %s: %v", step, err)
			}
			if entries, readErr := os.ReadDir(work); readErr != nil || len(entries) != 0 {
				t.Errorf("work directory after cancellation: %v, %v", entries, readErr)
			}
			if step == StepLocked {
				if !errors.Is(err, context.Canceled) {
					t.Fatalf("expected cancellation, got %v", err)
				}
				if err := checkOpMarkerAbsent(dbPath); err != nil {
					t.Fatal(err)
				}
				return
			}
			if step == StepSwapPrepared {
				if !errors.Is(err, context.Canceled) {
					t.Fatalf("expected cancellation, got %v", err)
				}
				rec, loadErr := loadOpRecord(dbPath, "")
				if loadErr != nil {
					t.Fatal(loadErr)
				}
				if rec.Step != StepSwapPrepared {
					t.Fatalf("expected prepared swap, got %s", rec.Step)
				}
				if err := verifyFileMatchesClean(dbPath, rec.SourceCleanSHA256); err != nil {
					t.Fatal(err)
				}
				res, err = ResumeDatabaseOperation(context.Background(), &ResumeOptions{
					DBPath: dbPath, NewDBKey: []byte(testKeyV1), BackupKey: []byte(testBackupKey), MasterKey: []byte(testMasterKey),
				})
			}
			if err != nil {
				t.Fatal(err)
			}
			if res.TableCounts["users"] != 3 {
				t.Fatal("missing users after conversion")
			}
		})
	}
}

func TestBackupDirectorySyncRetry(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "parent", "backup")
	injected := errors.New("sync failed")
	var attempts int
	sync := func(path string) error {
		if path == root {
			attempts++
			if attempts == 1 {
				return injected
			}
		}
		return nil
	}
	if err := ensureDirSynced(dir, 0o700, sync); !errors.Is(err, injected) {
		t.Fatalf("expected sync failure, got %v", err)
	}
	if err := ensureDirSynced(dir, 0o700, sync); err != nil {
		t.Fatal(err)
	}
	if attempts != 2 {
		t.Fatalf("synced existing ancestor %d times, want 2", attempts)
	}
}

func TestBackupDirectorySyncPreservesReplacement(t *testing.T) {
	for _, kind := range []string{"file", "directory"} {
		t.Run(kind, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "backup")
			injected := errors.New("sync failed")
			err := ensureDirSynced(dir, 0o700, func(path string) error {
				if err := os.Rename(path, path+".moved"); err != nil {
					t.Fatal(err)
				}
				if kind == "directory" {
					if err := os.Mkdir(path, 0o700); err != nil {
						t.Fatal(err)
					}
				} else if err := os.WriteFile(path, nil, 0o600); err != nil {
					t.Fatal(err)
				}
				return injected
			})
			if !errors.Is(err, injected) {
				t.Fatalf("expected sync failure, got %v", err)
			}
			if _, err := os.Lstat(dir); err != nil {
				t.Fatalf("replacement removed during cleanup: %v", err)
			}
		})
	}
}
