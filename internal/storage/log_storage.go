// Package storage provides database storage interfaces and implementations.
package storage

import (
	"cmp"
	"context"
	"errors"
	"log"
	"strings"
	"time"
)

// SearchMode defines the full-text search behavior.
type SearchMode int

const (
	// SearchModeToken uses hasToken() for word boundary matching (default).
	SearchModeToken SearchMode = iota
	// SearchModeSubstring uses position() for substring matching.
	SearchModeSubstring
	// SearchModePhrase uses multiple hasToken() for phrase matching.
	SearchModePhrase
)

// LogStorage defines operations for log persistence.
// This is separate from the main Storage interface as logs have
// different access patterns (high-volume writes, time-series queries).
type LogStorage interface {
	// Open initializes the log storage connection.
	Open() error
	// Close closes the log storage connection.
	Close() error
	// Migrate creates or updates the log storage schema.
	Migrate() error
	// Ping checks the connection health.
	Ping(ctx context.Context) error

	// Logs returns the log repository.
	Logs() LogRepository
}

// Reachable reports whether the log storage answers, to tell a storage that is
// down from a failed query.
func Reachable(ctx context.Context, s LogStorage) bool {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	err := s.Ping(ctx)
	if err != nil {
		log.Printf("log storage ping: %v", err)
	}
	return err == nil
}

// LogRepository defines log CRUD operations.
type LogRepository interface {
	// InsertBatch inserts multiple log entries in a single batch.
	InsertBatch(ctx context.Context, entries []*LogRecord) error

	// GetByID retrieves a single log entry by ID.
	GetByID(ctx context.Context, id string) (*LogRecord, error)

	// GetContext retrieves logs surrounding a target log entry.
	GetContext(ctx context.Context, filter *ContextFilter) (*ContextResult, error)

	// Query retrieves logs matching the given filters.
	Query(ctx context.Context, filter *LogFilter) (*LogQueryResult, error)

	// Count returns the count of logs matching the filter.
	Count(ctx context.Context, filter *LogFilter) (int64, error)

	// DeleteBefore removes logs older than the specified time.
	DeleteBefore(ctx context.Context, before time.Time) (int64, error)

	// CountByProject returns the number of logs belonging to a project.
	CountByProject(ctx context.Context, projectID string) (int64, error)

	// DeleteByProject removes all logs belonging to a project and updates summary tables.
	DeleteByProject(ctx context.Context, projectID string) (int64, error)

	// DeleteProject removes logs and the record under the insert lock, then skips queued entries for this ID.
	DeleteProject(ctx context.Context, projectID string, deleteRecord func() error) (int64, error)

	// CountByProjectText returns the number of logs in a project matching text.
	CountByProjectText(ctx context.Context, projectID, text string) (int64, error)

	// DeleteByProjectText removes logs in a project matching text and updates summary tables.
	DeleteByProjectText(ctx context.Context, projectID, text string) (int64, error)

	// GetErrorRates returns error statistics for the given filter.
	GetErrorRates(ctx context.Context, filter *AggregationFilter) (*ErrorRateResult, error)

	// GetTopSources returns the top sources by log count.
	GetTopSources(ctx context.Context, filter *AggregationFilter, limit int) ([]*SourceCount, error)

	// GetLogVolume returns time-series log volume data.
	// interval: "hour", "day", "minute"
	GetLogVolume(ctx context.Context, filter *AggregationFilter, interval string) ([]*VolumePoint, error)

	// GetHTTPStats returns HTTP status code distribution.
	GetHTTPStats(ctx context.Context, filter *AggregationFilter) (*HTTPStatsResult, error)
}

// LogRecord represents a log entry for storage.
type LogRecord struct {
	// ID is the unique identifier for the log entry.
	ID string

	// ProjectID is the project this log belongs to (empty = unassigned).
	ProjectID string

	// Timestamp is when the log event occurred.
	Timestamp time.Time

	// Level is the severity level (debug, info, warning, error, fatal, unknown).
	Level string

	// Message is the main log message content.
	Message string

	// Source identifies where the log came from.
	Source string

	// Type is the log format type (nginx, apache, magento, prestashop, shopware, wordpress,
	// woocommerce, php, unknown).
	Type string

	// Raw is the original unparsed log line.
	Raw string

	// AgentID is the ID of the agent that sent the log.
	AgentID string

	// FilePath is the path to the source file.
	FilePath string

	// LineNumber is the position in the source file.
	LineNumber int64

	// Fields contains parser-specific extracted data (status, method, uri, pid, etc.).
	Fields map[string]interface{}

	// Labels are key-value pairs for categorization.
	Labels map[string]string

	// Denormalized fields for fast filtering (extracted from Fields).
	HTTPStatus int
	HTTPMethod string
	URI        string
}

// ErrQueryTooLarge means a query hit its memory cap; a narrower time range or filter can help.
var ErrQueryTooLarge = errors.New("query needs too much memory")

