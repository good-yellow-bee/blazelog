package storage

import (
	"bytes"
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/mattn/go-sqlite3"
	"golang.org/x/crypto/bcrypt"

	"github.com/good-yellow-bee/blazelog/internal/models"
)

// bcryptCost mirrors auth.BcryptCost to avoid import cycle.
// Both values must remain synchronized.
const bcryptCost = 12

const (
	bootstrapAdminPasswordEnv = "BLAZELOG_BOOTSTRAP_ADMIN_PASSWORD"
	sqlCipherPageSize         = 4096
)

var sqlitePlainHeader = []byte("SQLite format 3\x00")

var requiredCoreTables = []string{
	"schema_migrations",
	"users",
	"projects",
}

// Sentinel errors returned when opening or initializing the SQLite database.
var (
	ErrDatabaseKeyRequired     = errors.New("database key is required")
	ErrDatabaseNotFound        = errors.New("database file not found")
	ErrDatabaseEmpty           = errors.New("database file is empty")
	ErrDatabaseOrphanedSidecar = errors.New("orphaned database sidecar file found")
	ErrDatabasePlaintext       = errors.New("unencrypted SQLite database detected")
	ErrDatabaseUnrecognized    = errors.New("unrecognized or incompatible database file")
	ErrDatabaseAlreadyExists   = errors.New("database file already exists")
	ErrDatabaseEngineInvalid   = errors.New("required SQLCipher 4 engine is unavailable")
)

// SQLiteStorage implements Storage using an encrypted SQLCipher 4 SQLite database.
type SQLiteStorage struct {
	path      string
	masterKey []byte
	dbKey     []byte
	db        *sql.DB
	connector *sqlCipherConnector

	users        *sqliteUserRepo
	projects     *sqliteProjectRepo
	alerts       *sqliteAlertRepo
	connections  *sqliteConnectionRepo
	tokens       *sqliteTokenRepo
	alertHistory *sqliteAlertHistoryRepo
	agents       *sqliteAgentRepo
}

// NewSQLiteStorage creates a new SQLite storage handle for path.
// Call Open for an existing database or Init to explicitly initialize a new database.
func NewSQLiteStorage(path string, masterKey []byte, dbKey []byte) *SQLiteStorage {
	return &SQLiteStorage{
		path:      path,
		masterKey: bytes.Clone(masterKey),
		dbKey:     bytes.Clone(dbKey),
	}
}

type sqlCipherConnector struct {
	dsn     string
	mu      sync.Mutex
	keyCopy []byte
	closed  bool
	drv     *sqlite3.SQLiteDriver
}

func (c *sqlCipherConnector) keyBytes() ([]byte, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed || len(c.keyCopy) == 0 {
		return nil, errors.New("database connector is closed")
	}
	out := make([]byte, len(c.keyCopy))
	copy(out, c.keyCopy)
	return out, nil
}

func (c *sqlCipherConnector) zeroKey() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.closed = true
	for i := range c.keyCopy {
		c.keyCopy[i] = 0
	}
	c.keyCopy = nil
}

type engineProbe struct {
	cipherVersion         string
	cipherProvider        string
	cipherProviderVersion string
	plaintextHeaderSz     string
	tempStore             string
	compileOptions        map[string]bool
	cipherVersionErr      error
	cipherProviderErr     error
	cipherProviderVerErr  error
	plaintextHeaderErr    error
	tempStoreErr          error
	compileOptionsErr     error
}

