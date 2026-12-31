package storage

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/ClickHouse/clickhouse-go/v2/ext"
	"github.com/good-yellow-bee/blazelog/internal/query"
	"github.com/google/uuid"
)

// ClickHouseConfig holds ClickHouse connection settings.
type ClickHouseConfig struct {
	// Addresses are the ClickHouse server addresses (host:port).
	Addresses []string

	// Database is the ClickHouse database name.
	Database string

	// Username for authentication.
	Username string

	// Password for authentication.
	Password string

	// MaxOpenConns is the maximum number of open connections.
	MaxOpenConns int

	// MaxIdleConns is the maximum number of idle connections.
	MaxIdleConns int

	// DialTimeout is the connection timeout.
	DialTimeout time.Duration

	// Compression enables LZ4 compression.
	Compression bool

	// RetentionDays is the TTL in days for log retention.
	RetentionDays int
}

// ClickHouseStorage implements LogStorage for ClickHouse.
type ClickHouseStorage struct {
	config *ClickHouseConfig
	db     *sql.DB
	pinger *sql.DB
	logs   *clickhouseLogRepo
}

// NewClickHouseStorage creates a new ClickHouse storage.
func NewClickHouseStorage(config *ClickHouseConfig) *ClickHouseStorage {
	// Apply defaults
	if config.MaxOpenConns == 0 {
		config.MaxOpenConns = 5
	}
	if config.MaxIdleConns == 0 {
		config.MaxIdleConns = 5
	}
	if config.DialTimeout == 0 {
		config.DialTimeout = 5 * time.Second
	}
	if config.RetentionDays == 0 {
		config.RetentionDays = 30
	}

	return &ClickHouseStorage{config: config}
}

// Open initializes the ClickHouse connection.
func (s *ClickHouseStorage) Open() error {
	if len(s.config.Addresses) > 1 {
		log.Printf("warning: clickhouse.addresses has %d entries; BlazeLog uses a local MergeTree table, "+
			"so multiple addresses must point to the same ClickHouse server, not independent nodes", len(s.config.Addresses))
	}
	opts := &clickhouse.Options{
		Addr: s.config.Addresses,
		Auth: clickhouse.Auth{
			Database: s.config.Database,
			Username: s.config.Username,
			Password: s.config.Password,
		},
		DialTimeout:  s.config.DialTimeout,
		MaxOpenConns: s.config.MaxOpenConns,
		MaxIdleConns: s.config.MaxIdleConns,
	}

	if s.config.Compression {
		opts.Compression = &clickhouse.Compression{
			Method: clickhouse.CompressionLZ4,
		}
	}

	db := clickhouse.OpenDB(opts)

	// Test connection
	ctx, cancel := context.WithTimeout(context.Background(), s.config.DialTimeout)
	defer cancel()

	if err := db.PingContext(ctx); err != nil {
		db.Close()
		return fmt.Errorf("ping clickhouse: %w", err)
	}

	// Pings have a connection of their own: waiting for one that queries hold
	// would report a busy storage as unreachable.
	pingOpts := *opts
	pingOpts.MaxOpenConns, pingOpts.MaxIdleConns = 1, 1

	s.db = db
	s.pinger = clickhouse.OpenDB(&pingOpts)
	s.logs = &clickhouseLogRepo{db: db, readSlots: make(chan struct{}, maxConcurrentReads)}
	s.logs.stopping, s.logs.stop = context.WithCancel(context.Background())
	return nil
}

// InterruptDeletions makes the running and all later deletions of logs fail, so that the
// server can stop. A change already given to ClickHouse goes on there.
func (s *ClickHouseStorage) InterruptDeletions() {
	s.logs.stop()
}

// Close closes the database connection.
func (s *ClickHouseStorage) Close() error {
	if s.db == nil {
		return nil
	}
	return errors.Join(s.pinger.Close(), s.db.Close())
}

