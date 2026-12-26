// Package parser provides log parsing functionality for various log formats.
package parser

import (
	"bufio"
	"context"
	"errors"
	"io"
	"slices"
	"strings"
	"time"

	"github.com/good-yellow-bee/blazelog/internal/models"
)

// Common errors returned by parsers.
var (
	ErrInvalidFormat = errors.New("invalid log format")
	// ErrTimestamp is for a line whose time a custom format cannot read.
	ErrTimestamp   = errors.New("the time of a line does not fit timestamp_format")
	ErrEmptyLine   = errors.New("empty line")
	ErrParseFailed = errors.New("failed to parse log line")
)

// Parser is the interface that all log parsers must implement.
type Parser interface {
	// Parse parses a single log line and returns a LogEntry.
	// Returns ErrInvalidFormat if the line doesn't match the expected format.
	Parse(line string) (*models.LogEntry, error)

	// ParseWithContext parses a single log line with context support.
	ParseWithContext(ctx context.Context, line string) (*models.LogEntry, error)

	// Name returns the name of the parser (e.g., "nginx", "apache").
	Name() string

	// Type returns the LogType this parser handles.
	Type() models.LogType

	// CanParse returns true if the parser can likely parse the given line.
	// This is used for auto-detection.
	CanParse(line string) bool
}

// MultiLineParser is an interface for parsers that handle multi-line log entries.
// Examples: stack traces, exception logs.
type MultiLineParser interface {
	Parser

	// IsStartOfEntry returns true if the line is the start of a new log entry.
	IsStartOfEntry(line string) bool

	// ParseMultiLine parses multiple lines as a single log entry.
	ParseMultiLine(lines []string) (*models.LogEntry, error)
}

// contextual is a MultiLineParser of a format in which the open entry decides, too.
type contextual interface {
	// startsAfter returns true if the line begins a new entry. first is the first line of the
	// open entry, starts what the line looks like by itself.
	startsAfter(first, line string, starts bool) bool
}

// StartsEntry returns true if the line begins a new entry after the open one, whose first line
// is given; "" means none is open.
func StartsEntry(p MultiLineParser, first, line string) bool {
	starts := p.IsStartOfEntry(line)
	if first == "" {
		return starts
	}
	if c, ok := p.(contextual); ok {
		return c.startsAfter(first, line, starts)
	}
	return starts
}

// StartsAfter is StartsEntry for the lines that follow one open entry: what depends on
// its first line alone is worked out once.
func StartsAfter(p MultiLineParser, first string) func(line string) bool {
	auto, ok := p.(*autoParser)
	if !ok {
		return func(line string) bool { return StartsEntry(p, first, line) }
	}
	after := auto.after(first)
	return func(line string) bool { return after(line, auto.IsStartOfEntry(line)) }
}

// StreamParser is an interface for parsers that can stream-parse from a reader.
type StreamParser interface {
	Parser

	// ParseStream reads from the reader and sends parsed entries to the channel.
	// The channel is closed when the reader is exhausted or an error occurs.
	ParseStream(ctx context.Context, r io.Reader, entries chan<- *models.LogEntry) error
}

// Options contains configuration options for parsers.
type Options struct {
	// TimeFormat specifies the expected timestamp format.
	TimeFormat string

	// Location is the zone of timestamps that do not name one; nil means UTC.
	Location *time.Location

	// IncludeRaw includes the original raw line in the LogEntry.
	IncludeRaw bool

	// Labels are default labels to add to all parsed entries.
	Labels map[string]string

	// Source is the source identifier for all parsed entries.
	Source string
}

// DefaultParserOptions returns default parser options.
func DefaultParserOptions() *Options {
	return &Options{
		IncludeRaw: true,
		Labels:     make(map[string]string),
	}
}

// BaseParser provides common functionality for parsers.
type BaseParser struct {
	options *Options
}

// NewBaseParser creates a new BaseParser with the given options.
func NewBaseParser(opts *Options) *BaseParser {
	if opts == nil {
		opts = DefaultParserOptions()
	}
	return &BaseParser{options: opts}
}

// Options returns the parser options.
func (p *BaseParser) Options() *Options {
	return p.options
}

// parseLocal parses a timestamp that does not name its zone.
func (p *BaseParser) parseLocal(layout, value string) (time.Time, error) {
	loc := p.options.Location
	if loc == nil {
		loc = time.UTC
	}
	t, err := time.ParseInLocation(layout, value, loc)
	if err != nil {
		return time.Time{}, ErrInvalidFormat
	}
	return t, nil
}

// ApplyOptions applies parser options to a log entry.
func (p *BaseParser) ApplyOptions(entry *models.LogEntry, raw string) {
	if p.options == nil {
		return
	}

	if p.options.IncludeRaw {
		entry.Raw = raw
	}

	if p.options.Source != "" {
		entry.Source = p.options.Source
	}

	for k, v := range p.options.Labels {
		entry.SetLabel(k, v)
	}
}

