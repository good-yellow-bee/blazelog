package parser

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/good-yellow-bee/blazelog/internal/models"
)

// monologMaxJSONSize is the maximum size for JSON context/extra in log lines (1MB).
const monologMaxJSONSize = 1024 * 1024

const monologTimeFormat = "2006-01-02T15:04:05"

var (
	// [2024-01-24 10:00:00] channel.LEVEL: message {context} [extra], Monolog 1
	// [2024-01-24T10:00:00.000000+00:00] channel.LEVEL: ..., Monolog 2 and 3
	monologRegex = regexp.MustCompile(`^\[(\d{4}-\d{2}-\d{2}[T ]\d{2}:\d{2}:\d{2}(?:\.\d+)?(?:[+-]\d{2}:\d{2}|Z)?)\] ([\w.-]+)\.(\w+): (.*)$`)
	monologStart = regexp.MustCompile(`^(?:\[\d{4}-\d{2}-\d{2}[T ]\d{2}:\d{2}:\d{2}|\{"message":".*"(?:context|level_name)":)`)
)

// monologParser reads logs written by the Monolog library, as text or as JSON lines.
type monologParser struct {
	*BaseParser
	name    string
	logType models.LogType
	// utc is set for a program that writes UTC without saying so.
	utc bool
	// whole reads the context of an entry with line breaks from all its lines, and the class,
	// file and line of its exception.
	whole bool
	// addContext stores what a platform keeps in the context.
	addContext func(entry *models.LogEntry, context map[string]interface{})
}

// monologRecord is one record, however it was written.
type monologRecord struct {
	Message  string          `json:"message"`
	Channel  string          `json:"channel"`
	Level    string          `json:"level_name"`
	Datetime json.RawMessage `json:"datetime"`
	Context  interface{}     `json:"context"`
	Extra    interface{}     `json:"extra"`
}

// Parse parses a single line.
func (p *monologParser) Parse(line string) (*models.LogEntry, error) {
	return p.ParseWithContext(context.Background(), line)
}

// ParseWithContext parses a single line with context support.
func (p *monologParser) ParseWithContext(ctx context.Context, line string) (*models.LogEntry, error) {
	if line == "" {
		return nil, ErrEmptyLine
	}
	entry, err := p.parse([]string{line})
	if err != nil {
		return nil, err
	}
	p.ApplyOptions(entry, line)
	return entry, nil
}

// ParseMultiLine parses the lines of one entry.
func (p *monologParser) ParseMultiLine(lines []string) (*models.LogEntry, error) {
	if len(lines) == 0 {
		return nil, ErrEmptyLine
	}
	if p.whole {
		entry, err := p.parse(lines)
		if err != nil {
			return nil, err
		}
		p.ApplyOptions(entry, strings.Join(lines, "\n"))
		return entry, nil
	}
	entry, err := p.Parse(lines[0])
	if err != nil {
		return nil, err
	}
	if len(lines) > 1 {
		p.addTrace(entry, lines)
	}
	return entry, nil
}