func validateEngineProbe(p *engineProbe) error {
	if p.cipherVersionErr != nil || !strings.HasPrefix(p.cipherVersion, "4.") {
		return fmt.Errorf("%w (cipher_version=%q)", ErrDatabaseEngineInvalid, p.cipherVersion)
	}
	if p.cipherProviderErr != nil || p.cipherProvider != "openssl" {
		return fmt.Errorf("%w (cipher_provider=%q)", ErrDatabaseEngineInvalid, p.cipherProvider)
	}
	if p.cipherProviderVerErr != nil || !strings.HasPrefix(p.cipherProviderVersion, "OpenSSL 3.") {
		return fmt.Errorf("%w (cipher_provider_version=%q)", ErrDatabaseEngineInvalid, p.cipherProviderVersion)
	}
	if p.plaintextHeaderErr != nil || p.plaintextHeaderSz != "0" {
		return fmt.Errorf("%w (cipher_plaintext_header_size=%q)", ErrDatabaseEngineInvalid, p.plaintextHeaderSz)
	}
	if p.tempStoreErr != nil || p.tempStore != "2" {
		return fmt.Errorf("%w (temp_store=%q)", ErrDatabaseEngineInvalid, p.tempStore)
	}
	if p.compileOptionsErr != nil || !p.compileOptions["HAS_CODEC"] || !p.compileOptions["TEMP_STORE=3"] {
		return fmt.Errorf("%w (missing required compile options HAS_CODEC/TEMP_STORE=3)", ErrDatabaseEngineInvalid)
	}
	return nil
}

func probeCipherEngine(conn *sqlite3.SQLiteConn) engineProbe {
	var p engineProbe
	p.cipherVersion, p.cipherVersionErr = querySingleString(conn, "PRAGMA cipher_version")
	p.cipherProvider, p.cipherProviderErr = querySingleString(conn, "PRAGMA cipher_provider")
	p.cipherProviderVersion, p.cipherProviderVerErr = querySingleString(conn, "PRAGMA cipher_provider_version")
	p.plaintextHeaderSz, p.plaintextHeaderErr = querySingleString(conn, "PRAGMA cipher_plaintext_header_size")
	p.tempStore, p.tempStoreErr = querySingleString(conn, "PRAGMA temp_store")
	opts, err := queryStringSet(conn, "PRAGMA compile_options")
	p.compileOptions = opts
	p.compileOptionsErr = err
	return p
}

func newSQLCipherConnector(dsn string, dbPath string, dbKey []byte, requireSchema bool, readOnly bool) *sqlCipherConnector {
	connHolder := &sqlCipherConnector{
		dsn:     dsn,
		keyCopy: make([]byte, len(dbKey)),
	}
	copy(connHolder.keyCopy, dbKey)

	connHolder.drv = &sqlite3.SQLiteDriver{
		KeyHook: func(conn *sqlite3.SQLiteConn) error {
			key, err := connHolder.keyBytes()
			if err != nil {
				return err
			}
			defer func() {
				for i := range key {
					key[i] = 0
				}
			}()

			// Only disable checkpoint-on-close during validation when a -wal already exists on disk;
			// otherwise SQLite would leave behind newly created 0-byte -wal/-shm files on refusal.
			if _, walErr := os.Lstat(dbPath + "-wal"); walErr == nil {
				if err := conn.SetNoCkptOnClose(true); err != nil {
					return fmt.Errorf("disable checkpoint on close during validation: %w", err)
				}
			}
			if err := conn.Key(key); err != nil {
				return sanitizeKeyError(fmt.Errorf("apply database key: %w", err), key)
			}
			for _, pragma := range []string{
				"PRAGMA cipher_compatibility = 4",
				"PRAGMA cipher_memory_security = ON",
				"PRAGMA temp_store = MEMORY",
				"PRAGMA busy_timeout = 5000",
				"PRAGMA query_only = ON",
			} {
				if _, err := conn.Exec(pragma, nil); err != nil {
					return sanitizeKeyError(fmt.Errorf("execute %s: %w", pragma, err), key)
				}
			}

			probe := probeCipherEngine(conn)
			if err := validateEngineProbe(&probe); err != nil {
				return err
			}

			tables, err := queryStringSet(conn, "SELECT name FROM sqlite_schema WHERE type = 'table'")
			if err != nil {
				return sanitizeKeyError(fmt.Errorf("verify database key and format: %w", err), key)
			}
			if requireSchema {
				for _, tbl := range requiredCoreTables {
					if !tables[tbl] {
						return fmt.Errorf("%w: missing expected table %q", ErrDatabaseUnrecognized, tbl)
					}
				}
			}
			return nil
		},
		ConnectHook: func(conn *sqlite3.SQLiteConn) error {
			if readOnly {
				return nil
			}
			if _, err := conn.Exec("PRAGMA query_only = OFF", nil); err != nil {
				return fmt.Errorf("disable query_only: %w", err)
			}
			if err := conn.SetNoCkptOnClose(false); err != nil {
				return fmt.Errorf("enable checkpoint on close: %w", err)
			}
			if _, err := conn.Exec("PRAGMA busy_timeout = 5000", nil); err != nil {
				return fmt.Errorf("set busy_timeout: %w", err)
			}
			if _, err := conn.Exec("PRAGMA foreign_keys = ON", nil); err != nil {
				return fmt.Errorf("enable foreign_keys: %w", err)
			}
			fk, err := querySingleString(conn, "PRAGMA foreign_keys")
			if err != nil || fk != "1" {
				return fmt.Errorf("verify foreign_keys enabled (got %q): %w", fk, err)
			}
			if _, err := conn.Exec("PRAGMA journal_mode = WAL", nil); err != nil {
				return fmt.Errorf("enable journal_mode=WAL: %w", err)
			}
			jm, err := querySingleString(conn, "PRAGMA journal_mode")
			if err != nil || !strings.EqualFold(jm, "wal") {
				return fmt.Errorf("verify journal_mode=WAL (got %q): %w", jm, err)
			}
			return nil
		},
	}
	return connHolder
}

