package storage

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"strings"
	"sync"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/ClickHouse/clickhouse-go/v2/ext"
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

	s.db = db
	s.logs = &clickhouseLogRepo{db: db}
	return nil
}

// Close closes the database connection.
func (s *ClickHouseStorage) Close() error {
	if s.db == nil {
		return nil
	}
	return s.db.Close()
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
			_date Date DEFAULT toDate(timestamp)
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
	migrations := []string{
		"ALTER TABLE logs ADD COLUMN IF NOT EXISTS project_id String DEFAULT '' AFTER id",
	}
	for _, migration := range migrations {
		if _, err := s.db.ExecContext(ctx, migration); err != nil {
			fmt.Printf("warning: migration failed (may already exist): %v\n", err)
		}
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

	return nil
}

// Ping checks the connection health.
func (s *ClickHouseStorage) Ping(ctx context.Context) error {
	return s.db.PingContext(ctx)
}

// Logs returns the log repository.
func (s *ClickHouseStorage) Logs() LogRepository {
	return s.logs
}

// clickhouseLogRepo implements LogRepository for ClickHouse.
type clickhouseLogRepo struct {
	db *sql.DB

	insertMu sync.Mutex
	settled  bool // no insert with an unknown outcome is left, under insertMu
}

// InsertBatch stores the entries whose ID is not in the table yet, so a batch
// can be repeated after any error. It relies on being the table's only writer:
// calls run one at a time.
func (r *clickhouseLogRepo) InsertBatch(ctx context.Context, entries []*LogRecord) error {
	if len(entries) == 0 {
		return nil
	}

	r.insertMu.Lock()
	defer r.insertMu.Unlock()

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

	r.settled = false
	if err := r.insert(ctx, entries); err != nil {
		return err
	}
	r.settled = true
	return nil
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
			"SELECT toInt64(count()) FROM system.processes WHERE startsWith(query_id, ?)", insertQueryPrefix).Scan(&running)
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

// withoutStored returns the entries whose ID is neither in the table nor repeated in the batch.
func (r *clickhouseLogRepo) withoutStored(ctx context.Context, entries []*LogRecord) ([]*LogRecord, error) {
	sent, err := ext.NewTable("sent", ext.Column("ts", "DateTime64(3, 'UTC')"), ext.Column("id", "UUID"))
	if err != nil {
		return nil, err
	}
	seen := make(map[string]bool, len(entries))
	var first, last time.Time
	for _, entry := range entries {
		if entry.ID == "" || seen[entry.ID] {
			continue
		}
		seen[entry.ID] = true
		if err := sent.Append(entry.Timestamp, entry.ID); err != nil {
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
		SELECT toString(id) FROM logs
		WHERE timestamp >= fromUnixTimestamp64Milli(?) AND timestamp <= fromUnixTimestamp64Milli(?)
			AND (timestamp, id) IN (SELECT ts, id FROM sent)
	`, first.UnixMilli(), last.UnixMilli())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		delete(seen, id)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	fresh := make([]*LogRecord, 0, len(entries))
	for _, entry := range entries {
		if entry.ID == "" || seen[entry.ID] {
			fresh = append(fresh, entry)
			delete(seen, entry.ID)
		}
	}
	return fresh, nil
}

// insert writes the entries in one ClickHouse insert.
func (r *clickhouseLogRepo) insert(ctx context.Context, entries []*LogRecord) error {
	ctx = clickhouse.Context(ctx, clickhouse.WithQueryID(insertQueryPrefix+uuid.NewString()))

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

// Query retrieves logs matching the filter.
// Uses limit+1 optimization to determine HasMore without a separate COUNT query.
// Only computes Total when on first page (offset=0) for pagination UI.
func (r *clickhouseLogRepo) Query(ctx context.Context, filter *LogFilter) (*LogQueryResult, error) {
	// Use local copy to avoid mutating input filter
	// Fetch limit+1 to efficiently detect if there are more results
	queryFilter := *filter
	if queryFilter.Limit > 0 {
		queryFilter.Limit = filter.Limit + 1
	}

	query, args := r.buildQuery(&queryFilter, false)

	rows, err := r.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("query: %w", err)
	}
	defer rows.Close()

	var entries []*LogRecord
	for rows.Next() {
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
			&entry.Raw,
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
			return nil, fmt.Errorf("scan: %w", err)
		}

		// Parse JSON fields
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
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("rows: %w", err)
	}

	// Determine HasMore from fetched data (O(1) instead of separate COUNT)
	hasMore := false
	if filter.Limit > 0 && len(entries) > filter.Limit {
		hasMore = true
		entries = entries[:filter.Limit] // Return only requested limit
	}

	// Compute Total for accurate pagination
	var total int64
	if hasMore {
		// Always get actual count for accurate pagination
		total, err = r.Count(ctx, filter)
		if err != nil {
			return nil, fmt.Errorf("count: %w", err)
		}
	} else {
		// No more results, total is offset + entries we have
		total = int64(filter.Offset + len(entries))
	}

	return &LogQueryResult{
		Entries: entries,
		Total:   total,
		HasMore: hasMore,
	}, nil
}

// Count returns the count of logs matching the filter.
func (r *clickhouseLogRepo) Count(ctx context.Context, filter *LogFilter) (int64, error) {
	query, args := r.buildQuery(filter, true)

	var count int64
	err := r.db.QueryRowContext(ctx, query, args...).Scan(&count)
	if err != nil {
		return 0, fmt.Errorf("count: %w", err)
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

// buildQuery constructs the SQL query based on filter.
func (r *clickhouseLogRepo) buildQuery(filter *LogFilter, countOnly bool) (string, []interface{}) {
	var sb strings.Builder
	var args []interface{}
	var prewhereArgs []interface{}

	if countOnly {
		sb.WriteString("SELECT count() FROM logs")
	} else {
		sb.WriteString(`
			SELECT id, project_id, timestamp, level, message, source, type, raw,
			       agent_id, file_path, line_number, fields, labels,
			       http_status, http_method, uri
			FROM logs
		`)
	}

	// Build PREWHERE clause for indexed columns (timestamp optimization)
	var prewhereConditions []string
	if !filter.StartTime.IsZero() {
		prewhereConditions = append(prewhereConditions, "timestamp >= ?")
		prewhereArgs = append(prewhereArgs, filter.StartTime)
	}
	if !filter.EndTime.IsZero() {
		prewhereConditions = append(prewhereConditions, "timestamp <= ?")
		prewhereArgs = append(prewhereArgs, filter.EndTime)
	}

	// Build WHERE clause
	var conditions []string

	// Project filter (always applied for RBAC)
	projectCondition, projectArgs := r.buildProjectFilter(filter)
	if projectCondition != "" {
		conditions = append(conditions, projectCondition)
		args = append(args, projectArgs...)
	}

	// DSL filter takes precedence if set
	if filter.FilterSQL != "" {
		conditions = append(conditions, "("+filter.FilterSQL+")")
		args = append(args, filter.FilterArgs...)
	} else {
		// Use flat filters (backward compatibility)

		// Agent filter
		if filter.AgentID != "" {
			conditions = append(conditions, "agent_id = ?")
			args = append(args, filter.AgentID)
		}

		// Level filter
		if filter.Level != "" {
			conditions = append(conditions, "level = ?")
			args = append(args, filter.Level)
		}
		if len(filter.Levels) > 0 {
			placeholders := make([]string, len(filter.Levels))
			for i, l := range filter.Levels {
				placeholders[i] = "?"
				args = append(args, l)
			}
			conditions = append(conditions, fmt.Sprintf("level IN (%s)", strings.Join(placeholders, ", ")))
		}

		// Type filter
		if filter.Type != "" {
			conditions = append(conditions, "type = ?")
			args = append(args, filter.Type)
		}
		if len(filter.Types) > 0 {
			placeholders := make([]string, len(filter.Types))
			for i, t := range filter.Types {
				placeholders[i] = "?"
				args = append(args, t)
			}
			conditions = append(conditions, fmt.Sprintf("type IN (%s)", strings.Join(placeholders, ", ")))
		}

		// Source filter
		if filter.Source != "" {
			conditions = append(conditions, "source = ?")
			args = append(args, filter.Source)
		}

		// File path filter
		if filter.FilePath != "" {
			conditions = append(conditions, "file_path = ?")
			args = append(args, filter.FilePath)
		}

		// Full-text search on message with search mode support (Milestone 21)
		if filter.MessageContains != "" {
			switch filter.SearchMode {
			case SearchModeSubstring:
				conditions = append(conditions, "position(message, ?) > 0")
				args = append(args, filter.MessageContains)
			case SearchModePhrase:
				words := strings.Fields(filter.MessageContains)
				for _, word := range words {
					conditions = append(conditions, "hasToken(message, ?)")
					args = append(args, word)
				}
			default: // SearchModeToken
				conditions = append(conditions, "hasToken(message, ?)")
				args = append(args, filter.MessageContains)
			}
		}
	}

	// Append PREWHERE clause (ClickHouse optimization for indexed columns)
	if len(prewhereConditions) > 0 {
		sb.WriteString(" PREWHERE ")
		sb.WriteString(strings.Join(prewhereConditions, " AND "))
	}

	// Append WHERE clause
	if len(conditions) > 0 {
		sb.WriteString(" WHERE ")
		sb.WriteString(strings.Join(conditions, " AND "))
	}

	// Combine args: prewhere args first, then where args
	prewhereArgs = append(prewhereArgs, args...)

	// Skip ORDER BY and LIMIT for count queries
	if countOnly {
		return sb.String(), prewhereArgs
	}

	// ORDER BY - use allowlist to prevent SQL injection
	// Map of allowed sort fields to their actual column names
	allowedOrderColumns := map[string]string{
		"timestamp":   "timestamp",
		"level":       "level",
		"source":      "source",
		"type":        "type",
		"agent_id":    "agent_id",
		"http_status": "http_status",
	}
	orderBy := "timestamp" // default
	if filter.OrderBy != "" {
		if col, ok := allowedOrderColumns[filter.OrderBy]; ok {
			orderBy = col
		}
		// If not in allowlist, use default (timestamp)
	}
	orderDir := "DESC"
	if !filter.OrderDesc && filter.OrderBy != "" {
		orderDir = "ASC"
	}
	sb.WriteString(fmt.Sprintf(" ORDER BY %s %s", orderBy, orderDir))

	// LIMIT and OFFSET
	limit := filter.Limit
	if limit == 0 {
		limit = 100 // Default limit
	}
	sb.WriteString(fmt.Sprintf(" LIMIT %d", limit))
	if filter.Offset > 0 {
		sb.WriteString(fmt.Sprintf(" OFFSET %d", filter.Offset))
	}

	return sb.String(), prewhereArgs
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
	err := r.db.QueryRowContext(ctx, query, args...).Scan(
		&result.TotalLogs,
		&result.ErrorCount,
		&result.WarningCount,
		&result.FatalCount,
	)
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

	rows, err := r.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("get top sources: %w", err)
	}
	defer rows.Close()

	var results []*SourceCount
	for rows.Next() {
		sc := &SourceCount{}
		if err := rows.Scan(&sc.Source, &sc.Count, &sc.ErrorCount); err != nil {
			return nil, fmt.Errorf("scan source count: %w", err)
		}
		results = append(results, sc)
	}

	return results, rows.Err()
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

	rows, err := r.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("get log volume: %w", err)
	}
	defer rows.Close()

	var results []*VolumePoint
	for rows.Next() {
		vp := &VolumePoint{}
		if err := rows.Scan(&vp.Timestamp, &vp.TotalCount, &vp.ErrorCount); err != nil {
			return nil, fmt.Errorf("scan volume point: %w", err)
		}
		results = append(results, vp)
	}

	return results, rows.Err()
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
	err := r.db.QueryRowContext(ctx, query, args...).Scan(
		&result.Total2xx,
		&result.Total3xx,
		&result.Total4xx,
		&result.Total5xx,
	)
	if err != nil {
		return nil, fmt.Errorf("get http stats: %w", err)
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

	rows, err := r.db.QueryContext(ctx, uriQuery, args...)
	if err != nil {
		return nil, fmt.Errorf("get top uris: %w", err)
	}
	defer rows.Close()

	for rows.Next() {
		uc := &URICount{}
		if err := rows.Scan(&uc.URI, &uc.Count); err != nil {
			return nil, fmt.Errorf("scan uri count: %w", err)
		}
		result.TopURIs = append(result.TopURIs, uc)
	}

	return result, rows.Err()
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
		return "", nil // No project filter (admin sees all)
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
		return "", nil
	}

	return "(" + strings.Join(conditions, " OR ") + ")", args
}

// GetByID retrieves a single log entry by ID.
func (r *clickhouseLogRepo) GetByID(ctx context.Context, id string) (*LogRecord, error) {
	query := `
		SELECT id, project_id, timestamp, level, message, source, type, raw,
		       agent_id, file_path, line_number, fields, labels,
		       http_status, http_method, uri
		FROM logs
		WHERE id = ?
		LIMIT 1
	`

	entry := &LogRecord{}
	var fieldsJSON, labelsJSON string

	err := r.db.QueryRowContext(ctx, query, id).Scan(
		&entry.ID,
		&entry.ProjectID,
		&entry.Timestamp,
		&entry.Level,
		&entry.Message,
		&entry.Source,
		&entry.Type,
		&entry.Raw,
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
		if err == sql.ErrNoRows {
			//nolint:nilnil
			return nil, nil
		}
		return nil, fmt.Errorf("get by id: %w", err)
	}

	// Parse JSON fields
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

	return entry, nil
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
	target, err := r.GetByID(ctx, filter.TargetID)
	if err != nil {
		return nil, fmt.Errorf("get target: %w", err)
	}
	if target == nil {
		//nolint:nilnil
		return nil, nil
	}
	result.Target = target

	// Build base conditions
	baseConditions := "project_id = ? AND agent_id = ?"
	baseArgs := []interface{}{filter.ProjectID, filter.AgentID}

	// Query BEFORE logs (older than anchor)
	if filter.Before > 0 {
		beforeQuery := fmt.Sprintf(`
			SELECT id, project_id, timestamp, level, message, source, type, raw,
			       agent_id, file_path, line_number, fields, labels,
			       http_status, http_method, uri
			FROM logs
			PREWHERE timestamp >= ? AND timestamp <= ?
			WHERE %s AND (timestamp < ? OR (timestamp = ? AND id < ?))
			ORDER BY timestamp DESC, id DESC
			LIMIT ?
		`, baseConditions)

		cursorTS, cursorID := filter.Timestamp, filter.TargetID
		if filter.BeforeCursor != "" {
			parsedTS, parsedID, ok := parseCursor(filter.BeforeCursor)
			if ok {
				cursorTS, cursorID = parsedTS, parsedID
			}
		}

		beforeArgs := append([]interface{}{windowStart, filter.Timestamp}, baseArgs...)
		beforeArgs = append(beforeArgs, cursorTS, cursorTS, cursorID, filter.Before+1)

		beforeRows, err := r.db.QueryContext(ctx, beforeQuery, beforeArgs...)
		if err != nil {
			return nil, fmt.Errorf("query before: %w", err)
		}
		defer beforeRows.Close()

		beforeLogs, err := r.scanLogRows(beforeRows)
		if err != nil {
			return nil, fmt.Errorf("scan before: %w", err)
		}

		// Check HasMore and trim
		if len(beforeLogs) > filter.Before {
			result.HasMoreBefore = true
			beforeLogs = beforeLogs[:filter.Before]
		}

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
		afterQuery := fmt.Sprintf(`
			SELECT id, project_id, timestamp, level, message, source, type, raw,
			       agent_id, file_path, line_number, fields, labels,
			       http_status, http_method, uri
			FROM logs
			PREWHERE timestamp >= ? AND timestamp <= ?
			WHERE %s AND (timestamp > ? OR (timestamp = ? AND id > ?))
			ORDER BY timestamp ASC, id ASC
			LIMIT ?
		`, baseConditions)

		cursorTS, cursorID := filter.Timestamp, filter.TargetID
		if filter.AfterCursor != "" {
			parsedTS, parsedID, ok := parseCursor(filter.AfterCursor)
			if ok {
				cursorTS, cursorID = parsedTS, parsedID
			}
		}

		afterArgs := append([]interface{}{filter.Timestamp, windowEnd}, baseArgs...)
		afterArgs = append(afterArgs, cursorTS, cursorTS, cursorID, filter.After+1)

		afterRows, err := r.db.QueryContext(ctx, afterQuery, afterArgs...)
		if err != nil {
			return nil, fmt.Errorf("query after: %w", err)
		}
		defer afterRows.Close()

		afterLogs, err := r.scanLogRows(afterRows)
		if err != nil {
			return nil, fmt.Errorf("scan after: %w", err)
		}

		// Check HasMore and trim
		if len(afterLogs) > filter.After {
			result.HasMoreAfter = true
			afterLogs = afterLogs[:filter.After]
		}

		// Set cursor from newest log in result
		if len(afterLogs) > 0 {
			newest := afterLogs[len(afterLogs)-1]
			result.AfterCursor = formatCursor(newest.Timestamp, newest.ID)
		}

		result.After = afterLogs
	}

	return result, nil
}

// scanLogRows scans rows into LogRecord slice.
func (r *clickhouseLogRepo) scanLogRows(rows *sql.Rows) ([]*LogRecord, error) {
	var entries []*LogRecord
	for rows.Next() {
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
			&entry.Raw,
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
			return nil, fmt.Errorf("scan: %w", err)
		}

		if fieldsJSON != "" {
			if err := json.Unmarshal([]byte(fieldsJSON), &entry.Fields); err != nil {
				log.Printf("warning: failed to unmarshal fields: %v", err)
			}
		}
		if labelsJSON != "" {
			if err := json.Unmarshal([]byte(labelsJSON), &entry.Labels); err != nil {
				log.Printf("warning: failed to unmarshal labels: %v", err)
			}
		}

		entries = append(entries, entry)
	}
	return entries, rows.Err()
}

// formatCursor creates a cursor string from timestamp and ID.
func formatCursor(ts time.Time, id string) string {
	return ts.Format(time.RFC3339Nano) + ":" + id
}

// parseCursor extracts timestamp and ID from cursor string.
func parseCursor(cursor string) (time.Time, string, bool) {
	idx := strings.LastIndex(cursor, ":")
	if idx == -1 {
		return time.Time{}, "", false
	}
	tsStr := cursor[:idx]
	id := cursor[idx+1:]
	ts, err := time.Parse(time.RFC3339Nano, tsStr)
	if err != nil {
		return time.Time{}, "", false
	}
	return ts, id, true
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
