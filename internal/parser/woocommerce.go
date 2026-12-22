package parser

import (
	"context"
	"encoding/json"
	"regexp"
	"strings"
	"time"

	"github.com/good-yellow-bee/blazelog/internal/models"
)

// wooParser parses WooCommerce's own logs, wp-content/uploads/wc-logs/<source>-<date>-<hash>.log.
// Format: 2026-12-22T19:53:38+00:00 LEVEL message CONTEXT: {json}
type wooParser struct {
	*BaseParser
}

var wooRegex = regexp.MustCompile(`^(\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:[+-]\d{2}:\d{2}|Z)) (EMERGENCY|ALERT|CRITICAL|ERROR|WARNING|NOTICE|INFO|DEBUG) (.*)$`)

// NewWooCommerceParser creates a parser for WooCommerce logs.
func NewWooCommerceParser(opts *Options) Parser {
	return &wooParser{BaseParser: NewBaseParser(opts)}
}

// Parse parses a single line.
func (p *wooParser) Parse(line string) (*models.LogEntry, error) {
	return p.ParseWithContext(context.Background(), line)
}

// ParseWithContext parses a single line with context support.
func (p *wooParser) ParseWithContext(_ context.Context, line string) (*models.LogEntry, error) {
	return p.ParseMultiLine([]string{line})
}

// ParseMultiLine parses the lines of one entry.
func (p *wooParser) ParseMultiLine(lines []string) (*models.LogEntry, error) {
	if len(lines) == 0 || lines[0] == "" {
		return nil, ErrEmptyLine
	}
	m := wooRegex.FindStringSubmatch(lines[0])
	if m == nil {
		return nil, ErrInvalidFormat
	}
	timestamp, err := time.Parse(time.RFC3339, m[1])
	if err != nil {
		return nil, ErrInvalidFormat
	}

	entry := models.NewLogEntry()
	entry.Type = models.LogTypeWooCommerce
	entry.Timestamp = timestamp
	entry.Level = psrLevel(m[2])
	entry.SetField("woocommerce_level", m[2])

	text, contextText := splitWooText(strings.Join(append([]string{m[3]}, lines[1:]...), "\n"))
	message := strings.Split(text, "\n")
	entry.Message = message[0]
	setTrace(entry, message[1:])
	setPHPLocation(entry, message)
	if contextText != "" {
		addWooContext(entry, contextText)
	}

	p.ApplyOptions(entry, strings.Join(lines, "\n"))
	return entry, nil
}

// splitWooText splits "message CONTEXT: {json}". The same word may be part of the message.
func splitWooText(text string) (message, contextText string) {
	const mark = " CONTEXT: "
	broken := -1
	for at := strings.Index(text, mark); at >= 0; {
		rest := text[at+len(mark):]
		if strings.HasPrefix(rest, "{") {
			if json.Valid([]byte(rest)) {
				return text[:at], rest
			}
			if broken < 0 {
				broken = at
			}
		}
		next := strings.Index(rest, mark)
		if next < 0 {
			break
		}
		at += len(mark) + next
	}
	if broken >= 0 {
		return text[:broken], text[broken+len(mark):]
	}
	return text, ""
}

func addWooContext(entry *models.LogEntry, text string) {
	var details map[string]interface{}
	if json.Unmarshal([]byte(text), &details) != nil {
		// The agent cuts very long entries, which breaks their JSON.
		entry.SetField("context_text", text)
		return
	}
	entry.SetField("context", details)
	if _, exists := entry.GetField("stack_trace"); exists {
		return
	}
	var frames []string
	if backtrace, ok := details["backtrace"].([]interface{}); ok {
		for _, frame := range backtrace {
			if s, ok := frame.(string); ok && s != "" { // WooCommerce 8 begins with an empty one
				frames = append(frames, s)
			}
		}
	}
	setTrace(entry, frames)
}

// Name returns the parser name.
func (p *wooParser) Name() string { return "woocommerce" }

// Type returns the log type this parser handles.
func (p *wooParser) Type() models.LogType { return models.LogTypeWooCommerce }

// CanParse returns true if the line looks like a WooCommerce log.
func (p *wooParser) CanParse(line string) bool { return wooRegex.MatchString(line) }

// IsStartOfEntry returns true if the line is the start of a new log entry.
func (p *wooParser) IsStartOfEntry(line string) bool { return wooRegex.MatchString(line) }