func (c *sqlCipherConnector) Connect(_ context.Context) (driver.Conn, error) {
	return c.drv.Open(c.dsn)
}

func (c *sqlCipherConnector) Driver() driver.Driver {
	return c.drv
}

func querySingleString(conn *sqlite3.SQLiteConn, q string) (string, error) {
	rows, err := conn.Query(q, nil)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	vals := make([]driver.Value, len(rows.Columns()))
	if err := rows.Next(vals); err != nil {
		if errors.Is(err, io.EOF) {
			return "", fmt.Errorf("empty result for %s", q)
		}
		return "", err
	}
	return fmt.Sprint(vals[0]), nil
}

func queryStringSet(conn *sqlite3.SQLiteConn, q string) (map[string]bool, error) {
	rows, err := conn.Query(q, nil)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(map[string]bool)
	vals := make([]driver.Value, len(rows.Columns()))
	for {
		err := rows.Next(vals)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, err
		}
		if len(vals) > 0 {
			out[fmt.Sprint(vals[0])] = true
		}
	}
	return out, nil
}

func sidecarPaths(path string) []string {
	return []string{
		path + "-wal",
		path + "-shm",
		path + "-journal",
	}
}

func resolveDBPath(path string) (string, error) {
	if path == "" {
		return "", errors.New("database path is required")
	}
	if path == ":memory:" || strings.HasPrefix(path, "file:") {
		return "", fmt.Errorf("invalid database path %q: expected a local file path", path)
	}
	absPath, err := filepath.Abs(path)
	if err != nil {
		return "", fmt.Errorf("resolve database path: %w", err)
	}
	if strings.HasPrefix(filepath.ToSlash(absPath), "//") {
		return "", fmt.Errorf("unsupported network database path %q: local filesystem path required", path)
	}
	return absPath, nil
}

func buildSQLiteURI(path string, mode string) (string, error) {
	absPath, err := resolveDBPath(path)
	if err != nil {
		return "", err
	}
	slashed := filepath.ToSlash(absPath)
	encoded := strings.ReplaceAll(slashed, "%", "%25")
	encoded = strings.ReplaceAll(encoded, "?", "%3F")
	encoded = strings.ReplaceAll(encoded, "#", "%23")
	encoded = strings.ReplaceAll(encoded, " ", "%20")
	if len(encoded) >= 2 && encoded[1] == ':' {
		encoded = "/" + encoded
	}
	return "file:" + encoded + "?mode=" + mode, nil
}

