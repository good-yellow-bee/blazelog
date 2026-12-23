// Package server provides the BlazeLog server implementation.
package server

import (
	"fmt"
	"log"
	"strings"
	"time"
	"unicode/utf8"

	blazelogv1 "github.com/good-yellow-bee/blazelog/internal/proto/blazelog/v1"
	"github.com/google/uuid"
)

// ANSI color codes for log levels.
const (
	colorReset  = "\033[0m"
	colorRed    = "\033[31m"
	colorYellow = "\033[33m"
	colorBlue   = "\033[34m"
	colorGray   = "\033[90m"
)

// Size limits for LogEntry fields.
const (
	maxMessageLen  = 65536  // 64KB
	maxRawLen      = 131072 // 128KB
	maxSourceLen   = 512
	maxFilePathLen = 1024
)

// Processor handles log processing and output.
type Processor struct {
	verbose   bool
	logBuffer LogBuffer // nil if ClickHouse disabled
}

// NewProcessor creates a new log processor.
func NewProcessor(verbose bool, logBuffer LogBuffer) *Processor {
	return &Processor{
		verbose:   verbose,
		logBuffer: logBuffer,
	}
}

// ProcessBatch processes a batch of log entries.
//
// Project validation: The processor does not validate that batch.ProjectId exists
// in the projects table. This is intentional - logs can be received before project
// configuration, and validation would require a database lookup per batch. Invalid
// project IDs will simply result in logs that are orphaned until the project is
// created, or filtered out by project-scoped queries.
//
// The channel gets one result: nil once the entries are stored (at once without a
// log buffer), or why they are not.
func (p *Processor) ProcessBatch(batch *blazelogv1.LogBatch) <-chan error {
	// Console output
	for _, entry := range batch.Entries {
		output := p.formatEntry(entry, batch.AgentId)
		log.Print(output)
	}

	if p.logBuffer == nil {
		done := make(chan error, 1)
		done <- nil
		return done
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
	return s[:maxLen]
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

// recordID returns the ID the agent gave the entry, or "" for an agent that gives none.
func recordID(entry *blazelogv1.LogEntry) string {
	if entry.Id == "" {
		return ""
	}
	id, err := uuid.Parse(entry.Id)
	if err != nil {
		id = uuid.NewSHA1(uuid.Nil, []byte(entry.Id))
	}
	return id.String()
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
			ID:         recordID(entry),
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

// formatEntry formats a log entry for console output.
func (p *Processor) formatEntry(entry *blazelogv1.LogEntry, agentID string) string {
	// Format timestamp
	var timestamp string
	if entry.Timestamp != nil {
		timestamp = entry.Timestamp.AsTime().Format(time.DateTime)
	} else {
		timestamp = time.Now().Format(time.DateTime)
	}

	// Format level with color
	level := p.formatLevel(entry.Level)

	// Format source (truncate if too long)
	source := entry.Source
	if len(source) > 15 {
		source = source[:15]
	}

	// Format agent ID (use short form)
	agent := agentID
	if len(agent) > 8 {
		agent = agent[:8]
	}

	// Build output string
	var sb strings.Builder
	sb.WriteString(timestamp)
	sb.WriteString(" ")
	sb.WriteString(level)
	sb.WriteString(" ")
	sb.WriteString(fmt.Sprintf("%-8s", agent))
	sb.WriteString(" ")
	sb.WriteString(fmt.Sprintf("%-15s", source))
	sb.WriteString(" ")
	sb.WriteString(entry.Message)

	return sb.String()
}

// formatLevel formats the log level with ANSI colors.
func (p *Processor) formatLevel(level blazelogv1.LogLevel) string {
	switch level {
	case blazelogv1.LogLevel_LOG_LEVEL_DEBUG:
		return colorGray + "[DEBUG]" + colorReset
	case blazelogv1.LogLevel_LOG_LEVEL_INFO:
		return colorBlue + "[INFO] " + colorReset
	case blazelogv1.LogLevel_LOG_LEVEL_WARNING:
		return colorYellow + "[WARN] " + colorReset
	case blazelogv1.LogLevel_LOG_LEVEL_ERROR:
		return colorRed + "[ERROR]" + colorReset
	case blazelogv1.LogLevel_LOG_LEVEL_FATAL:
		return colorRed + "[FATAL]" + colorReset
	default:
		return "[UNKN] "
	}
}
