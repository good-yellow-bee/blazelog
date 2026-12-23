package parser

import (
	"context"
	"regexp"
	"strconv"

	"github.com/good-yellow-bee/blazelog/internal/models"
)

// webParser reads the access and the error log of a web server, whichever a line belongs to.
type webParser struct {
	name   string
	access Parser
	errors MultiLineParser
}

// NewNginxParser creates a parser for nginx access and error logs.
func NewNginxParser(opts *Options) Parser {
	return &webParser{name: "nginx", access: NewNginxAccessParser(opts), errors: NewNginxErrorParser(opts)}
}

// NewApacheParser creates a parser for Apache access and error logs.
func NewApacheParser(opts *Options) Parser {
	return &webParser{name: "apache", access: NewApacheAccessParser(opts), errors: NewApacheErrorParser(opts)}
}

// Parse parses a single line.
func (p *webParser) Parse(line string) (*models.LogEntry, error) {
	return p.ParseWithContext(context.Background(), line)
}

// ParseWithContext parses a single line with context support.
func (p *webParser) ParseWithContext(ctx context.Context, line string) (*models.LogEntry, error) {
	if entry, err := p.access.ParseWithContext(ctx, line); err == nil {
		return entry, nil
	}
	return p.errors.ParseWithContext(ctx, line)
}

// Name returns the parser name.
func (p *webParser) Name() string { return p.name }

// Type returns the log type this parser handles.
func (p *webParser) Type() models.LogType { return p.access.Type() }

// CanParse returns true if the line belongs to either log.
func (p *webParser) CanParse(line string) bool {
	return p.access.CanParse(line) || p.errors.CanParse(line)
}

// accessStart matches an access log line of any format that has the usual time.
var accessStart = regexp.MustCompile(`^\S+ .*\[\d{2}/[A-Z][a-z]{2}/\d{4}:\d{2}:\d{2}:\d{2} `)

// IsStartOfEntry returns true if the line begins a new entry.
func (p *webParser) IsStartOfEntry(line string) bool {
	return p.errors.IsStartOfEntry(line) || accessStart.MatchString(line)
}

// startsAfter keeps lines apart that follow an access log line: only errors have further lines.
func (p *webParser) startsAfter(first, _ string, starts bool) bool {
	return starts || !p.errors.IsStartOfEntry(first)
}

// ParseMultiLine parses the lines of one entry.
func (p *webParser) ParseMultiLine(lines []string) (*models.LogEntry, error) {
	if len(lines) == 0 {
		return nil, ErrEmptyLine
	}
	if len(lines) == 1 {
		return p.Parse(lines[0])
	}
	return p.errors.ParseMultiLine(lines)
}

const accessTimeFormat = "02/Jan/2006:15:04:05 -0700"

// quoted is a quoted value of an access log; a quote inside it has a backslash.
const quoted = `"((?:[^"\\]|\\.)*)"`

var requestRegex = regexp.MustCompile(`^(\S+) (.+) (HTTP/\S+)$`)

// setRequest stores the request line and the status, and builds the message from them.
func setRequest(entry *models.LogEntry, request, statusText string) error {
	status, err := strconv.Atoi(statusText)
	if err != nil {
		return ErrInvalidFormat
	}
	if parts := requestRegex.FindStringSubmatch(request); parts != nil {
		entry.SetField("method", parts[1])
		entry.SetField("request_uri", parts[2])
		entry.SetField("protocol", parts[3])
		entry.Message = parts[1] + " " + parts[2] + " " + statusText
	} else {
		if request == "" {
			request = "-"
		}
		entry.SetField("request", request)
		entry.Message = request + " " + statusText
	}
	entry.SetField("status", status)
	entry.Level = statusToLevel(status)
	return nil
}

// statusToLevel converts HTTP status code to log level.
func statusToLevel(status int) models.LogLevel {
	switch {
	case status >= 500:
		return models.LevelError
	case status >= 400:
		return models.LevelWarning
	default:
		return models.LevelInfo
	}
}
