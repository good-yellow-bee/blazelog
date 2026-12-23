// Package parser provides log parsing functionality for various log formats.
package parser

import (
	"context"
	"regexp"
	"strconv"
	"time"

	"github.com/good-yellow-bee/blazelog/internal/models"
)

// ApacheAccessParser parses Apache access logs: the common and combined formats, with
// "vhost:port" in front (vhost_combined) and with further values at the end.
type ApacheAccessParser struct {
	*BaseParser
	regex *regexp.Regexp
}

// NewApacheAccessParser creates a new Apache access log parser.
func NewApacheAccessParser(opts *Options) *ApacheAccessParser {
	return &ApacheAccessParser{
		BaseParser: NewBaseParser(opts),
		// %h %l %u %t "%r" %>s %b "%{Referer}i" "%{User-agent}i" ...
		// Example: 127.0.0.1 - frank [10/Oct/2000:13:55:36 -0700] "GET /apache_pb.gif HTTP/1.0" 200 2326 "http://www.example.com/" "Mozilla/5.0"
		regex: regexp.MustCompile(`^(?:((?:[^\s:]+|\[[^\s\]]+\]):\d+) )?(\S+) (\S+) (\S.*?) \[([^\]]+)\] ` + quoted + ` (\d{3}) (\d+|-)(?: ` + quoted + ` ` + quoted + `(?: .*)?)?$`),
	}
}

// Parse parses a single Apache access log line.
func (p *ApacheAccessParser) Parse(line string) (*models.LogEntry, error) {
	return p.ParseWithContext(context.Background(), line)
}

// ParseWithContext parses a single Apache access log line with context support.
func (p *ApacheAccessParser) ParseWithContext(ctx context.Context, line string) (*models.LogEntry, error) {
	if line == "" {
		return nil, ErrEmptyLine
	}
	m := p.regex.FindStringSubmatch(line)
	if m == nil {
		return nil, ErrInvalidFormat
	}

	entry := models.NewLogEntry()
	entry.Type = models.LogTypeApache
	timestamp, err := time.Parse(accessTimeFormat, m[5])
	if err != nil {
		return nil, ErrInvalidFormat
	}
	entry.Timestamp = timestamp
	if err := setRequest(entry, apacheText(m[6]), m[7]); err != nil {
		return nil, err
	}
	bytesSent := 0 // "-" means no content
	if m[8] != "-" {
		if bytesSent, err = strconv.Atoi(m[8]); err != nil {
			return nil, ErrInvalidFormat
		}
	}
	entry.SetField("bytes_sent", bytesSent)
	entry.SetField("remote_host", m[2])
	setText(entry, "vhost", m[1])
	setText(entry, "ident", m[3])
	setText(entry, "remote_user", m[4])
	setText(entry, "http_referer", apacheText(m[9]))
	setText(entry, "http_user_agent", apacheText(m[10]))

	p.ApplyOptions(entry, line)
	return entry, nil
}

// Name returns the parser name.
func (p *ApacheAccessParser) Name() string {
	return "apache-access"
}

// Type returns the log type this parser handles.
func (p *ApacheAccessParser) Type() models.LogType {
	return models.LogTypeApache
}

// CanParse returns true if the line looks like an Apache access log.
func (p *ApacheAccessParser) CanParse(line string) bool {
	return p.regex.MatchString(line)
}