func (p *monologParser) parse(lines []string) (*models.LogEntry, error) {
	var record monologRecord
	var stray []string // lines after a JSON line
	var timestamp time.Time
	var err error
	if strings.HasPrefix(lines[0], "{") {
		if json.Unmarshal([]byte(lines[0]), &record) != nil || record.Level == "" {
			return nil, ErrInvalidFormat
		}
		timestamp, err = p.jsonTime(record.Datetime)
		stray = lines[1:]
	} else {
		m := monologRegex.FindStringSubmatch(lines[0])
		if m == nil {
			return nil, ErrInvalidFormat
		}
		record.Channel, record.Level = m[2], m[3]
		text := strings.Join(append([]string{m[4]}, lines[1:]...), "\n")
		if p.whole {
			record.Message, record.Context, record.Extra = splitMonologText(text)
		} else {
			context, extra := map[string]interface{}(nil), []interface{}(nil)
			record.Message, context, extra = parseMessageAndContext(text)
			record.Context, record.Extra = context, extra
		}
		timestamp, err = p.parseTime(m[1])
	}
	if err != nil {
		return nil, err
	}

	entry := models.NewLogEntry()
	entry.Type = p.logType
	entry.Timestamp = timestamp
	level := strings.ToUpper(record.Level)
	entry.Level = psrLevel(level)
	entry.SetField("channel", record.Channel)
	entry.SetField(p.name+"_level", level)

	message := strings.Split(strings.TrimSpace(record.Message), "\n")
	entry.Message = message[0]
	setTrace(entry, append(message[1:], stray...))
	if notEmpty(record.Extra) {
		entry.SetField("extra", record.Extra)
	}
	if notEmpty(record.Context) {
		entry.SetField("context", record.Context)
	}
	if context, ok := record.Context.(map[string]interface{}); ok && len(context) > 0 {
		if p.addContext != nil {
			p.addContext(entry, context)
		}
		if p.whole {
			setOrigin(entry, context["exception"])
		}
	}
	return entry, nil
}

// parseTime reads a time with or without a zone.
func (p *monologParser) parseTime(s string) (time.Time, error) {
	s = strings.Replace(s, " ", "T", 1)
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t, nil
	}
	if p.utc {
		return p.parseZoned(monologTimeFormat, s, "UTC")
	}
	return p.parseLocal(monologTimeFormat, s)
}

// jsonTime reads the time of a JSON line: a text, or an object in Monolog 1.
func (p *monologParser) jsonTime(raw json.RawMessage) (time.Time, error) {
	var text string
	if json.Unmarshal(raw, &text) == nil {
		return p.parseTime(text)
	}
	var old struct{ Date, Timezone string }
	if err := json.Unmarshal(raw, &old); err != nil {
		return time.Time{}, ErrInvalidFormat
	}
	return p.parseZoned(monologTimeFormat, strings.Replace(old.Date, " ", "T", 1), old.Timezone)
}

func notEmpty(value interface{}) bool {
	switch v := value.(type) {
	case map[string]interface{}:
		return len(v) > 0
	case []interface{}:
		return len(v) > 0
	default:
		return false
	}
}

// psrLevel converts the level names of PSR-3, which Monolog and WooCommerce use.
func psrLevel(level string) models.LogLevel {
	switch level {
	case "DEBUG":
		return models.LevelDebug
	case "INFO", "NOTICE":
		return models.LevelInfo
	case "WARNING":
		return models.LevelWarning
	case "ERROR":
		return models.LevelError
	case "CRITICAL", "ALERT", "EMERGENCY":
		return models.LevelFatal
	default:
		return models.LevelUnknown
	}
}

// maxContextTries limits the places in a message that are tried as the start of the context.
const maxContextTries = 100

var (
	// jsonStart matches where a JSON object or array can begin after a space.
	jsonStart = regexp.MustCompile(` (?:\{["}]|\[[\]\[{"\d\-tfn])`)
	// lineBreaks puts back the codes that Monolog replaces by real line breaks in its JSON.
	lineBreaks = strings.NewReplacer("\n", `\n`, "\r", `\r`)
)

// splitMonologText splits "message {context} [extra]". The context begins at the first place
// from which everything up to the end is JSON.
func splitMonologText(text string) (message string, context, extra interface{}) {
	for _, at := range jsonStart.FindAllStringIndex(text, maxContextTries) {
		start := at[0]
		values, ok := jsonValues(lineBreaks.Replace(text[start+1:]))
		if !ok {
			continue
		}
		if len(values) == 2 {
			return text[:start], values[0], values[1]
		}
		if object, isObject := values[0].(map[string]interface{}); isObject {
			return text[:start], object, nil
		}
	}
	return text, nil, nil
}