// Migrate creates the logs table if it doesn't exist.
func (s *ClickHouseStorage) Migrate() error {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	// Create logs table
	createTable := fmt.Sprintf(`
		CREATE TABLE IF NOT EXISTS logs (
			id UUID DEFAULT generateUUIDv4(),
			project_id String DEFAULT '',
			timestamp DateTime64(3, 'UTC'),
			level LowCardinality(String),
			message String,
			source String,
			type LowCardinality(String),
			raw String,
			agent_id String,
			file_path String,
			line_number Int64,
			fields String,
			labels String,
			http_status UInt16 DEFAULT 0,
			http_method LowCardinality(String) DEFAULT '',
			uri String DEFAULT '',
			_date Date DEFAULT toDate(timestamp),
			INDEX idx_message_lower lowerUTF8(message) TYPE tokenbf_v1(32768, 3, 0) GRANULARITY 4
		)
		ENGINE = MergeTree()
		PARTITION BY toYYYYMM(_date)
		ORDER BY (project_id, agent_id, type, level, timestamp, id)
		TTL _date + INTERVAL %d DAY DELETE
		SETTINGS index_granularity = 8192
	`, s.config.RetentionDays)

	if _, err := s.db.ExecContext(ctx, createTable); err != nil {
		return fmt.Errorf("create logs table: %w", err)
	}

	// Migration: Add project_id column to existing tables (before indexes that depend on it)
	var projectColErr error
	if _, err := s.db.ExecContext(ctx, "ALTER TABLE logs ADD COLUMN IF NOT EXISTS project_id String DEFAULT '' AFTER id"); err != nil {
		projectColErr = err
		fmt.Printf("warning: migration failed (may already exist): %v\n", err)
	}
	var hasProjectID uint64
	if err := s.db.QueryRowContext(ctx, `SELECT count() FROM system.columns
		WHERE database = currentDatabase() AND table = 'logs' AND name = 'project_id'`).Scan(&hasProjectID); err != nil {
		return fmt.Errorf("verify project_id column: %w", err)
	}
	if hasProjectID == 0 {
		if projectColErr != nil {
			return fmt.Errorf("logs table is missing required project_id column: %w", projectColErr)
		}
		return fmt.Errorf("logs table is missing required project_id column")
	}

	// Add indexes (these are idempotent in ClickHouse)
	indexes := []string{
		"ALTER TABLE logs ADD INDEX IF NOT EXISTS idx_message message TYPE tokenbf_v1(32768, 3, 0) GRANULARITY 4",
		"ALTER TABLE logs ADD INDEX IF NOT EXISTS idx_source source TYPE bloom_filter(0.01) GRANULARITY 4",
		"ALTER TABLE logs ADD INDEX IF NOT EXISTS idx_file_path file_path TYPE bloom_filter(0.01) GRANULARITY 4",
		// Project index for multi-tenant filtering
		"ALTER TABLE logs ADD INDEX IF NOT EXISTS idx_project_id project_id TYPE bloom_filter(0.01) GRANULARITY 4",
		// Advanced indexes (Milestone 21)
		"ALTER TABLE logs ADD INDEX IF NOT EXISTS idx_message_ngram message TYPE ngrambf_v1(3, 65536, 3, 0) GRANULARITY 4",
		"ALTER TABLE logs ADD INDEX IF NOT EXISTS idx_timestamp_minmax timestamp TYPE minmax GRANULARITY 3",
		"ALTER TABLE logs ADD INDEX IF NOT EXISTS idx_http_status http_status TYPE set(100) GRANULARITY 4",
	}

	for _, idx := range indexes {
		if _, err := s.db.ExecContext(ctx, idx); err != nil {
			// Log warning but don't fail - index creation may not be supported in all ClickHouse versions
			fmt.Printf("warning: failed to create index: %v\n", err)
		}
	}

	// Create materialized views for dashboards (Milestone 21)
	materializedViews := []string{
		// Hourly error counts for error rate dashboards
		fmt.Sprintf(`CREATE MATERIALIZED VIEW IF NOT EXISTS logs_hourly_errors_mv
		ENGINE = SummingMergeTree()
		PARTITION BY toYYYYMM(hour)
		ORDER BY (agent_id, type, level, hour)
		TTL toDate(hour) + INTERVAL %d DAY DELETE
		AS SELECT
			agent_id,
			type,
			level,
			toStartOfHour(timestamp) AS hour,
			count() AS count
		FROM logs
		WHERE level IN ('error', 'fatal', 'warning')
		GROUP BY agent_id, type, level, hour`, s.config.RetentionDays),

		// Daily log volume for capacity planning
		fmt.Sprintf(`CREATE MATERIALIZED VIEW IF NOT EXISTS logs_daily_volume_mv
		ENGINE = SummingMergeTree()
		PARTITION BY toYYYYMM(day)
		ORDER BY (agent_id, type, day)
		TTL day + INTERVAL %d DAY DELETE
		AS SELECT
			agent_id,
			type,
			toDate(timestamp) AS day,
			count() AS total_count,
			countIf(level = 'error') AS error_count,
			countIf(level = 'fatal') AS fatal_count,
			countIf(level = 'warning') AS warning_count
		FROM logs
		GROUP BY agent_id, type, day`, s.config.RetentionDays),

		// HTTP status distribution for web server monitoring
		fmt.Sprintf(`CREATE MATERIALIZED VIEW IF NOT EXISTS logs_http_stats_mv
		ENGINE = SummingMergeTree()
		PARTITION BY toYYYYMM(hour)
		ORDER BY (agent_id, hour, http_status)
		TTL toDate(hour) + INTERVAL %d DAY DELETE
		AS SELECT
			agent_id,
			toStartOfHour(timestamp) AS hour,
			http_status,
			count() AS count
		FROM logs
		WHERE http_status > 0
		GROUP BY agent_id, hour, http_status`, s.config.RetentionDays),
	}

	for _, mv := range materializedViews {
		if _, err := s.db.ExecContext(ctx, mv); err != nil {
			fmt.Printf("warning: failed to create materialized view: %v\n", err)
		}
	}

	if err := s.applyRetentionTTL(ctx); err != nil {
		return fmt.Errorf("apply retention TTL: %w", err)
	}

	// Last: a change of the table waits for the changes queued before it.
	if err := s.indexLowerMessage(ctx); err != nil {
		fmt.Printf("warning: failed to create search index: %v\n", err)
	}

	return nil
}

// indexLowerMessage gives a table of an earlier release the index of the search
// that ignores capitals, and builds it in the background for the stored rows.
func (s *ClickHouseStorage) indexLowerMessage(ctx context.Context) error {
	// Read from system.tables, which needs no grant of its own.
	var create string
	if err := s.db.QueryRowContext(ctx, `SELECT create_table_query FROM system.tables
		WHERE database = currentDatabase() AND name = 'logs'`).Scan(&create); err != nil {
		return fmt.Errorf("read table: %w", err)
	}
	if strings.Contains(create, "INDEX idx_message_lower ") {
		return nil
	}
	// Both in one statement, to leave next to no time between them.
	if _, err := s.db.ExecContext(ctx, `ALTER TABLE logs
		ADD INDEX idx_message_lower lowerUTF8(message) TYPE tokenbf_v1(32768, 3, 0) GRANULARITY 4,
		MATERIALIZE INDEX idx_message_lower`); err != nil {
		return fmt.Errorf("add index: %w", err)
	}
	return nil
}

// Ping checks the connection health.
func (s *ClickHouseStorage) Ping(ctx context.Context) error {
	return s.pinger.PingContext(ctx)
}

// Logs returns the log repository.
func (s *ClickHouseStorage) Logs() LogRepository {
	return s.logs
}

// clickhouseLogRepo implements LogRepository for ClickHouse.
type clickhouseLogRepo struct {
	db        *sql.DB
	readSlots chan struct{} // holds one element per running read query

	insertMu        sync.Mutex
	deletedProjects map[string]bool // protected by insertMu
	settled         bool            // no insert with an unknown outcome is left, under insertMu

	stopping context.Context // done once deletions are interrupted
	stop     context.CancelFunc
}

