// Package parser provides log parsing functionality for various log formats.
package parser

import (
	"context"
	"net/netip"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/good-yellow-bee/blazelog/internal/models"
)

// NginxAccessParser parses Nginx access logs: the common, combined and packaged "main"
// formats, and combined with further values at the end.
type NginxAccessParser struct {
	*BaseParser
	regex      *regexp.Regexp
	extraRegex *regexp.Regexp
}

// NewNginxAccessParser creates a new Nginx access log parser.
func NewNginxAccessParser(opts *Options) *NginxAccessParser {
	return &NginxAccessParser{
		BaseParser: NewBaseParser(opts),
		// The size may be "-": Apache writes the same format and auto-detection tries nginx first.
		// $remote_addr - $remote_user [$time_local] "$request" $status $body_bytes_sent "$http_referer" "$http_user_agent" ...
		regex: regexp.MustCompile(`^(\S+) - (\S.*?) \[([^\]]+)\] ` + quoted + ` (\d{3}) (\d+|-)(?: ` + quoted + ` ` + quoted + `( .*)?)?$`),
		// "main" ends with "$http_x_forwarded_for", timed formats with $request_time
		extraRegex: regexp.MustCompile(`^(?: ` + quoted + `)?(?: (\d+\.\d+))?$`),
	}
}

// Parse parses a single Nginx access log line.
func (p *NginxAccessParser) Parse(line string) (*models.LogEntry, error) {
	return p.ParseWithContext(context.Background(), line)
}

// ParseWithContext parses a single Nginx access log line with context support.
func (p *NginxAccessParser) ParseWithContext(ctx context.Context, line string) (*models.LogEntry, error) {
	if line == "" {
		return nil, ErrEmptyLine
	}
	m := p.regex.FindStringSubmatch(line)
	if m == nil {
		return nil, ErrInvalidFormat
	}

	entry := models.NewLogEntry()
	entry.Type = models.LogTypeNginx
	timestamp, err := time.Parse(accessTimeFormat, m[3])
	if err != nil {
		return nil, ErrInvalidFormat
	}
	entry.Timestamp = timestamp
	if err := setRequest(entry, m[4], m[5]); err != nil {
		return nil, err
	}
	bodyBytes := 0
	if m[6] != "-" {
		if bodyBytes, err = strconv.Atoi(m[6]); err != nil {
			return nil, ErrInvalidFormat
		}
	}
	entry.SetField("body_bytes_sent", bodyBytes)
	entry.SetField("remote_addr", m[1])
	setText(entry, "remote_user", m[2])
	setText(entry, "http_referer", m[7])
	setText(entry, "http_user_agent", m[8])
	if extra := p.extraRegex.FindStringSubmatch(m[9]); extra != nil {
		// Another format may keep something else in this place. Clients can put any text in front.
		if slices.ContainsFunc(strings.Split(extra[1], ","), isAddress) {
			entry.SetField("http_x_forwarded_for", extra[1])
		}
		if seconds, err := strconv.ParseFloat(extra[2], 64); err == nil {
			entry.SetField("request_time", seconds)
		}
	}

	p.ApplyOptions(entry, line)
	return entry, nil
}

// isAddress returns true for an IP address, with or without a port.
func isAddress(text string) bool {
	text = strings.TrimSpace(text)
	_, addrErr := netip.ParseAddr(text)
	_, portErr := netip.ParseAddrPort(text)
	return addrErr == nil || portErr == nil
}

// setText stores a value of an access log unless it is absent, which is written as "-".
func setText(entry *models.LogEntry, field, value string) {
	if value != "" && value != "-" {
		entry.SetField(field, value)
	}
}

// Name returns the parser name.
func (p *NginxAccessParser) Name() string {
	return "nginx-access"
}

// Type returns the log type this parser handles.
func (p *NginxAccessParser) Type() models.LogType {
	return models.LogTypeNginx
}

// CanParse returns true if the line looks like a Nginx access log.
func (p *NginxAccessParser) CanParse(line string) bool {
	return p.regex.MatchString(line)
}