func inspectExistingDB(absPath string) error {
	info, err := os.Lstat(absPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			for _, side := range sidecarPaths(absPath) {
				if _, serr := os.Lstat(side); serr == nil {
					return fmt.Errorf("%w: %s exists without main database %s; refusing to start or modify files",
						ErrDatabaseOrphanedSidecar, side, absPath)
				} else if !errors.Is(serr, os.ErrNotExist) {
					return fmt.Errorf("stat sidecar %s: %w", side, serr)
				}
			}
			return fmt.Errorf("%w: %s (initialize a new database explicitly with 'blazelog db init --db %s' or 'blazelog-server init-db')",
				ErrDatabaseNotFound, absPath, absPath)
		}
		return fmt.Errorf("stat database %s: %w", absPath, err)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("%w: %s is a symbolic link", ErrDatabaseUnrecognized, absPath)
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("%w: %s is not a regular file", ErrDatabaseUnrecognized, absPath)
	}
	for _, side := range sidecarPaths(absPath) {
		sideInfo, serr := os.Lstat(side)
		if errors.Is(serr, os.ErrNotExist) {
			continue
		}
		if serr != nil {
			return fmt.Errorf("stat sidecar %s: %w", side, serr)
		}
		if sideInfo.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("%w: sidecar %s is a symbolic link", ErrDatabaseUnrecognized, side)
		}
		if !sideInfo.Mode().IsRegular() {
			return fmt.Errorf("%w: sidecar %s is not a regular file", ErrDatabaseUnrecognized, side)
		}
	}
	if info.Size() == 0 {
		return fmt.Errorf("%w: %s is 0 bytes; refusing to open or overwrite", ErrDatabaseEmpty, absPath)
	}

	header, err := sqlite3.ReadFileHeader(absPath, len(sqlitePlainHeader))
	if err != nil {
		return fmt.Errorf("read database header %s: %w", absPath, err)
	}
	if len(header) == len(sqlitePlainHeader) && bytes.Equal(header, sqlitePlainHeader) {
		return fmt.Errorf("%w at %s: automatic fallback is disabled; offline conversion is required before starting",
			ErrDatabasePlaintext, absPath)
	}
	if info.Size() < sqlCipherPageSize {
		return fmt.Errorf("%w at %s: file size %d bytes is smaller than a database page",
			ErrDatabaseUnrecognized, absPath, info.Size())
	}
	return nil
}

var databaseSentinelErrors = []error{
	ErrDatabaseKeyRequired,
	ErrDatabaseNotFound,
	ErrDatabaseEmpty,
	ErrDatabaseOrphanedSidecar,
	ErrDatabasePlaintext,
	ErrDatabaseUnrecognized,
	ErrDatabaseAlreadyExists,
	ErrDatabaseEngineInvalid,
}

type redactedKeyError struct {
	msg     string
	matched []error
}

func (e *redactedKeyError) Error() string { return e.msg }

func (e *redactedKeyError) Is(target error) bool {
	for _, m := range e.matched {
		if target == m {
			return true
		}
	}
	return false
}

func sanitizeKeyError(err error, keys ...[]byte) error {
	if err == nil {
		return nil
	}
	msg := err.Error()
	redacted := false
	for _, k := range keys {
		if len(k) == 0 {
			continue
		}
		ks := string(k)
		if strings.Contains(msg, ks) {
			msg = strings.ReplaceAll(msg, ks, "[REDACTED]")
			redacted = true
		}
	}
	if !redacted {
		return err
	}
	var matched []error
	for _, sentinel := range databaseSentinelErrors {
		if errors.Is(err, sentinel) {
			matched = append(matched, sentinel)
		}
	}
	return &redactedKeyError{msg: msg, matched: matched}
}

func (s *SQLiteStorage) validateReadOnly(absPath string) error {
	roDSN, err := buildSQLiteURI(absPath, "ro")
	if err != nil {
		return err
	}
	roDSN += "&immutable=1"
	connector := newSQLCipherConnector(roDSN, absPath, s.dbKey, true, true)
	db := sql.OpenDB(connector)
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	err = db.PingContext(context.Background())
	_ = db.Close()
	connector.zeroKey()
	if err != nil {
		return sanitizeKeyError(fmt.Errorf("open database: %w", err), s.dbKey)
	}
	return nil
}

