package parser

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/good-yellow-bee/blazelog/internal/models"
	"github.com/good-yellow-bee/blazelog/internal/privacy"
)

// maxJSONSize is the maximum size for JSON log lines (1MB).
const maxJSONSize = 1024 * 1024

// CustomParserConfig defines a custom log parser via YAML configuration.
type CustomParserConfig struct {
	// Name is the unique identifier for this parser.
	Name string `yaml:"name"`
	// Pattern is the regex pattern with named capture groups.
	Pattern string `yaml:"pattern,omitempty"`
	// JSONMode parses logs as JSON instead of regex.
	JSONMode bool `yaml:"json_mode,omitempty"`
	// StartPattern identifies the start of a new log entry (for multiline).
	StartPattern string `yaml:"start_pattern,omitempty"`
	// TimestampField is the name of the field/group containing the timestamp.
	TimestampField string `yaml:"timestamp_field,omitempty"`
	// TimestampFormat is the Go time format for parsing timestamps.
	TimestampFormat string `yaml:"timestamp_format,omitempty"`
	// LevelField is the name of the field/group containing the log level.
	LevelField string `yaml:"level_field,omitempty"`
	// MessageField is the name of the field/group containing the message.
	MessageField string `yaml:"message_field,omitempty"`
	// LevelMapping maps parsed level values to standard levels.
	LevelMapping map[string]string `yaml:"level_mapping,omitempty"`
	// DefaultLevel is used when level cannot be determined.
	DefaultLevel string `yaml:"default_level,omitempty"`
	// Labels are static labels added to all parsed entries.
	Labels map[string]string `yaml:"labels,omitempty"`
}

// CustomParser implements the Parser interface for user-defined log formats.
type CustomParser struct {
	*BaseParser
	config     *CustomParserConfig
	regex      *regexp.Regexp
	startRegex *regexp.Regexp
	groupNames map[string]int
	levels     map[string]models.LogLevel
}

// parseConfigLevel reads a level named in the configuration.
func parseConfigLevel(value string) (models.LogLevel, bool) {
	name := strings.ToLower(strings.TrimSpace(value))
	level := models.ParseLogLevel(name)
	return level, level != models.LevelUnknown || name == string(models.LevelUnknown)
}

// NewCustomParser creates a new custom parser from configuration.
func NewCustomParser(cfg *CustomParserConfig, opts *Options) (*CustomParser, error) {
	if cfg.Name == "" {
		return nil, fmt.Errorf("parser name is required")
	}

	if !cfg.JSONMode && cfg.Pattern == "" {
		return nil, fmt.Errorf("pattern is required for regex-based parser %q", cfg.Name)
	}

	// Levels are matched in capitals, so the configured keys must be too.
	levels := make(map[string]models.LogLevel, len(cfg.LevelMapping))
	for key, target := range cfg.LevelMapping {
		upper := strings.ToUpper(strings.TrimSpace(key))
		level, ok := parseConfigLevel(target)
		if !ok {
			return nil, fmt.Errorf("level_mapping of parser %q maps %q to unknown level %q, want debug, info, warning, error, fatal or unknown",
				cfg.Name, key, target)
		}
		if other, ok := levels[upper]; ok && other != level {
			return nil, fmt.Errorf("level_mapping of parser %q maps %q twice", cfg.Name, upper)
		}
		levels[upper] = level
	}

	if cfg.DefaultLevel == "" {
		cfg.DefaultLevel = "info"
	}
	level, ok := parseConfigLevel(cfg.DefaultLevel)
	if !ok {
		return nil, fmt.Errorf("default_level of parser %q is unknown level %q, want debug, info, warning, error, fatal or unknown",
			cfg.Name, cfg.DefaultLevel)
	}
	cfg.DefaultLevel = string(level)

	p := &CustomParser{
		levels:     levels,
		BaseParser: NewBaseParser(opts),
		config:     cfg,
		groupNames: make(map[string]int),
	}

	// Compile main pattern
	if cfg.Pattern != "" {
		regex, err := regexp.Compile(cfg.Pattern)
		if err != nil {
			return nil, fmt.Errorf("invalid pattern for parser %q: %w", cfg.Name, err)
		}
		p.regex = regex

		// Build group name index
		for i, name := range regex.SubexpNames() {
			if name != "" {
				p.groupNames[name] = i
			}
		}
	}

	// Compile start pattern for multiline
	if cfg.StartPattern != "" {
		startRegex, err := regexp.Compile(cfg.StartPattern)
		if err != nil {
			return nil, fmt.Errorf("invalid start_pattern for parser %q: %w", cfg.Name, err)
		}
		p.startRegex = startRegex
	}

	// Set defaults
	if cfg.TimestampField == "" {
		cfg.TimestampField = "timestamp"
	}
	if cfg.TimestampFormat == "" {
		cfg.TimestampFormat = time.RFC3339
	}

	return p, nil
}