// jsonValues reads text that holds one or two JSON values and nothing else.
func jsonValues(text string) ([]interface{}, bool) {
	dec := json.NewDecoder(strings.NewReader(text))
	var values []interface{}
	for {
		var value interface{}
		err := dec.Decode(&value)
		if errors.Is(err, io.EOF) {
			return values, len(values) > 0
		}
		if err != nil || len(values) == 2 {
			return nil, false
		}
		values = append(values, value)
	}
}

// monologException matches "[object] (Class(code: 0): message at /file.php:12)". Monolog 1 puts
// the previous exceptions into the same brackets, behind a comma.
var monologException = regexp.MustCompile(`(?s)^\[object\] \(([^\s()]+)\(code: [^)]*\):.*? at (\S+):(\d+)(?:, [^\s()]+\(code: .*)?\)$`)

// setOrigin stores class, file and line of the outer exception.
func setOrigin(entry *models.LogEntry, exception interface{}) {
	var class, file, line string
	switch e := exception.(type) {
	case string:
		lines := strings.Split(e, "\n")
		outer := e
		for _, next := range []string{"\n[previous exception]", "\n[stacktrace]"} {
			outer, _, _ = strings.Cut(outer, next)
		}
		if m := monologException.FindStringSubmatch(outer); m != nil {
			class, file, line = m[1], m[2], m[3]
		}
		if _, exists := entry.GetField("stack_trace"); !exists {
			setTrace(entry, lines[strings.Count(outer, "\n")+1:])
		}
	case map[string]interface{}: // JSON lines
		class, _ = e["class"].(string)
		file, _ = e["file"].(string)
		if at := strings.LastIndex(file, ":"); at > 0 {
			file, line = file[:at], file[at+1:]
		}
	default:
		return
	}
	entry.SetField("is_exception", true)
	if class != "" {
		entry.SetField("exception_class", class)
	}
	if number, err := strconv.Atoi(line); err == nil {
		entry.SetField("exception_file", file)
		entry.SetField("exception_line", number)
	}
}

// parseMessageAndContext extracts the message, context object, and extra array from the first line.
// Format: message {context} [extra] or message [] []
func parseMessageAndContext(s string) (string, map[string]interface{}, []interface{}) {
	s = strings.TrimSpace(s)

	// Reject lines that are too large to prevent unbounded JSON parsing
	if len(s) > monologMaxJSONSize {
		return fmt.Sprintf("[line truncated: exceeds %d bytes]", monologMaxJSONSize), nil, nil
	}

	var extra []interface{}
	var logContext map[string]interface{}

	if strings.HasSuffix(s, " []") {
		s = strings.TrimSuffix(s, " []")
	} else if at := strings.LastIndex(s, " ["); at != -1 {
		var parsed []interface{}
		if json.Unmarshal([]byte(s[at+1:]), &parsed) == nil {
			extra = parsed
			s = strings.TrimSpace(s[:at])
		}
	}

	// The context can be an object or an empty array
	if strings.HasSuffix(s, " {}") || strings.HasSuffix(s, " []") {
		s = s[:len(s)-3]
	} else if at := strings.LastIndex(s, " {"); at != -1 {
		var parsed map[string]interface{}
		if json.Unmarshal([]byte(s[at+1:]), &parsed) == nil {
			logContext = parsed
			s = strings.TrimSpace(s[:at])
		}
	}
	return s, logContext, extra
}

// Name returns the parser name.
func (p *monologParser) Name() string { return p.name }

// Type returns the log type this parser handles.
func (p *monologParser) Type() models.LogType { return p.logType }

// CanParse returns true if the line looks like a line written by Monolog.
func (p *monologParser) CanParse(line string) bool {
	if strings.HasPrefix(line, "{") {
		return monologStart.MatchString(line) && strings.Contains(line, `"level_name":`)
	}
	return monologRegex.MatchString(line)
}

// IsStartOfEntry returns true if the line is the start of a new log entry.
func (p *monologParser) IsStartOfEntry(line string) bool {
	return monologStart.MatchString(line)
}
