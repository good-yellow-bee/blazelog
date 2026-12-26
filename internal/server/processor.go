// Package server provides the BlazeLog server implementation.
package server

import (
	"errors"
	"log"
	"strings"
	"time"
	"unicode/utf8"

	blazelogv1 "github.com/good-yellow-bee/blazelog/internal/proto/blazelog/v1"
	"github.com/google/uuid"
	"golang.org/x/time/rate"
)

// Size limits for LogEntry fields.
const (
	maxMessageLen  = 65536  // 64KB
	maxRawLen      = 131072 // 128KB
	maxSourceLen   = 512
	maxFilePathLen = 1024
)

// errStorageOff is what agents are told while the server has no log storage.
var errStorageOff = errors.New("log storage is off on the server (clickhouse.enabled is false)")

const storageOffNote = "log storage is off (clickhouse.enabled is false): no entries are stored, agents keep them and send them again"

// Processor handles log processing and output.
type Processor struct {
	verbose   bool
	logBuffer LogBuffer      // nil if ClickHouse disabled
	offNote   rate.Sometimes // repeats that nothing is stored
}

// NewProcessor creates a new log processor.
func NewProcessor(verbose bool, logBuffer LogBuffer) *Processor {
	return &Processor{
		verbose:   verbose,
		logBuffer: logBuffer,
		offNote:   rate.Sometimes{Interval: 10 * time.Minute},
	}
}

// ProcessBatch processes a batch of log entries.
//
// The batch carries the ID and project that Handler.admit gave it.
//
// The channel gets one result: nil once the entries are stored, or why they are
// not. Without a log buffer they never are.
func (p *Processor) ProcessBatch(batch *blazelogv1.LogBatch) <-chan error {
	if p.logBuffer == nil {
		p.offNote.Do(func() { log.Printf("WARNING: %s", storageOffNote) })
		return failed(errStorageOff)
	}
	return p.logBuffer.AddBatch(p.convertToRecords(batch))
}

// truncateString cuts a string to at most maxLen bytes, at a character boundary.
func truncateString(s string, maxLen int) string {
	if len(s) <= maxLen {
		return s
	}
	for maxLen > 0 && !utf8.RuneStart(s[maxLen]) {
		maxLen--
	}
	return strings.Clone(s[:maxLen])
}

// The years a stored timestamp may have.
const (
	minYear = 1970
	maxYear = 2105
)

// recordTime returns the entry's time. A time the database cannot hold is stored
// as the earliest one, so that a repeated entry gets the same.
func recordTime(entry *blazelogv1.LogEntry) time.Time {
	if entry.Timestamp == nil {
		return time.Now()
	}
	ts := entry.Timestamp.AsTime()
	if ts.Year() < minYear || ts.Year() > maxYear {
		log.Printf("warning: entry with the time %s is stored as %d", ts.Format(time.RFC3339), minYear)
		return time.Unix(0, 0).UTC()
	}
	return ts
}

// storedIDNamespace must never change: an entry sent again must get the same ID.
var storedIDNamespace = uuid.MustParse("5b0c1f0e-6a55-4c0b-9b7e-0d1f3c4a8e27")

// storedID returns the ID an entry is stored under, or "" for an agent that gives none.
// It is made from the registered agent, the project and the ID the agent gave the entry:
// no agent can use an ID of another one's entries, and none is in two projects.
func storedID(agentID, projectID, entryID string) string {
	if entryID == "" {
		return ""
	}
	return uuid.NewSHA1(storedIDNamespace, []byte(agentID+"\x00"+projectID+"\x00"+entryID)).String()
}

// convertToRecords converts a proto batch to storage records.
func (p *Processor) convertToRecords(batch *blazelogv1.LogBatch) []*LogRecord {
	records := make([]*LogRecord, 0, len(batch.Entries))
	for _, entry := range batch.Entries {
		// Truncate fields to prevent oversized data
		message := truncateString(entry.Message, maxMessageLen)
		raw := truncateString(entry.Raw, maxRawLen)
		source := truncateString(entry.Source, maxSourceLen)
		filePath := truncateString(entry.FilePath, maxFilePathLen)

		record := &LogRecord{
			ID:         storedID(batch.AgentId, batch.ProjectId, entry.Id),
			ProjectID:  batch.ProjectId,
			Timestamp:  recordTime(entry),
			Level:      levelToString(entry.Level),
			Message:    message,
			Source:     source,
			Type:       typeToString(entry.Type),
			Raw:        raw,
			AgentID:    batch.AgentId,
			FilePath:   filePath,
			LineNumber: entry.LineNumber,
			Labels:     entry.Labels,
		}

		// Convert protobuf struct to map
		if entry.Fields != nil {
			record.Fields = entry.Fields.AsMap()
			// Extract denormalized fields for fast filtering
			if status, ok := record.Fields["status"].(float64); ok {
				record.HTTPStatus = int(status)
			}
			if method, ok := record.Fields["method"].(string); ok {
				record.HTTPMethod = method
			}
			if uri, ok := record.Fields["request_uri"].(string); ok {
				record.URI = uri
			}
		}

		records = append(records, record)
	}
	return records
}

// levelToString converts proto LogLevel to string.
func levelToString(level blazelogv1.LogLevel) string {
	switch level {
	case blazelogv1.LogLevel_LOG_LEVEL_DEBUG:
		return "debug"
	case blazelogv1.LogLevel_LOG_LEVEL_INFO:
		return "info"
	case blazelogv1.LogLevel_LOG_LEVEL_WARNING:
		return "warning"
	case blazelogv1.LogLevel_LOG_LEVEL_ERROR:
		return "error"
	case blazelogv1.LogLevel_LOG_LEVEL_FATAL:
		return "fatal"
	default:
		return "unknown"
	}
}

// typeToString converts proto LogType to string.
func typeToString(logType blazelogv1.LogType) string {
	switch logType {
	case blazelogv1.LogType_LOG_TYPE_NGINX:
		return "nginx"
	case blazelogv1.LogType_LOG_TYPE_APACHE:
		return "apache"
	case blazelogv1.LogType_LOG_TYPE_MAGENTO:
		return "magento"
	case blazelogv1.LogType_LOG_TYPE_PRESTASHOP:
		return "prestashop"
	case blazelogv1.LogType_LOG_TYPE_WORDPRESS:
		return "wordpress"
	case blazelogv1.LogType_LOG_TYPE_SHOPWARE:
		return "shopware"
	case blazelogv1.LogType_LOG_TYPE_PHP:
		return "php"
	case blazelogv1.LogType_LOG_TYPE_WOOCOMMERCE:
		return "woocommerce"
	default:
		return "unknown"
	}
}
