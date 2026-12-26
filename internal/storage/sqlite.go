package storage

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/mattn/go-sqlite3"
	"golang.org/x/crypto/bcrypt"

	"github.com/good-yellow-bee/blazelog/internal/models"
)

// bcryptCost mirrors auth.BcryptCost to avoid import cycle.
// Both values must remain synchronized.
const bcryptCost = 12

const bootstrapAdminPasswordEnv = "BLAZELOG_BOOTSTRAP_ADMIN_PASSWORD"

// SQLiteStorage implements Storage using SQLite.
type SQLiteStorage struct {
	path      string
	masterKey []byte
	dbKey     []byte
	db        *sql.DB

	users        *sqliteUserRepo
	projects     *sqliteProjectRepo
	alerts       *sqliteAlertRepo
	connections  *sqliteConnectionRepo
	tokens       *sqliteTokenRepo
	alertHistory *sqliteAlertHistoryRepo
	agents       *sqliteAgentRepo
}

// NewSQLiteStorage creates a new SQLite storage.
func NewSQLiteStorage(path string, masterKey []byte, dbKey []byte) *SQLiteStorage {
	return &SQLiteStorage{
		path:      path,
		masterKey: masterKey,
		dbKey:     dbKey,
	}
}

type sqlCipherConnector struct {
	dsn string
	drv *sqlite3.SQLiteDriver
}

func newSQLCipherConnector(dsn string, dbKey []byte) *sqlCipherConnector {
	keyCopy := make([]byte, len(dbKey))
	copy(keyCopy, dbKey)

	drv := &sqlite3.SQLiteDriver{
		KeyHook: func(conn *sqlite3.SQLiteConn) error {
			if err := conn.Key(keyCopy); err != nil {
				return fmt.Errorf("apply database key: %w", err)
			}
			for _, pragma := range []string{
				"PRAGMA cipher_compatibility = 4",
				"PRAGMA cipher_memory_security = ON",
				"PRAGMA temp_store = MEMORY",
			} {
				if _, err := conn.Exec(pragma, nil); err != nil {
					return fmt.Errorf("execute %s: %w", pragma, err)
				}
			}
			ver, err := querySingleString(conn, "PRAGMA cipher_version")
			if err != nil || !strings.HasPrefix(ver, "4.") {
				return fmt.Errorf("sqlcipher 4 engine required (cipher_version=%q, err=%v)", ver, err)
			}
			ptHeader, err := querySingleString(conn, "PRAGMA cipher_plaintext_header_size")
			if err != nil || ptHeader != "0" {
				return fmt.Errorf("unexpected cipher_plaintext_header_size=%q (err=%v)", ptHeader, err)
			}
			if _, err := querySingleString(conn, "SELECT count(*) FROM sqlite_schema"); err != nil {
				return fmt.Errorf("verify database key: %w", err)
			}
			return nil
		},
		ConnectHook: func(conn *sqlite3.SQLiteConn) error {
			if _, err := conn.Exec("PRAGMA foreign_keys = ON", nil); err != nil {
				return fmt.Errorf("enable foreign_keys: %w", err)
			}
			if _, err := conn.Exec("PRAGMA journal_mode = WAL", nil); err != nil {
				return fmt.Errorf("enable journal_mode=WAL: %w", err)
			}
			return nil
		},
	}
	return &sqlCipherConnector{dsn: dsn, drv: drv}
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
		if err == io.EOF {
			return "", fmt.Errorf("empty result for %s", q)
		}
		return "", err
	}
	return fmt.Sprint(vals[0]), nil
}

// Open initializes the database connection.
func (s *SQLiteStorage) Open() error {
	ctx := context.Background()

	if len(s.dbKey) == 0 {
		return fmt.Errorf("database key is required")
	}

	// Never place the encryption key in the DSN/URI; KeyHook applies it via sqlite3_key.
	dsn := s.path
	if !strings.HasPrefix(dsn, "file:") && dsn != ":memory:" {
		dsn = "file:" + dsn
	}

	db := sql.OpenDB(newSQLCipherConnector(dsn, s.dbKey))

	// Set connection pool settings
	db.SetMaxOpenConns(1) // SQLite is single-writer
	db.SetMaxIdleConns(1)
	db.SetConnMaxLifetime(0) // Keep connection alive

	// Test connection (forces KeyHook + ConnectHook to run and verify key)
	if err := db.PingContext(ctx); err != nil {
		db.Close()
		return fmt.Errorf("ping database: %w", err)
	}

	s.db = db

	// Initialize repositories
	s.users = &sqliteUserRepo{db: db}
	s.projects = &sqliteProjectRepo{db: db}
	s.alerts = &sqliteAlertRepo{db: db}
	s.connections = &sqliteConnectionRepo{db: db, masterKey: s.masterKey}
	s.tokens = &sqliteTokenRepo{db: db}
	s.alertHistory = &sqliteAlertHistoryRepo{db: db}
	s.agents = &sqliteAgentRepo{db: db}

	return nil
}

// Close closes the database connection.
func (s *SQLiteStorage) Close() error {
	if s.db == nil {
		return nil
	}
	return s.db.Close()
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
