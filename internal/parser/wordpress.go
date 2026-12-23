// Package parser provides log parsing functionality for various log formats.
package parser

import (
	"context"
	"strings"

	"github.com/good-yellow-bee/blazelog/internal/models"
)

// WordPressParser parses WordPress debug.log and PHP error logs.
// WordPress debug.log format: [DD-Mon-YYYY HH:MM:SS TZ] PHP Level: message
// Examples:
//
//	[15-Jan-2024 10:23:45 UTC] PHP Notice:  Undefined variable: foo
//	[15-Jan-2024 10:23:45 Europe/Warsaw] PHP Fatal error:  Uncaught Exception: ...
//	[15-Jan-2024 10:23:45 UTC] WordPress database error ...
type WordPressParser struct {
	*BaseParser
}

// NewWordPressParser creates a new WordPress log parser.
func NewWordPressParser(opts *Options) *WordPressParser {
	return &WordPressParser{BaseParser: NewBaseParser(opts)}
}

// Parse parses a single WordPress log line.
func (p *WordPressParser) Parse(line string) (*models.LogEntry, error) {
	return p.ParseWithContext(context.Background(), line)
}

// ParseWithContext parses a single WordPress log line with context support.
func (p *WordPressParser) ParseWithContext(ctx context.Context, line string) (*models.LogEntry, error) {
	if line == "" {
		return nil, ErrEmptyLine
	}

	matches := phpDateRegex.FindStringSubmatch(line)
	if matches == nil {
		return nil, ErrInvalidFormat
	}

	entry := models.NewLogEntry()
	entry.Type = models.LogTypeWordPress

	timestamp, err := p.parseZoned(phpTimeFormat, matches[1], matches[2])
	if err != nil {
		return nil, err
	}
	entry.Timestamp = timestamp
	if matches[2] != "" {
		entry.SetField("timezone", matches[2])
	}

	message := matches[3]
	entry.Message = message
	switch {
	case strings.HasPrefix(message, "PHP "):
		entry.SetField("source_type", "php")
		entry.Level, entry.Message = parsePHPLevel(message[4:])
		setPHPLocation(entry, []string{entry.Message})
	case strings.HasPrefix(message, "WordPress database error"):
		entry.SetField("source_type", "wordpress_database")
		entry.Level = models.LevelError
	case strings.HasPrefix(message, "WordPress "):
		entry.SetField("source_type", "wordpress")
		entry.Level = models.LevelInfo
	default:
		entry.SetField("source_type", "unknown")
	}

	p.ApplyOptions(entry, line)
	return entry, nil
}

// Name returns the parser name.
func (p *WordPressParser) Name() string {
	return "wordpress"
}

// Type returns the log type this parser handles.
func (p *WordPressParser) Type() models.LogType {
	return models.LogTypeWordPress
}

// CanParse returns true if the line looks like a WordPress debug.log line.
func (p *WordPressParser) CanParse(line string) bool {
	matches := phpDateRegex.FindStringSubmatch(line)
	if matches == nil {
		return false
	}
	return strings.HasPrefix(matches[3], "PHP ") || strings.HasPrefix(matches[3], "WordPress")
}

// IsStartOfEntry returns true if the line is the start of a new log entry.
// This is used for multiline parsing (e.g., stack traces).
func (p *WordPressParser) IsStartOfEntry(line string) bool {
	return phpStart.MatchString(line)
}

// ParseMultiLine parses multiple lines as a single log entry.
// This handles stack traces and other multiline content in WordPress logs.
func (p *WordPressParser) ParseMultiLine(lines []string) (*models.LogEntry, error) {
	if len(lines) == 0 {
		return nil, ErrEmptyLine
	}
	entry, err := p.Parse(lines[0])
	if err != nil {
		return nil, err
	}
	if len(lines) > 1 {
		p.addTrace(entry, lines)
		if _, found := entry.GetField("php_file"); !found {
			setPHPLocation(entry, lines)
		}
	}
	return entry, nil
}