func (p *CustomParser) withOptions(opts *Options) *CustomParser {
	c := *p
	c.BaseParser = NewBaseParser(opts)
	return &c
}

// Name returns the parser name.
func (p *CustomParser) Name() string {
	return p.config.Name
}

// Type returns the log type.
func (p *CustomParser) Type() models.LogType {
	return models.LogTypeCustom
}

// CanParse checks if the line matches this parser's pattern.
func (p *CustomParser) CanParse(line string) bool {
	if p.config.JSONMode {
		line = strings.TrimSpace(line)
		return len(line) > 0 && line[0] == '{'
	}
	if p.regex == nil {
		return false
	}
	return p.regex.MatchString(line)
}

// Parse parses a single log line.
func (p *CustomParser) Parse(line string) (*models.LogEntry, error) {
	return p.ParseWithContext(context.Background(), line)
}

// ParseWithContext parses a single log line with context.
func (p *CustomParser) ParseWithContext(_ context.Context, line string) (*models.LogEntry, error) {
	if p.config.JSONMode {
		return p.parseJSON(line)
	}
	return p.parseRegex(line)
}

// timestampError names the setting and nothing of the line, so that it can be logged.
func (p *CustomParser) timestampError() error {
	return fmt.Errorf("%w: parser %q: %w", ErrInvalidFormat, p.config.Name, ErrTimestamp)
}

// parseRegex parses a log line using the configured regex pattern.
func (p *CustomParser) parseRegex(line string) (*models.LogEntry, error) {
	if p.regex == nil {
		return nil, ErrInvalidFormat
	}

	matches := p.regex.FindStringSubmatch(line)
	if matches == nil {
		return nil, ErrInvalidFormat
	}

	entry := &models.LogEntry{
		Timestamp: time.Now(),
		Level:     models.LogLevel(p.config.DefaultLevel),
		Type:      models.LogTypeCustom,
		Fields:    make(map[string]interface{}),
		Labels:    make(map[string]string),
	}

	// Extract named groups into fields
	for name, idx := range p.groupNames {
		if idx < len(matches) && matches[idx] != "" {
			entry.Fields[name] = matches[idx]
		}
	}

	// Extract timestamp
	if tsField := p.config.TimestampField; tsField != "" {
		if idx, ok := p.groupNames[tsField]; ok && idx < len(matches) && matches[idx] != "" {
			ts, err := p.parseLocal(p.config.TimestampFormat, matches[idx])
			if err != nil {
				return nil, p.timestampError()
			}
			entry.Timestamp = ts
		}
	}

	// Extract level
	if levelField := p.config.LevelField; levelField != "" {
		if idx, ok := p.groupNames[levelField]; ok && idx < len(matches) {
			entry.Level = p.mapLevel(matches[idx])
		}
	}

	// Extract message
	if msgField := p.config.MessageField; msgField != "" {
		if idx, ok := p.groupNames[msgField]; ok && idx < len(matches) {
			entry.Message = matches[idx]
		}
	}

	// Apply static labels
	for k, v := range p.config.Labels {
		entry.Labels[k] = v
	}

	// Apply base parser options
	p.ApplyOptions(entry, line)

	return entry, nil
}

// parseJSON parses a JSON log line.
func (p *CustomParser) parseJSON(line string) (*models.LogEntry, error) {
	line = strings.TrimSpace(line)
	if line == "" || line[0] != '{' {
		return nil, ErrInvalidFormat
	}

	if len(line) > maxJSONSize {
		return nil, fmt.Errorf("%w: line exceeds max JSON size (%d bytes)", ErrInvalidFormat, maxJSONSize)
	}

	var data map[string]interface{}
	if err := json.Unmarshal([]byte(line), &data); err != nil {
		return nil, fmt.Errorf("%w: %s", ErrInvalidFormat, err.Error())
	}

	entry := &models.LogEntry{
		Timestamp: time.Now(),
		Level:     models.LogLevel(p.config.DefaultLevel),
		Type:      models.LogTypeCustom,
		Fields:    data,
		Labels:    make(map[string]string),
	}

	// Extract timestamp
	if tsField := p.config.TimestampField; tsField != "" {
		if ts, ok := data[tsField]; ok {
			switch v := ts.(type) {
			case string:
				if v != "" {
					parsed, err := p.parseLocal(p.config.TimestampFormat, v)
					if err != nil {
						return nil, p.timestampError()
					}
					entry.Timestamp = parsed
				}
			case float64:
				// Unix timestamp (seconds)
				entry.Timestamp = time.Unix(int64(v), 0)
			case nil: // no time, like an empty text
			default:
				return nil, ErrInvalidFormat
			}
		}
	}

	// Extract level
	if levelField := p.config.LevelField; levelField != "" {
		if level, ok := data[levelField].(string); ok {
			entry.Level = p.mapLevel(level)
		}
	}

	// Extract message
	if msgField := p.config.MessageField; msgField != "" {
		if msg, ok := data[msgField].(string); ok {
			entry.Message = msg
		}
	}

	// Apply static labels
	for k, v := range p.config.Labels {
		entry.Labels[k] = v
	}

	// Apply base parser options
	p.ApplyOptions(entry, line)

	return entry, nil
}