func (s *SQLiteStorage) openInternal(absPath string, dsn string, requireSchema bool) error {
	ctx := context.Background()

	connector := newSQLCipherConnector(dsn, absPath, s.dbKey, requireSchema, false)
	db := sql.OpenDB(connector)

	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	db.SetConnMaxLifetime(0)

	if err := db.PingContext(ctx); err != nil {
		_ = db.Close()
		connector.zeroKey()
		return sanitizeKeyError(fmt.Errorf("open database: %w", err), s.dbKey)
	}

	s.db = db
	s.connector = connector
	s.users = &sqliteUserRepo{db: db}
	s.projects = &sqliteProjectRepo{db: db}
	s.alerts = &sqliteAlertRepo{db: db}
	s.connections = &sqliteConnectionRepo{db: db, masterKey: s.masterKey}
	s.tokens = &sqliteTokenRepo{db: db}
	s.alertHistory = &sqliteAlertHistoryRepo{db: db}
	s.agents = &sqliteAgentRepo{db: db}

	return nil
}

// Open opens an existing encrypted SQLite database. It never creates a new file and
// leaves existing files unchanged on any refusal (missing, empty, orphaned WAL, plain
// SQLite, unknown format, wrong or missing key, or missing SQLCipher 4 engine).
func (s *SQLiteStorage) Open() error {
	if s.db != nil {
		return errors.New("database is already open")
	}
	if len(s.dbKey) == 0 {
		return ErrDatabaseKeyRequired
	}
	absPath, err := resolveDBPath(s.path)
	if err != nil {
		return err
	}
	dsn, err := buildSQLiteURI(absPath, "rw")
	if err != nil {
		return err
	}
	if err := inspectExistingDB(absPath); err != nil {
		return err
	}
	// If a rollback journal exists on disk, validate on a strictly read-only connection first
	// so SQLite's pager never plays back a hot journal onto a rejected or foreign database.
	if _, jerr := os.Lstat(absPath + "-journal"); jerr == nil {
		if err := s.validateReadOnly(absPath); err != nil {
			return err
		}
	}
	return s.openInternal(absPath, dsn, true)
}

// Init explicitly initializes a new encrypted SQLite database into an empty location,
// applies the schema under the key, closes it, and reopens it via Open to verify it.
func (s *SQLiteStorage) Init() error {
	if s.db != nil {
		return errors.New("database is already open")
	}
	if len(s.dbKey) == 0 {
		return ErrDatabaseKeyRequired
	}
	absPath, err := resolveDBPath(s.path)
	if err != nil {
		return err
	}
	dsn, err := buildSQLiteURI(absPath, "rw")
	if err != nil {
		return err
	}
	if _, err := os.Lstat(absPath); err == nil {
		return fmt.Errorf("%w: %s", ErrDatabaseAlreadyExists, absPath)
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("stat database %s: %w", absPath, err)
	}
	for _, side := range sidecarPaths(absPath) {
		if _, err := os.Lstat(side); err == nil {
			return fmt.Errorf("%w: %s exists at target location", ErrDatabaseOrphanedSidecar, side)
		} else if !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("stat sidecar %s: %w", side, err)
		}
	}

	if err := os.MkdirAll(filepath.Dir(absPath), 0o750); err != nil {
		return fmt.Errorf("create database directory: %w", err)
	}

	f, err := os.OpenFile(absPath, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		if errors.Is(err, os.ErrExist) {
			return fmt.Errorf("%w: %s", ErrDatabaseAlreadyExists, absPath)
		}
		return fmt.Errorf("create database file %s: %w", absPath, err)
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(absPath)
		return fmt.Errorf("close new database file %s: %w", absPath, err)
	}

	cleanupCreated := func(cause error) error {
		errs := []error{cause}
		if cerr := s.closeDB(); cerr != nil {
			errs = append(errs, fmt.Errorf("close failed database: %w", cerr))
		}
		for _, p := range append([]string{absPath}, sidecarPaths(absPath)...) {
			if rerr := os.Remove(p); rerr != nil && !errors.Is(rerr, os.ErrNotExist) {
				errs = append(errs, fmt.Errorf("remove %s: %w", p, rerr))
			}
		}
		return sanitizeKeyError(errors.Join(errs...), s.dbKey)
	}

	if err := s.openInternal(absPath, dsn, false); err != nil {
		return cleanupCreated(fmt.Errorf("initialize database: %w", err))
	}
	if err := s.Migrate(); err != nil {
		return cleanupCreated(fmt.Errorf("initialize database schema: %w", err))
	}

	var busy, logFrames, checkpointed int
	if err := s.db.QueryRowContext(context.Background(), "PRAGMA wal_checkpoint(TRUNCATE)").Scan(&busy, &logFrames, &checkpointed); err != nil {
		return cleanupCreated(fmt.Errorf("checkpoint initialized database: %w", err))
	}
	if busy != 0 || logFrames < 0 || checkpointed != logFrames {
		return cleanupCreated(fmt.Errorf("checkpoint initialized database incomplete (busy=%d log=%d checkpointed=%d)", busy, logFrames, checkpointed))
	}

	if err := s.closeDB(); err != nil {
		return cleanupCreated(fmt.Errorf("close initialized database: %w", err))
	}

	if err := s.Open(); err != nil {
		return cleanupCreated(fmt.Errorf("verify initialized database: %w", err))
	}
	return nil
}