// ErrFilter means the database cannot evaluate the filter expression.
var ErrFilter = errors.New("the filter is no condition, compares values that cannot be compared, or has an invalid pattern")

// ErrLogID means the ID asked for is no log ID.
var ErrLogID = errors.New("log id must be a UUID")

// LogPosition is a place in the (timestamp, id) order of entries.
// An empty ID stands before all entries of that timestamp.
type LogPosition struct {
	Timestamp time.Time
	ID        string
}

// LogKey identifies a log row.
type LogKey struct {
	Millis int64
	ID     string
}

// Compare orders keys as ClickHouse does, which sorts UUIDs by their second half first.
func (k LogKey) Compare(other LogKey) int {
	first, second := uuidHalves(k.ID)
	otherFirst, otherSecond := uuidHalves(other.ID)
	return cmp.Or(cmp.Compare(k.Millis, other.Millis), strings.Compare(second, otherSecond), strings.Compare(first, otherFirst))
}

func uuidHalves(id string) (first, second string) {
	const half = len("00000000-0000-0000")
	if len(id) <= half {
		return id, ""
	}
	return id[:half], id[half:]
}

// LogFilter defines query parameters for log retrieval.
type LogFilter struct {
	// Project filter.
	ProjectID         string   // Single project filter.
	ProjectIDs        []string // Multiple projects filter (for users with access to multiple).
	IncludeUnassigned bool     // Include logs where project_id = ''.

	// Time range (required for efficient queries).
	StartTime time.Time
	EndTime   time.Time

	// Optional filters.
	AgentID  string
	Level    string   // Single level or empty for all.
	Levels   []string // Multiple levels.
	Type     string
	Types    []string
	Source   string
	FilePath string

	// Full-text search.
	MessageContains string
	SearchMode      SearchMode // Token (default), Substring, or Phrase

	// After keeps only entries that follow this position in (timestamp, id) order.
	After *LogPosition

	// Skip leaves these entries out before the page is cut. For use with SkipTotal and without Offset, which count them.
	Skip map[LogKey]struct{}

	// Pagination.
	SkipTotal bool // Return entries and HasMore only.
	Limit     int
	Offset    int

	// Sorting (default: timestamp DESC).
	OrderBy   string // "timestamp", "level"
	OrderDesc bool

	// DSL filter (takes precedence over flat filters if set).
	FilterExpr string // Original expression for display/debugging.
	FilterSQL  string // Generated SQL WHERE clause.
	FilterArgs []any  // SQL parameters.
}

// LogQueryResult contains query results with pagination info.
type LogQueryResult struct {
	// Entries contains the matching log records.
	Entries []*LogRecord

	// Total is the total number of matching records (for pagination).
	Total int64

	// HasMore indicates if there are more results available.
	HasMore bool
}

// AggregationFilter defines parameters for aggregation queries.
type AggregationFilter struct {
	SkipTopURIs       bool
	ProjectID         string   // Single project filter.
	ProjectIDs        []string // Multiple projects filter.
	IncludeUnassigned bool     // Include logs where project_id = ''.
	StartTime         time.Time
	EndTime           time.Time
	AgentID           string
	Type              string
}

// ErrorRateResult contains error statistics.
type ErrorRateResult struct {
	TotalLogs    int64
	ErrorCount   int64
	WarningCount int64
	FatalCount   int64
	ErrorRate    float64 // (error + fatal) / total
}

// SourceCount represents log count per source.
type SourceCount struct {
	Source     string
	Count      int64
	ErrorCount int64
}

// VolumePoint represents a time-series data point.
type VolumePoint struct {
	Timestamp  time.Time
	TotalCount int64
	ErrorCount int64
}

// HTTPStatsResult contains HTTP status code distribution.
type HTTPStatsResult struct {
	Total2xx int64
	Total3xx int64
	Total4xx int64
	Total5xx int64
	TopURIs  []*URICount
}

// URICount represents request count per URI.
type URICount struct {
	URI   string
	Count int64
}

// ContextFilter defines parameters for fetching logs surrounding a target log.
type ContextFilter struct {
	Target       *LogRecord // Already authorized by the caller, when available.
	TargetID     string     // Anchor log UUID
	ProjectID    string     // For access filtering
	AgentID      string     // Group by same agent
	Timestamp    time.Time  // Anchor timestamp
	Before       int        // Count before (max 50)
	After        int        // Count after (max 50)
	BeforeCursor string     // Optional: timestamp:id for pagination
	AfterCursor  string     // Optional: timestamp:id for pagination
}

// ContextResult contains logs surrounding a target log entry.
type ContextResult struct {
	Target        *LogRecord   // The anchor log
	Before        []*LogRecord // Logs before anchor (oldest first)
	After         []*LogRecord // Logs after anchor (oldest first)
	HasMoreBefore bool         // More logs available before
	HasMoreAfter  bool         // More logs available after
	BeforeCursor  string       // Cursor for next before query
	AfterCursor   string       // Cursor for next after query
}