// reJSONSignIn finds the key with its value, a text or a numeric login.
var reJSONSignIn = regexp.MustCompile(`("remote_user"\s*:\s*)(?:"((?:[^"\\]|\\.)*)"|(-?\d[\d.eE+-]*))`)

// SignInMasker is a parser that knows where a line of the user's own format holds the sign-in name.
type SignInMasker interface {
	// MaskSignIn replaces it in the raw text, message and fields of the entry parsed from line.
	MaskSignIn(entry *models.LogEntry, line, with string)
}

func isSignIn(user string) bool { return user != "" && user != "-" && user != `""` }

// MaskSignIn replaces the text of the remote_user group or JSON key.
func (p *CustomParser) MaskSignIn(entry *models.LogEntry, line, with string) {
	if p.config.JSONMode {
		mask := func(text string) string {
			return reJSONSignIn.ReplaceAllStringFunc(text, func(pair string) string {
				m := reJSONSignIn.FindStringSubmatch(pair)
				if !isSignIn(m[2]) && m[3] == "" {
					return pair
				}
				return m[1] + `"` + with + `"`
			})
		}
		message := entry.Message
		entry.Raw, entry.Message = mask(entry.Raw), mask(entry.Message)
		// A message taken from a key has lost the name that would mask it.
		key := p.config.MessageField
		if value, ok := entry.Fields[key].(string); ok && value == message && isSignIn(value) {
			if key == "remote_user" {
				entry.Message = with
			} else if ph := placeholderOf(key); ph != "" {
				entry.Message = ph
			}
		}
		maskSignInKeys(entry.Fields, with)
		// The lines after the first of a JSON spread over several.
		if trace, ok := entry.Fields["stack_trace"].(string); ok {
			entry.Fields["stack_trace"] = mask(trace)
		}
		return
	}

	group, ok := p.groupNames["remote_user"]
	if !ok {
		return
	}
	first, _, _ := strings.Cut(line, "\n")
	loc := p.regex.FindStringSubmatchIndex(first)
	if len(loc) == 0 || loc[2*group] < 0 || !isSignIn(line[loc[2*group]:loc[2*group+1]]) {
		return
	}
	start, end := loc[2*group], loc[2*group+1]
	entry.Raw = entry.Raw[:start] + with + entry.Raw[end:]
	// The message of a rejected line is the whole first line.
	if entry.Message == first {
		entry.Message = first[:start] + with + first[end:]
	}
	// Other groups can hold the name or a part of it: a message around it, for example.
	for name, i := range p.groupNames {
		from, to := loc[2*i], loc[2*i+1]
		var masked string
		switch {
		case from < 0:
			continue
		case from <= start && end <= to:
			masked = line[from:start] + with + line[end:to]
		case start <= from && to <= end:
			masked = with
		default:
			continue
		}
		if entry.Fields[name] == line[from:to] {
			entry.Fields[name] = masked
		}
		if name == p.config.MessageField && entry.Message == line[from:to] {
			entry.Message = masked
		}
	}
}

// namedValue is the value of a group that is masked by its name.
type namedValue struct {
	text, with string
	// whether it stood apart from the letters and digits around it
	apartBefore, apartAfter bool
}

// NamedValues returns a function that hides, wherever they still stand in a text, the
// values line holds in groups named as secrets or customer data. It returns nil if
// there are none. It is for texts the other masking has seen: replacing a value first
// could take from a rule what it needs to see the rest of a secret.
func (p *CustomParser) NamedValues(line string) func(string) string {
	if p.regex == nil || p.config.JSONMode {
		return nil
	}
	first, _, _ := strings.Cut(line, "\n")
	loc := p.regex.FindStringSubmatchIndex(first)
	if len(loc) == 0 {
		return nil
	}
	var values []namedValue
	// Not groupNames, which keeps one of the groups that share a name.
	for i, name := range p.regex.SubexpNames() {
		from, to := loc[2*i], loc[2*i+1]
		ph := placeholderOf(name)
		if ph == "" || name == "remote_user" || from < 0 || !isSignIn(first[from:to]) {
			continue
		}
		values = append(values, namedValue{first[from:to], ph, !wordBefore(first, from), !wordAt(first, to)})
	}
	if len(values) == 0 {
		return nil
	}
	// The longer one first: it can hold the shorter.
	slices.SortFunc(values, func(a, b namedValue) int {
		return cmp.Or(len(b.text)-len(a.text), cmp.Compare(a.text, b.text), cmp.Compare(a.with, b.with))
	})
	return func(text string) string {
		for _, v := range values {
			text = v.hide(text)
		}
		return text
	}
}