// InsertBatch stores the entries that are not in the table yet, so a batch
// can be repeated after any error. It relies on being the table's only writer:
// calls run one at a time.
func (r *clickhouseLogRepo) InsertBatch(ctx context.Context, entries []*LogRecord) error {
	if len(entries) == 0 {
		return nil
	}

	r.insertMu.Lock()
	defer r.insertMu.Unlock()

	if len(r.deletedProjects) != 0 {
		deleted := func(e *LogRecord) bool { return r.deletedProjects[e.ProjectID] }
		if slices.ContainsFunc(entries, deleted) {
			entries = slices.DeleteFunc(slices.Clone(entries), deleted)
		}
		if len(entries) == 0 {
			return nil
		}
	}

	if !r.settled {
		if err := r.awaitRunningInserts(ctx); err != nil {
			return fmt.Errorf("wait for earlier inserts: %w", err)
		}
	}
	entries, err := r.withoutStored(ctx, entries)
	if err != nil {
		return fmt.Errorf("look up stored entries: %w", err)
	}
	if len(entries) == 0 {
		return nil
	}

	// After an error the parts stored before it stay: the repeated batch leaves them out.
	for _, part := range splitByMonths(entries) {
		r.settled = false
		if err := r.insert(ctx, part); err != nil {
			return err
		}
		r.settled = true
	}
	return nil
}

// maxInsertMonths is how many monthly partitions ClickHouse accepts in one insert by default.
const maxInsertMonths = 100

// splitByMonths splits entries into parts of at most maxInsertMonths different months.
func splitByMonths(entries []*LogRecord) [][]*LogRecord {
	var parts [][]*LogRecord
	partOf := make(map[int]int) // by month
	for _, entry := range entries {
		year, month, _ := entry.Timestamp.UTC().Date()
		key := year*12 + int(month)
		part, ok := partOf[key]
		if !ok {
			part = len(partOf) / maxInsertMonths
			partOf[key] = part
		}
		if part == len(parts) {
			parts = append(parts, nil)
		}
		parts[part] = append(parts[part], entry)
	}
	return parts
}

// insertQueryPrefix starts the query ID of every insert into the logs table.
const insertQueryPrefix = "blazelog-insert-"

const codeAccessDenied = 497