func (s *SQLiteStorage) closeDB() error {
	var err error
	if s.db != nil {
		err = s.db.Close()
		s.db = nil
	}
	if s.connector != nil {
		s.connector.zeroKey()
		s.connector = nil
	}
	return err
}

// Close closes the database connection and zeroes the in-memory key copies.
func (s *SQLiteStorage) Close() error {
	err := s.closeDB()
	clear(s.dbKey)
	s.dbKey = nil
	clear(s.masterKey)
	s.masterKey = nil
	return err
}

// DB returns the underlying database connection for health checks.
func (s *SQLiteStorage) DB() *sql.DB {
	return s.db
}

// Migrate runs database migrations.
func (s *SQLiteStorage) Migrate() error {
	return runMigrations(s.db)
}

// EnsureAdminUser creates default admin if no users exist.
func (s *SQLiteStorage) EnsureAdminUser() error {
	count, err := s.Users().Count(context.Background())
	if err != nil {
		return fmt.Errorf("count users: %w", err)
	}
	if count > 0 {
		return nil // Users exist, skip
	}

	password := strings.TrimSpace(os.Getenv(bootstrapAdminPasswordEnv))
	if password == "" {
		return fmt.Errorf("%s environment variable is required for first-time admin bootstrap", bootstrapAdminPasswordEnv)
	}
	if len(password) < 12 {
		return fmt.Errorf("%s must be at least 12 characters", bootstrapAdminPasswordEnv)
	}

	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcryptCost)
	if err != nil {
		return fmt.Errorf("hash password: %w", err)
	}

	admin := &models.User{
		ID:           uuid.New().String(),
		Username:     "admin",
		Email:        "admin@localhost",
		PasswordHash: string(hash),
		Role:         models.RoleAdmin,
		CreatedAt:    time.Now(),
		UpdatedAt:    time.Now(),
	}

	if err := s.Users().Create(context.Background(), admin); err != nil {
		return fmt.Errorf("create admin user: %w", err)
	}

	fmt.Printf("default admin user created (username: admin)\n")
	fmt.Printf("rotate the bootstrap password after first login\n")

	return nil
}

// Users returns the user repository.
func (s *SQLiteStorage) Users() UserRepository {
	return s.users
}

// Projects returns the project repository.
func (s *SQLiteStorage) Projects() ProjectRepository {
	return s.projects
}

// Alerts returns the alert repository.
func (s *SQLiteStorage) Alerts() AlertRepository {
	return s.alerts
}

// Connections returns the connection repository.
func (s *SQLiteStorage) Connections() ConnectionRepository {
	return s.connections
}

// Tokens returns the token repository.
func (s *SQLiteStorage) Tokens() TokenRepository {
	return s.tokens
}

// AlertHistory returns the alert history repository.
func (s *SQLiteStorage) AlertHistory() AlertHistoryRepository {
	return s.alertHistory
}

// Agents returns the agent repository.
func (s *SQLiteStorage) Agents() AgentRepository {
	return s.agents
}