func (v namedValue) hide(text string) string {
	var out strings.Builder
	done := 0
	for from := 0; ; {
		i := strings.Index(text[from:], v.text)
		if i < 0 {
			break
		}
		start, end := from+i, from+i+len(v.text)
		from = start + 1
		inPlaceholder := start > 0 && text[start-1] == '[' && end < len(text) && text[end] == ']'
		if start < done || inPlaceholder || v.apartBefore && wordBefore(text, start) || v.apartAfter && wordAt(text, end) {
			continue
		}
		out.WriteString(text[done:start])
		out.WriteString(v.with)
		done = end
	}
	out.WriteString(text[done:])
	return out.String()
}

func wordBefore(text string, i int) bool {
	r, _ := utf8.DecodeLastRuneInString(text[:i])
	return unicode.IsLetter(r) || unicode.IsDigit(r)
}

func wordAt(text string, i int) bool {
	r, _ := utf8.DecodeRuneInString(text[i:])
	return unicode.IsLetter(r) || unicode.IsDigit(r)
}

// placeholderOf returns what stands for the value of a group or key with this name, or "".
func placeholderOf(name string) string {
	if privacy.IsSecretKey(name) {
		return privacy.Secret
	}
	return privacy.PersonalPlaceholder(name)
}

// maskSignInKeys replaces the sign-in names a JSON line holds at any depth.
func maskSignInKeys(value any, with string) {
	switch v := value.(type) {
	case map[string]any:
		for key, item := range v {
			user, isText := item.(string)
			_, isNumber := item.(float64)
			if key == "remote_user" && (isNumber || isText && isSignIn(user)) {
				v[key] = with
			} else {
				maskSignInKeys(item, with)
			}
		}
	case []any:
		for _, item := range v {
			maskSignInKeys(item, with)
		}
	}
}

// mapLevel maps a parsed level string to a standard LogLevel.
func (p *CustomParser) mapLevel(level string) models.LogLevel {
	level = strings.ToUpper(strings.TrimSpace(level))

	// Check custom mapping first
	if mapped, ok := p.levels[level]; ok {
		return mapped
	}

	// Standard mappings
	switch level {
	case "DEBUG", "TRACE":
		return models.LevelDebug
	case "INFO", "NOTICE":
		return models.LevelInfo
	case "WARN", "WARNING":
		return models.LevelWarning
	case "ERROR", "ERR":
		return models.LevelError
	case "FATAL", "CRITICAL", "CRIT", "EMERGENCY", "EMERG", "ALERT":
		return models.LevelFatal
	default:
		return models.LogLevel(p.config.DefaultLevel)
	}
}

// IsStartOfEntry checks if a line starts a new log entry (for multiline parsing).
func (p *CustomParser) IsStartOfEntry(line string) bool {
	if p.startRegex != nil {
		return p.startRegex.MatchString(line)
	}
	// For JSON mode, each line starting with { is a new entry
	if p.config.JSONMode {
		return strings.HasPrefix(strings.TrimSpace(line), "{")
	}
	// For regex mode, if pattern matches it's a start
	if p.regex != nil {
		return p.regex.MatchString(line)
	}
	return true
}

// ParseMultiLine parses multiple lines as a single log entry.
func (p *CustomParser) ParseMultiLine(lines []string) (*models.LogEntry, error) {
	if len(lines) == 0 {
		return nil, ErrEmptyLine
	}

	// Parse the first line
	entry, err := p.Parse(lines[0])
	if err != nil {
		return nil, err
	}

	// Keep additional lines as stack trace
	if len(lines) > 1 {
		var stackTrace strings.Builder
		for i := 1; i < len(lines); i++ {
			if i > 1 {
				stackTrace.WriteString("\n")
			}
			stackTrace.WriteString(lines[i])
		}

		entry.Fields["stack_trace"] = stackTrace.String()
		entry.Fields["stack_frame_count"] = len(lines) - 1
		entry.Fields["multiline"] = true
	}

	return entry, nil
}