// awaitRunningInserts waits for the inserts ClickHouse is still working on after
// their client went away: a lookup made before they end would miss their entries.
func (r *clickhouseLogRepo) awaitRunningInserts(ctx context.Context) error {
	for {
		var running int
		err := r.db.QueryRowContext(ctx,
			"SELECT toInt64(count()) FROM system.processes WHERE startsWith(query_id, ?) AND current_database = currentDatabase()", insertQueryPrefix).Scan(&running)
		var exception *clickhouse.Exception
		if errors.As(err, &exception) && exception.Code == codeAccessDenied {
			log.Printf("warning: cannot see running inserts, entries resent after a crash may be stored twice; "+
				"grant SELECT ON system.processes to the ClickHouse user: %v", err)
			return nil
		}
		if err != nil {
			return err
		}
		if running == 0 {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("%d still running: %w", running, ctx.Err())
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// entryKey is what makes an entry the same one: IDs count per project.
type entryKey struct{ projectID, id string }

// withoutStored returns the entries that are neither in the table nor repeated in the batch.
func (r *clickhouseLogRepo) withoutStored(ctx context.Context, entries []*LogRecord) ([]*LogRecord, error) {
	sent, err := ext.NewTable("sent", ext.Column("project", "String"), ext.Column("ts", "DateTime64(3, 'UTC')"), ext.Column("id", "UUID"))
	if err != nil {
		return nil, err
	}
	seen := make(map[entryKey]bool, len(entries))
	var first, last time.Time
	for _, entry := range entries {
		key := entryKey{entry.ProjectID, entry.ID}
		if entry.ID == "" || seen[key] {
			continue
		}
		seen[key] = true
		if err := sent.Append(entry.ProjectID, entry.Timestamp, entry.ID); err != nil {
			return nil, err
		}
		if first.IsZero() || entry.Timestamp.Before(first) {
			first = entry.Timestamp
		}
		if entry.Timestamp.After(last) {
			last = entry.Timestamp
		}
	}
	if len(seen) == 0 {
		return entries, nil
	}

	// A repeated entry has the same timestamp, which lets the primary key narrow the search.
	rows, err := r.db.QueryContext(clickhouse.Context(ctx, clickhouse.WithExternalTable(sent)), `
		SELECT project_id, toString(id) FROM logs
		WHERE timestamp >= fromUnixTimestamp64Milli(?) AND timestamp <= fromUnixTimestamp64Milli(?)
			AND (project_id, timestamp, id) IN (SELECT project, ts, id FROM sent)
	`, first.UnixMilli(), last.UnixMilli())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var key entryKey
		if err := rows.Scan(&key.projectID, &key.id); err != nil {
			return nil, err
		}
		delete(seen, key)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	fresh := make([]*LogRecord, 0, len(entries))
	for _, entry := range entries {
		key := entryKey{entry.ProjectID, entry.ID}
		if entry.ID == "" || seen[key] {
			fresh = append(fresh, entry)
			delete(seen, key)
		}
	}
	return fresh, nil
}

// insert writes the entries in one ClickHouse insert.
func (r *clickhouseLogRepo) insert(ctx context.Context, entries []*LogRecord) error {
	ctx = clickhouse.Context(ctx,
		clickhouse.WithQueryID(insertQueryPrefix+uuid.NewString()),
		clickhouse.WithSettings(clickhouse.Settings{"async_insert": 0}),
	)

	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin tx: %w", err)
	}
	committed := false
	defer func() {
		if !committed {
			tx.Rollback()
		}
	}()

	stmt, err := tx.PrepareContext(ctx, `
		INSERT INTO logs (
			id, project_id, timestamp, level, message, source, type, raw,
			agent_id, file_path, line_number, fields, labels,
			http_status, http_method, uri
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`)
	if err != nil {
		return fmt.Errorf("prepare: %w", err)
	}
	defer stmt.Close()

	for _, entry := range entries {
		id := entry.ID
		if id == "" {
			id = uuid.New().String()
		}

		fieldsJSON, err := json.Marshal(entry.Fields)
		if err != nil {
			log.Printf("warning: failed to marshal fields for log entry: %v", err)
			fieldsJSON = []byte("{}")
		}
		labelsJSON, err := json.Marshal(entry.Labels)
		if err != nil {
			log.Printf("warning: failed to marshal labels for log entry: %v", err)
			labelsJSON = []byte("{}")
		}

		if _, err := stmt.ExecContext(ctx,
			id,
			entry.ProjectID,
			entry.Timestamp,
			entry.Level,
			entry.Message,
			entry.Source,
			entry.Type,
			entry.Raw,
			entry.AgentID,
			entry.FilePath,
			entry.LineNumber,
			string(fieldsJSON),
			string(labelsJSON),
			entry.HTTPStatus,
			entry.HTTPMethod,
			entry.URI,
		); err != nil {
			return fmt.Errorf("exec: %w", err)
		}
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit: %w", err)
	}
	committed = true

	return nil
}

const (
	// maxReadMemory caps one read query, so that a request fails instead of exhausting ClickHouse.
	maxReadMemory = 400_000_000
	// readSpillThreshold is where sorting and grouping move to disk, well before the cap.
	readSpillThreshold = maxReadMemory / 2
	// maxConcurrentReads bounds the memory of all read queries together; further ones wait.
	maxConcurrentReads = 4
	// maxReadTime bounds how long one read query can hold its slot.
	maxReadTime = 30 * time.Second
	// maxReadQuerySize leaves room for the keys of the largest page, 10,000 entries of an export.
	maxReadQuerySize = 4_000_000

	clickhouseMemoryLimitExceeded = 241
	clickhouseIllegalArgument     = 43
	clickhouseNotACondition       = 59
	clickhouseTypeMismatch        = 53
	clickhouseNoCommonType        = 386
	clickhouseBadRegexp           = 427
)

// read runs a read query within the memory limits and calls scan for each row.
func (r *clickhouseLogRepo) read(ctx context.Context, query string, args []interface{}, scan func(*sql.Rows) error) error {
	return r.readWithPolicy(ctx, query, args, false, scan)
}

func (r *clickhouseLogRepo) readWithPolicy(ctx context.Context, query string, args []interface{}, omitQueryLog bool, scan func(*sql.Rows) error) error {
	select {
	case r.readSlots <- struct{}{}:
		defer func() { <-r.readSlots }()
	case <-ctx.Done():
		return fmt.Errorf("wait for a free read slot: %w", ctx.Err())
	}

	ctx, cancel := context.WithTimeout(ctx, maxReadTime)
	defer cancel()
	settings := clickhouse.Settings{
		"max_memory_usage":                   maxReadMemory,
		"max_bytes_before_external_sort":     readSpillThreshold,
		"max_bytes_before_external_group_by": readSpillThreshold,
		"max_query_size":                     maxReadQuerySize,
	}
	if omitQueryLog {
		settings["log_queries"] = 0
	}
	ctx = clickhouse.Context(ctx, clickhouse.WithSettings(settings))
	rows, err := r.db.QueryContext(ctx, query, args...)
	if err != nil {
		return readError(err)
	}
	defer rows.Close()

	for rows.Next() {
		if err := scan(rows); err != nil {
			return fmt.Errorf("scan: %w", err)
		}
	}
	return readError(rows.Err())
}

// readError marks errors of the per-query memory cap with ErrQueryTooLarge.
func readError(err error) error {
	var exception *clickhouse.Exception
	// "(total)" is the limit of the whole server, not the cap of this query.
	if errors.As(err, &exception) && exception.Code == clickhouseMemoryLimitExceeded &&
		!strings.Contains(exception.Message, "(total)") {
		return fmt.Errorf("%w: %w", ErrQueryTooLarge, err)
	}
	return err
}

// filterError marks errors that a filter expression causes by comparing values
// of kinds that cannot be compared, or by a pattern that does not compile.
func filterError(filter *LogFilter, err error) error {
	var exception *clickhouse.Exception
	if filter.FilterSQL == "" || !errors.As(err, &exception) {
		return err
	}
	switch exception.Code {
	case clickhouseIllegalArgument, clickhouseNotACondition, clickhouseTypeMismatch,
		clickhouseNoCommonType, clickhouseBadRegexp:
		return fmt.Errorf("%w: %w", ErrFilter, err)
	}
	return err
}

// clause is a PREWHERE or WHERE clause: conditions joined with AND, and their arguments.
type clause struct {
	conditions   []string
	args         []interface{}
	omitQueryLog bool
}

func (c *clause) add(condition string, args ...interface{}) {
	c.conditions = append(c.conditions, condition)
	c.args = append(c.args, args...)
}

func (c *clause) addIn(column string, values []string) {
	placeholders := make([]string, len(values))
	args := make([]interface{}, len(values))
	for i, value := range values {
		placeholders[i] = "?"
		args[i] = value
	}
	c.add(fmt.Sprintf("%s IN (%s)", column, strings.Join(placeholders, ", ")), args...)
}

func (c *clause) sql(keyword string) string {
	if len(c.conditions) == 0 {
		return ""
	}
	return " " + keyword + " " + strings.Join(c.conditions, " AND ")
}

// queryPage returns one page of full log rows, and whether more follow.
// Rows in skip are left out and take no place on the page.
// It sorts only the keys and then loads the rows of the page, because sorting full rows takes far more memory.
// These are two queries: a subquery may see newer rows than the query around it, which would shorten the page.
func (r *clickhouseLogRepo) queryPage(ctx context.Context, prewhere, where clause, order string, limit, offset int, skip map[LogKey]struct{}) ([]*LogRecord, bool, error) {
	ctx, cancel := context.WithTimeout(ctx, maxReadTime)
	defer cancel()
	return r.readPage(ctx, prewhere, where, order, limit, offset, skip, true)
}

func (r *clickhouseLogRepo) readPage(ctx context.Context, prewhere, where clause, order string, limit, offset int, skip map[LogKey]struct{}, retry bool) ([]*LogRecord, bool, error) {
	keys, err := r.readKeys(ctx, prewhere, where, order, limit, offset, skip)
	if err != nil {
		return nil, false, fmt.Errorf("select keys: %w", err)
	}
	if len(keys) == 0 {
		return nil, false, nil
	}
	hasMore := len(keys) > limit
	if hasMore {
		keys = keys[:limit]
	}
	tuples := make([]string, len(keys))
	for i, key := range keys {
		tuples[i] = fmt.Sprintf("('%s','%s')", time.UnixMilli(key.Millis).UTC().Format("2006-01-02 15:04:05.000"), key.ID)
	}

	rowsFilter := prewhere
	rowsFilter.add("(timestamp, id) IN (" + strings.Join(tuples, ",") + ")")
	records, err := r.queryRecords(ctx, `SELECT id, project_id, timestamp, level, message, source, type,
		agent_id, file_path, line_number, fields, labels,
		http_status, http_method, uri
		FROM logs`+rowsFilter.sql("PREWHERE"), rowsFilter.args)
	if err != nil {
		return nil, false, fmt.Errorf("load rows: %w", err)
	}
	byKey := make(map[LogKey]*LogRecord, len(records))
	for _, record := range records {
		byKey[LogKey{record.Timestamp.UnixMilli(), record.ID}] = record
	}
	entries := make([]*LogRecord, 0, len(keys))
	for _, key := range keys {
		if record, ok := byKey[key]; ok {
			entries = append(entries, record)
		} else if retry {
			// A deletion between the two reads can make a full page look like the last one.
			return r.readPage(ctx, prewhere, where, order, limit, offset, skip, false)
		}
	}
	return entries, hasMore, nil
}

// readKeys returns the keys of a page and of the row after it. With skip, a key comes once.
func (r *clickhouseLogRepo) readKeys(ctx context.Context, prewhere, where clause, order string, limit, offset int, skip map[LogKey]struct{}) ([]LogKey, error) {
	for wanted := limit + 1 + len(skip); ; wanted *= 2 {
		query := fmt.Sprintf("SELECT timestamp, id FROM logs%s%s ORDER BY %s LIMIT %d OFFSET %d",
			prewhere.sql("PREWHERE"), where.sql("WHERE"), order, wanted, max(offset, 0))

		var keys []LogKey
		found := 0
		err := r.readWithPolicy(ctx, query, slices.Concat(prewhere.args, where.args), where.omitQueryLog, func(rows *sql.Rows) error {
			var ts time.Time
			var id string
			if err := rows.Scan(&ts, &id); err != nil {
				return err
			}
			found++
			key := LogKey{ts.UnixMilli(), id}
			if _, ok := skip[key]; ok {
				return nil
			}
			// Rows of one key follow each other.
			if skip != nil && len(keys) > 0 && keys[len(keys)-1] == key {
				return nil
			}
			keys = append(keys, key)
			return nil
		})
		// Entries that are stored twice can fill the read: then the page needs a longer one.
		if err != nil || skip == nil || len(keys) > limit || found < wanted {
			return keys, err
		}
	}
}

func normalizePage(limit, offset int) (int, int) {
	if limit <= 0 {
		limit = 100 // Default limit
	}
	if offset < 0 {
		offset = 0
	}
	return limit, offset
}

// Query retrieves logs matching the filter.
// Total is counted only when there are more pages or the offset is past the end.
func (r *clickhouseLogRepo) Query(ctx context.Context, filter *LogFilter) (*LogQueryResult, error) {
	limit, offset := normalizePage(filter.Limit, filter.Offset)

	prewhere, where, err := r.buildConditions(filter)
	if err != nil {
		return nil, err
	}
	entries, hasMore, err := r.queryPage(ctx, prewhere, where, orderOf(filter), limit, offset, filter.Skip)
	if err != nil {
		return nil, fmt.Errorf("query: %w", filterError(filter, err))
	}

	if filter.SkipTotal {
		return &LogQueryResult{Entries: entries, HasMore: hasMore}, nil
	}
	var total int64
	if hasMore || (offset > 0 && len(entries) == 0) {
		// Always get actual count for accurate pagination
		total, err = r.count(ctx, filter, prewhere, where)
		if err != nil {
			return nil, fmt.Errorf("count: %w", err)
		}
	} else {
		// No more results, total is offset + entries we have
		total = int64(offset + len(entries))
	}

	return &LogQueryResult{
		Entries: entries,
		Total:   total,
		HasMore: hasMore,
	}, nil
}

// Count returns the count of logs matching the filter.
func (r *clickhouseLogRepo) Count(ctx context.Context, filter *LogFilter) (int64, error) {
	prewhere, where, err := r.buildConditions(filter)
	if err != nil {
		return 0, err
	}
	return r.count(ctx, filter, prewhere, where)
}

func (r *clickhouseLogRepo) count(ctx context.Context, filter *LogFilter, prewhere, where clause) (int64, error) {
	query := "SELECT count() FROM logs" + prewhere.sql("PREWHERE") + where.sql("WHERE")

	var count int64
	err := r.readWithPolicy(ctx, query, slices.Concat(prewhere.args, where.args), where.omitQueryLog, func(rows *sql.Rows) error {
		return rows.Scan(&count)
	})
	if err != nil {
		return 0, fmt.Errorf("count: %w", filterError(filter, err))
	}

	return count, nil
}

// DeleteBefore removes logs older than the specified time.
func (r *clickhouseLogRepo) DeleteBefore(ctx context.Context, before time.Time) (int64, error) {
	// First get count for return value
	var count int64
	err := r.db.QueryRowContext(ctx, "SELECT count() FROM logs WHERE timestamp < ?", before).Scan(&count)
	if err != nil {
		return 0, fmt.Errorf("count: %w", err)
	}

	// Delete using ALTER TABLE DELETE (async in ClickHouse)
	_, err = r.db.ExecContext(ctx, "ALTER TABLE logs DELETE WHERE timestamp < ?", before)
	if err != nil {
		return 0, fmt.Errorf("delete: %w", err)
	}

	return count, nil
}

// buildConditions constructs the PREWHERE and WHERE clauses based on filter.
func (r *clickhouseLogRepo) buildConditions(filter *LogFilter) (prewhere, where clause, err error) {

	// Build PREWHERE clause for indexed columns (timestamp optimization)
	if !filter.StartTime.IsZero() {
		prewhere.add("timestamp >= ?", filter.StartTime)
	}
	if !filter.EndTime.IsZero() {
		prewhere.add("timestamp <= ?", filter.EndTime)
	}

	// Project filter (always applied for RBAC)
	projectCondition, projectArgs := r.buildProjectFilter(filter)
	if projectCondition != "" {
		prewhere.add(projectCondition, projectArgs...)
	}

	// Build WHERE clause
	if filter.After != nil {
		where.add("(timestamp, id) > "+positionParam, positionArgs(*filter.After)...)
	}

	// DSL filter takes precedence if set
	where.omitQueryLog = filter.FilterSQL != "" || filter.MessageContains != ""
	if filter.FilterSQL != "" {
		where.add("("+filter.FilterSQL+")", filter.FilterArgs...)
		now := time.Now().UnixMilli()
		for i, arg := range where.args {
			if _, ok := arg.(query.CurrentTime); ok {
				where.args[i] = now
			}
		}
	} else {
		// Use flat filters (backward compatibility)

		// Agent filter
		if filter.AgentID != "" {
			where.add("agent_id = ?", filter.AgentID)
		}

		// Level filter
		if filter.Level != "" {
			where.add("level = ?", filter.Level)
		}
		if len(filter.Levels) > 0 {
			where.addIn("level", filter.Levels)
		}

		// Type filter
		if filter.Type != "" {
			where.add("type = ?", filter.Type)
		}
		if len(filter.Types) > 0 {
			where.addIn("type", filter.Types)
		}

		// Source filter
		if filter.Source != "" {
			where.add("source = ?", filter.Source)
		}

		// File path filter
		if filter.FilePath != "" {
			where.add("file_path = ?", filter.FilePath)
		}

		// Full-text search on message
		if filter.MessageContains != "" {
			err = addSearch(&where, filter.MessageContains, filter.SearchMode)
		}
	}

	return prewhere, where, err
}

// orderOf returns the filter's order: newest first by default, and only by allowed columns.
// The id breaks ties, so that pages of unchanged data neither skip nor repeat entries.
func orderOf(filter *LogFilter) string {
	column := "timestamp"
	switch filter.OrderBy {
	case "level", "source", "type", "agent_id", "http_status":
		column = filter.OrderBy
	}
	direction := "ASC"
	if filter.OrderDesc || filter.OrderBy == "" {
		direction = "DESC"
	}
	return fmt.Sprintf("%s %s, id %s", column, direction, direction)
}

// GetErrorRates returns error statistics for the given filter.
func (r *clickhouseLogRepo) GetErrorRates(ctx context.Context, filter *AggregationFilter) (*ErrorRateResult, error) {
	query := `
		SELECT
			count() AS total,
			countIf(level = 'error') AS errors,
			countIf(level = 'warning') AS warnings,
			countIf(level = 'fatal') AS fatals
		FROM logs
	`
	args, whereClause := r.buildAggregationWhere(filter)
	if whereClause != "" {
		query += " WHERE " + whereClause
	}

	result := &ErrorRateResult{}
	err := r.read(ctx, query, args, func(rows *sql.Rows) error {
		return rows.Scan(
			&result.TotalLogs,
			&result.ErrorCount,
			&result.WarningCount,
			&result.FatalCount,
		)
	})
	if err != nil {
		return nil, fmt.Errorf("get error rates: %w", err)
	}

	if result.TotalLogs > 0 {
		result.ErrorRate = float64(result.ErrorCount+result.FatalCount) / float64(result.TotalLogs)
	}

	return result, nil
}

// GetTopSources returns the top sources by log count.
func (r *clickhouseLogRepo) GetTopSources(ctx context.Context, filter *AggregationFilter, limit int) ([]*SourceCount, error) {
	if limit <= 0 {
		limit = 10
	}

	query := `
		SELECT
			source,
			count() AS total,
			countIf(level IN ('error', 'fatal')) AS errors
		FROM logs
	`
	args, whereClause := r.buildAggregationWhere(filter)
	if whereClause != "" {
		query += " WHERE " + whereClause
	}
	query += fmt.Sprintf(" GROUP BY source ORDER BY total DESC LIMIT %d", limit)

	var results []*SourceCount
	err := r.read(ctx, query, args, func(rows *sql.Rows) error {
		sc := &SourceCount{}
		results = append(results, sc)
		return rows.Scan(&sc.Source, &sc.Count, &sc.ErrorCount)
	})
	if err != nil {
		return nil, fmt.Errorf("get top sources: %w", err)
	}

	return results, nil
}

// GetLogVolume returns time-series log volume data.
func (r *clickhouseLogRepo) GetLogVolume(ctx context.Context, filter *AggregationFilter, interval string) ([]*VolumePoint, error) {
	// Determine time function based on interval
	var timeFunc string
	switch interval {
	case "minute":
		timeFunc = "toStartOfMinute(timestamp)"
	case "day":
		timeFunc = "toStartOfDay(timestamp)"
	default: // hour
		timeFunc = "toStartOfHour(timestamp)"
	}

	query := fmt.Sprintf(`
		SELECT
			%s AS ts,
			count() AS total,
			countIf(level IN ('error', 'fatal')) AS errors
		FROM logs
	`, timeFunc)

	args, whereClause := r.buildAggregationWhere(filter)
	if whereClause != "" {
		query += " WHERE " + whereClause
	}
	query += " GROUP BY ts ORDER BY ts ASC"

	var results []*VolumePoint
	err := r.read(ctx, query, args, func(rows *sql.Rows) error {
		vp := &VolumePoint{}
		results = append(results, vp)
		return rows.Scan(&vp.Timestamp, &vp.TotalCount, &vp.ErrorCount)
	})
	if err != nil {
		return nil, fmt.Errorf("get log volume: %w", err)
	}

	return results, nil
}

// GetHTTPStats returns HTTP status code distribution.
func (r *clickhouseLogRepo) GetHTTPStats(ctx context.Context, filter *AggregationFilter) (*HTTPStatsResult, error) {
	query := `
		SELECT
			countIf(http_status >= 200 AND http_status < 300) AS total_2xx,
			countIf(http_status >= 300 AND http_status < 400) AS total_3xx,
			countIf(http_status >= 400 AND http_status < 500) AS total_4xx,
			countIf(http_status >= 500 AND http_status < 600) AS total_5xx
		FROM logs
	`
	args, whereClause := r.buildAggregationWhere(filter)
	if whereClause != "" {
		query += " WHERE " + whereClause + " AND http_status > 0"
	} else {
		query += " WHERE http_status > 0"
	}

	result := &HTTPStatsResult{}
	err := r.read(ctx, query, args, func(rows *sql.Rows) error {
		return rows.Scan(
			&result.Total2xx,
			&result.Total3xx,
			&result.Total4xx,
			&result.Total5xx,
		)
	})
	if err != nil {
		return nil, fmt.Errorf("get http stats: %w", err)
	}

	if filter.SkipTopURIs {
		return result, nil
	}

	// Get top URIs
	uriQuery := `
		SELECT uri, count() AS cnt
		FROM logs
	`
	if whereClause != "" {
		uriQuery += " WHERE " + whereClause + " AND http_status > 0 AND uri != ''"
	} else {
		uriQuery += " WHERE http_status > 0 AND uri != ''"
	}
	uriQuery += " GROUP BY uri ORDER BY cnt DESC LIMIT 10"

	err = r.read(ctx, uriQuery, args, func(rows *sql.Rows) error {
		uc := &URICount{}
		result.TopURIs = append(result.TopURIs, uc)
		return rows.Scan(&uc.URI, &uc.Count)
	})
	if err != nil {
		return nil, fmt.Errorf("get top uris: %w", err)
	}

	return result, nil
}

// buildProjectFilter builds the project filter clause for log queries.
func (r *clickhouseLogRepo) buildProjectFilter(filter *LogFilter) (string, []interface{}) {
	var conditions []string
	var args []interface{}

	// Specific single project filter
	if filter.ProjectID != "" {
		return "project_id = ?", []interface{}{filter.ProjectID}
	}

	// Multiple projects filter (user's accessible projects)
	if len(filter.ProjectIDs) > 0 {
		placeholders := make([]string, len(filter.ProjectIDs))
		for i, p := range filter.ProjectIDs {
			placeholders[i] = "?"
			args = append(args, p)
		}
		conditions = append(conditions, fmt.Sprintf("project_id IN (%s)", strings.Join(placeholders, ", ")))
	}

	// Include unassigned logs (project_id = '')
	if filter.IncludeUnassigned {
		conditions = append(conditions, "project_id = ''")
	}

	if len(conditions) == 0 {
		// Non-nil empty ProjectIDs denotes an explicit empty scope; nil means unrestricted.
		if filter.ProjectIDs != nil {
			return "1 = 0", nil
		}
		return "", nil
	}

	return "(" + strings.Join(conditions, " OR ") + ")", args
}

// buildAggregationProjectFilter builds the project filter for aggregation queries.
func (r *clickhouseLogRepo) buildAggregationProjectFilter(filter *AggregationFilter) (string, []interface{}) {
	var conditions []string
	var args []interface{}

	// Specific single project filter
	if filter.ProjectID != "" {
		return "project_id = ?", []interface{}{filter.ProjectID}
	}

	// Multiple projects filter
	if len(filter.ProjectIDs) > 0 {
		placeholders := make([]string, len(filter.ProjectIDs))
		for i, p := range filter.ProjectIDs {
			placeholders[i] = "?"
			args = append(args, p)
		}
		conditions = append(conditions, fmt.Sprintf("project_id IN (%s)", strings.Join(placeholders, ", ")))
	}

	// Include unassigned logs
	if filter.IncludeUnassigned {
		conditions = append(conditions, "project_id = ''")
	}

	if len(conditions) == 0 {
		// Non-nil empty ProjectIDs denotes an explicit empty scope; nil means unrestricted.
		if filter.ProjectIDs != nil {
			return "1 = 0", nil
		}
		return "", nil
	}

	return "(" + strings.Join(conditions, " OR ") + ")", args
}

// GetByID retrieves a single log entry by ID.
func (r *clickhouseLogRepo) GetByID(ctx context.Context, id string) (*LogRecord, error) {
	query := `
		SELECT id, project_id, timestamp, level, message, source, type,
		       agent_id, file_path, line_number, fields, labels,
		       http_status, http_method, uri
		FROM logs
		WHERE id = ?
		LIMIT 1
	`

	parsed, err := uuid.Parse(id)
	if err != nil {
		return nil, ErrLogID
	}
	entries, err := r.queryRecords(ctx, query, []interface{}{parsed.String()})
	if err != nil {
		return nil, fmt.Errorf("get by id: %w", err)
	}
	if len(entries) == 0 {
		//nolint:nilnil
		return nil, nil
	}
	return entries[0], nil
}

// GetContext retrieves logs surrounding a target log entry.
func (r *clickhouseLogRepo) GetContext(ctx context.Context, filter *ContextFilter) (*ContextResult, error) {
	if filter.Before > 50 {
		filter.Before = 50
	}
	if filter.After > 50 {
		filter.After = 50
	}

	// 1-hour window around anchor
	windowStart := filter.Timestamp.Add(-1 * time.Hour)
	windowEnd := filter.Timestamp.Add(1 * time.Hour)

	result := &ContextResult{}

	// Get target log
	target := filter.Target
	if target == nil {
		var err error
		target, err = r.GetByID(ctx, filter.TargetID)
		if err != nil {
			return nil, fmt.Errorf("get target: %w", err)
		}
		if target == nil {
			//nolint:nilnil
			return nil, nil
		}
	}
	result.Target = target

	anchor := LogPosition{Timestamp: filter.Timestamp, ID: target.ID}
	contextPage := func(from, to time.Time, comparison string, cursor LogPosition, order string, limit int) ([]*LogRecord, bool, error) {
		var prewhere, where clause
		prewhere.add("timestamp >= "+millisParam, from.UnixMilli())
		prewhere.add("timestamp <= "+millisParam, to.UnixMilli())
		prewhere.add("project_id = ?", filter.ProjectID)
		where.add("agent_id = ?", filter.AgentID)
		where.add("(timestamp, id) "+comparison+" "+positionParam, positionArgs(cursor)...)
		return r.queryPage(ctx, prewhere, where, order, limit, 0, nil)
	}

	// Query BEFORE logs (older than anchor)
	if filter.Before > 0 {
		cursor := anchor
		if parsed, ok := parseCursor(filter.BeforeCursor); ok {
			cursor = parsed
		}

		beforeLogs, hasMore, err := contextPage(windowStart, filter.Timestamp, "<", cursor, "timestamp DESC, id DESC", filter.Before)
		if err != nil {
			return nil, fmt.Errorf("query before: %w", err)
		}
		result.HasMoreBefore = hasMore

		// Set cursor from oldest log in result
		if len(beforeLogs) > 0 {
			oldest := beforeLogs[len(beforeLogs)-1]
			result.BeforeCursor = formatCursor(oldest.Timestamp, oldest.ID)
		}

		// Reverse to oldest-first order
		for i, j := 0, len(beforeLogs)-1; i < j; i, j = i+1, j-1 {
			beforeLogs[i], beforeLogs[j] = beforeLogs[j], beforeLogs[i]
		}
		result.Before = beforeLogs
	}

	// Query AFTER logs (newer than anchor)
	if filter.After > 0 {
		cursor := anchor
		if parsed, ok := parseCursor(filter.AfterCursor); ok {
			cursor = parsed
		}

		afterLogs, hasMore, err := contextPage(filter.Timestamp, windowEnd, ">", cursor, "timestamp ASC, id ASC", filter.After)
		if err != nil {
			return nil, fmt.Errorf("query after: %w", err)
		}
		result.HasMoreAfter = hasMore

		// Set cursor from newest log in result
		if len(afterLogs) > 0 {
			newest := afterLogs[len(afterLogs)-1]
			result.AfterCursor = formatCursor(newest.Timestamp, newest.ID)
		}

		result.After = afterLogs
	}

	return result, nil
}

// queryRecords loads full entries, but not their raw lines: no reader shows them,
// and they would take a third of the memory of a large page.
func (r *clickhouseLogRepo) queryRecords(ctx context.Context, query string, args []interface{}) ([]*LogRecord, error) {
	var entries []*LogRecord
	err := r.read(ctx, query, args, func(rows *sql.Rows) error {
		entry := &LogRecord{}
		var fieldsJSON, labelsJSON string

		err := rows.Scan(
			&entry.ID,
			&entry.ProjectID,
			&entry.Timestamp,
			&entry.Level,
			&entry.Message,
			&entry.Source,
			&entry.Type,
			&entry.AgentID,
			&entry.FilePath,
			&entry.LineNumber,
			&fieldsJSON,
			&labelsJSON,
			&entry.HTTPStatus,
			&entry.HTTPMethod,
			&entry.URI,
		)
		if err != nil {
			return err
		}

		if fieldsJSON != "" {
			if err := json.Unmarshal([]byte(fieldsJSON), &entry.Fields); err != nil {
				log.Printf("warning: failed to unmarshal fields for log entry %s: %v", entry.ID, err)
			}
		}
		if labelsJSON != "" {
			if err := json.Unmarshal([]byte(labelsJSON), &entry.Labels); err != nil {
				log.Printf("warning: failed to unmarshal labels for log entry %s: %v", entry.ID, err)
			}
		}

		entries = append(entries, entry)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return entries, nil
}

// The driver binds time.Time with whole seconds only, so exact comparisons pass milliseconds.
const (
	millisParam   = "fromUnixTimestamp64Milli(toInt64(?))"
	positionParam = "(" + millisParam + ", toUUID(?))"
)

func positionArgs(p LogPosition) []interface{} {
	id := p.ID
	if id == "" {
		id = uuid.Nil.String()
	}
	return []interface{}{p.Timestamp.UnixMilli(), id}
}

// formatCursor creates a cursor string from timestamp and ID.
func formatCursor(ts time.Time, id string) string {
	return ts.Format(time.RFC3339Nano) + ":" + id
}

// parseCursor extracts timestamp and ID from cursor string.
func parseCursor(cursor string) (LogPosition, bool) {
	idx := strings.LastIndex(cursor, ":")
	if idx == -1 {
		return LogPosition{}, false
	}
	ts, err := time.Parse(time.RFC3339Nano, cursor[:idx])
	if err != nil {
		return LogPosition{}, false
	}
	id := cursor[idx+1:]
	if _, err := uuid.Parse(id); err != nil {
		return LogPosition{}, false
	}
	return LogPosition{Timestamp: ts, ID: id}, true
}

// buildAggregationWhere builds WHERE clause for aggregation queries.
func (r *clickhouseLogRepo) buildAggregationWhere(filter *AggregationFilter) ([]interface{}, string) {
	var conditions []string
	var args []interface{}

	// Project filter
	projectCondition, projectArgs := r.buildAggregationProjectFilter(filter)
	if projectCondition != "" {
		conditions = append(conditions, projectCondition)
		args = append(args, projectArgs...)
	}

	if !filter.StartTime.IsZero() {
		conditions = append(conditions, "timestamp >= ?")
		args = append(args, filter.StartTime)
	}
	if !filter.EndTime.IsZero() {
		conditions = append(conditions, "timestamp <= ?")
		args = append(args, filter.EndTime)
	}
	if filter.AgentID != "" {
		conditions = append(conditions, "agent_id = ?")
		args = append(args, filter.AgentID)
	}
	if filter.Type != "" {
		conditions = append(conditions, "type = ?")
		args = append(args, filter.Type)
	}

	return args, strings.Join(conditions, " AND ")
}
