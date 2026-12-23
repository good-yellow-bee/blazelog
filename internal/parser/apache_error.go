// Package parser provides log parsing functionality for various log formats.
package parser

import (
	"context"
	"encoding/hex"
	"regexp"
	"strconv"
	"strings"

	"github.com/good-yellow-bee/blazelog/internal/models"
)

// ApacheErrorParser parses Apache error logs.
// Supports the Apache 2.4 format, with and without a thread ID, and the Apache 2.2 format.
// The time is local and names no zone.
type ApacheErrorParser struct {
	*BaseParser
	regex24    *regexp.Regexp
	regex22    *regexp.Regexp
	startRegex *regexp.Regexp
}

// Apache error log timestamp format; 2.4 adds a fraction to the seconds.
const apacheErrorTimeFormat = "Mon Jan _2 15:04:05 2006"

// NewApacheErrorParser creates a new Apache error log parser.
func NewApacheErrorParser(opts *Options) *ApacheErrorParser {
	return &ApacheErrorParser{
		BaseParser: NewBaseParser(opts),
		// [timestamp] [module:level] [pid pid:tid tid] file.c(line): (code)reason: [client ip:port] message
		// Example: [Sat Oct 10 14:32:52.123456 2020] [core:error] [pid 12345:tid 123456789] [client 192.168.1.1:56789] AH00124: Request exceeded the limit
		regex24: regexp.MustCompile(`^\[([^\]]+)\] \[([^:\]]*):([^\]]+)\] \[pid (\d+)(?::tid (\d+))?\](?: (\S+\(\d+\):))?(?:(?: (\((?:EAI |OS )?\w+\)[^\[]*:))? \[client ([^\]]+)\])? (.+)$`),
		// [timestamp] [level] [client ip] message
		// Example: [Sat Oct 10 14:32:52 2020] [error] [client 192.168.1.1] File does not exist: /var/www/html/missing.html
		regex22:    regexp.MustCompile(`^\[([^\]]+)\] \[(\w+)\](?: \[client ([^\]]+)\])? (.+)$`),
		startRegex: regexp.MustCompile(`^\[[A-Z][a-z]{2} [A-Z][a-z]{2} [ \d]?\d \d{2}:\d{2}:\d{2}[^\]]*\] \[`),
	}
}

// Parse parses a single Apache error log line.
func (p *ApacheErrorParser) Parse(line string) (*models.LogEntry, error) {
	return p.ParseWithContext(context.Background(), line)
}

// ParseWithContext parses a single Apache error log line with context support.
func (p *ApacheErrorParser) ParseWithContext(ctx context.Context, line string) (*models.LogEntry, error) {
	if line == "" {
		return nil, ErrEmptyLine
	}

	entry := models.NewLogEntry()
	entry.Type = models.LogTypeApache

	var timestamp, level, client, message string
	hasPort := false // only 2.4 writes the port of the client
	if m := p.regex24.FindStringSubmatch(line); m != nil {
		timestamp, level, client, message = m[1], m[3], m[8], m[9]
		hasPort = true
		for _, prefix := range []string{m[7], m[6]} {
			if prefix != "" {
				message = prefix + " " + message
			}
		}
		entry.SetField("module", m[2])
		pid, _ := strconv.Atoi(m[4])
		entry.SetField("pid", pid)
		if m[5] != "" {
			tid, _ := strconv.Atoi(m[5])
			entry.SetField("tid", tid)
		}
	} else if m := p.regex22.FindStringSubmatch(line); m != nil {
		timestamp, level, client, message = m[1], m[2], m[3], m[4]
	} else {
		return nil, ErrInvalidFormat
	}

	var err error
	if entry.Timestamp, err = p.parseLocal(apacheErrorTimeFormat, timestamp); err != nil {
		return nil, err
	}
	level = strings.ToLower(level)
	entry.Level = apacheLevelToLogLevel(level)
	entry.SetField("apache_level", level)
	setApacheClient(entry, client, hasPort)

	// Apache writes an entry on one line, with codes for its line breaks.
	lines := strings.Split(strings.Trim(apacheText(message), "\n"), "\n")
	entry.Message = lines[0]
	setTrace(entry, lines[1:])

	p.ApplyOptions(entry, line)
	return entry, nil
}

// setApacheClient stores the client, which 2.4 writes with its port.
func setApacheClient(entry *models.LogEntry, client string, hasPort bool) {
	if client == "" {
		return
	}
	entry.SetField("client", client)
	ip := client
	if idx := strings.LastIndex(client, ":"); hasPort && idx != -1 {
		if port, err := strconv.Atoi(client[idx+1:]); err == nil {
			ip = client[:idx]
			entry.SetField("client_port", port)
		}
	}
	entry.SetField("client_ip", ip)
}

// apacheText puts back what Apache writes as codes: line breaks, tabs, quotes, backslashes
// and the bytes of letters outside ASCII. Codes of control characters stay as they are.
func apacheText(s string) string {
	if !strings.Contains(s, `\`) {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] != '\\' || i+1 == len(s) {
			b.WriteByte(s[i])
			continue
		}
		switch next := s[i+1]; next {
		case 'n':
			b.WriteByte('\n')
		case 't':
			b.WriteByte('\t')
		case '\\', '"':
			b.WriteByte(next)
		default:
			if next == 'x' && i+3 < len(s) {
				if code, err := hex.DecodeString(s[i+2 : i+4]); err == nil && code[0] >= 0x80 {
					b.WriteByte(code[0])
					i += 3
					continue
				}
			}
			b.WriteByte('\\')
			continue
		}
		i++
	}
	return strings.ToValidUTF8(b.String(), "\uFFFD")
}

// IsStartOfEntry returns true if the line is the start of a new log entry.
func (p *ApacheErrorParser) IsStartOfEntry(line string) bool {
	return p.startRegex.MatchString(line)
}

// ParseMultiLine parses an entry with real line breaks, which programs started by Apache write.
func (p *ApacheErrorParser) ParseMultiLine(lines []string) (*models.LogEntry, error) {
	if len(lines) == 0 {
		return nil, ErrEmptyLine
	}
	entry, err := p.Parse(lines[0])
	if err != nil {
		return nil, err
	}
	trace := entry.GetFieldString("stack_trace")
	p.addTrace(entry, lines)
	if trace != "" {
		setTrace(entry, append(strings.Split(trace, "\n"), lines[1:]...))
	}
	return entry, nil
}

// apacheLevelToLogLevel converts Apache log level to models.LogLevel.
func apacheLevelToLogLevel(level string) models.LogLevel {
	switch level {
	case "trace1", "trace2", "trace3", "trace4", "trace5", "trace6", "trace7", "trace8", "debug":
		return models.LevelDebug
	case "info", "notice":
		return models.LevelInfo
	case "warn":
		return models.LevelWarning
	case "error":
		return models.LevelError
	case "crit", "alert", "emerg":
		return models.LevelFatal
	default:
		return models.LevelUnknown
	}
}

// Name returns the parser name.
func (p *ApacheErrorParser) Name() string {
	return "apache-error"
}

// Type returns the log type this parser handles.
func (p *ApacheErrorParser) Type() models.LogType {
	return models.LogTypeApache
}

// CanParse returns true if the line looks like an Apache error log.
func (p *ApacheErrorParser) CanParse(line string) bool {
	return p.regex24.MatchString(line) || p.regex22.MatchString(line)
}