// addTrace keeps the lines after the first one as the stack trace of the entry.
func (p *BaseParser) addTrace(entry *models.LogEntry, lines []string) {
	setTrace(entry, lines[1:])
	if p.options.IncludeRaw {
		entry.Raw = strings.Join(lines, "\n")
	}
}

// setTrace stores the lines that follow the message.
func setTrace(entry *models.LogEntry, trace []string) {
	if len(trace) == 0 {
		return
	}
	entry.SetField("stack_trace", strings.Join(trace, "\n"))
	entry.SetField("multiline", true)
	frames := 0
	for _, line := range trace {
		if strings.HasPrefix(strings.TrimSpace(line), "#") {
			frames++
		}
	}
	if frames > 0 {
		entry.SetField("stack_frame_count", frames)
	}
}

// Scanner buffer sizes for handling large log lines.
const (
	scannerInitialBufSize = 64 * 1024   // 64KB initial buffer
	scannerMaxBufSize     = 1024 * 1024 // 1MB max line size
)

const maxFileLine = 16 << 20

// NewLineScanner reads a log file line by line, for the commands that read whole files.
func NewLineScanner(r io.Reader) *bufio.Scanner {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(nil, maxFileLine)
	return scanner
}

// ParseStreamDefault provides a default implementation of stream parsing.
func ParseStreamDefault(ctx context.Context, p Parser, r io.Reader, entries chan<- *models.LogEntry) error {
	defer close(entries)

	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, scannerInitialBufSize), scannerMaxBufSize)
	lineNum := int64(0)

	for scanner.Scan() {
		select {
		case <-ctx.Done():
			return ctx.Err()
		default:
		}

		lineNum++
		line := scanner.Text()

		if line == "" {
			continue
		}

		entry, err := p.ParseWithContext(ctx, line)
		if err != nil {
			if errors.Is(err, ErrInvalidFormat) || errors.Is(err, ErrEmptyLine) {
				continue
			}
			// Log error but continue processing
			continue
		}

		entry.LineNumber = lineNum

		select {
		case entries <- entry:
		case <-ctx.Done():
			return ctx.Err()
		}
	}

	return scanner.Err()
}

// Registry holds all registered parsers.
type Registry struct {
	parsers       []Parser          // in the order auto-detection tries them
	customParsers map[string]Parser // name -> parser for custom parsers
	customNames   []string          // in the order of registration
}

// NewRegistry creates a new parser registry.
func NewRegistry() *Registry {
	return &Registry{
		customParsers: make(map[string]Parser),
	}
}

// Register adds a parser to the registry.
func (r *Registry) Register(p Parser) {
	if p.Type() == models.LogTypeCustom {
		if _, exists := r.customParsers[p.Name()]; !exists {
			r.customNames = append(r.customNames, p.Name())
		}
		r.customParsers[p.Name()] = p
	} else {
		r.parsers = append(r.parsers, p)
	}
}

// Get returns the first registered parser of a type.
func (r *Registry) Get(t models.LogType) (Parser, bool) {
	for _, p := range r.parsers {
		if p.Type() == t {
			return p, true
		}
	}
	return nil, false
}

// GetByName returns a parser by name.
func (r *Registry) GetByName(name string) (Parser, bool) {
	// Check custom parsers first
	if p, ok := r.customParsers[name]; ok {
		return p, true
	}
	// Check built-in parsers
	for _, p := range r.parsers {
		if p.Name() == name {
			return p, true
		}
	}
	return nil, false
}

// AutoDetect tries to detect the appropriate parser for the given line.
func (r *Registry) AutoDetect(line string) (Parser, bool) {
	// Try built-in parsers first
	for _, p := range r.parsers {
		if p.CanParse(line) {
			return p, true
		}
	}
	// Then try custom parsers
	for _, name := range r.customNames {
		if p := r.customParsers[name]; p.CanParse(line) {
			return p, true
		}
	}
	return nil, false
}

// All returns all registered parsers.
func (r *Registry) All() []Parser {
	result := make([]Parser, 0, len(r.parsers)+len(r.customParsers))
	result = append(result, r.parsers...)
	for _, name := range r.customNames {
		result = append(result, r.customParsers[name])
	}
	return result
}

// Types returns all registered log types.
func (r *Registry) Types() []models.LogType {
	result := make([]models.LogType, 0, len(r.parsers))
	for _, p := range r.parsers {
		if !slices.Contains(result, p.Type()) {
			result = append(result, p.Type())
		}
	}
	return result
}

// DefaultRegistry is the global default parser registry.
var DefaultRegistry = NewRegistry()

// Register adds a parser to the default registry.
func Register(p Parser) {
	DefaultRegistry.Register(p)
}

// Get returns a parser from the default registry.
func Get(t models.LogType) (Parser, bool) {
	return DefaultRegistry.Get(t)
}

// AutoDetect tries to detect a parser from the default registry.
func AutoDetect(line string) (Parser, bool) {
	return DefaultRegistry.AutoDetect(line)
}
