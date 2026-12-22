package parser

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/good-yellow-bee/blazelog/internal/models"
)

const monologTimeFormat = "2006-01-02T15:04:05"

var (
	// [2024-01-24 10:00:00] channel.LEVEL: message {context} [extra], Monolog 1
	// [2024-01-24T10:00:00.000000+00:00] channel.LEVEL: ..., Monolog 2 and 3
	monologRegex = regexp.MustCompile(`^\[(\d{4}-\d{2}-\d{2}[T ]\d{2}:\d{2}:\d{2}(?:\.\d+)?(?:[+-]\d{2}:\d{2}|Z)?)\] ([\w.-]+)\.(\w+): (.*)$`)
	monologStart = regexp.MustCompile(`^(?:\[\d{4}-\d{2}-\d{2}[T ]\d{2}:\d{2}:\d{2}|\{"message":".*"context":)`)
)

// monologParser reads logs written by the Monolog library, as text or as JSON lines.
type monologParser struct {
	*BaseParser
	name    string
	logType models.LogType
	// utc is set for a program that writes UTC without saying so.
	utc bool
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
	entry, err := p.parse(lines)
	if err != nil {
		return nil, err
	}
	p.ApplyOptions(entry, strings.Join(lines, "\n"))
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
		record.Message, record.Context, record.Extra = splitMonologText(text)
		if record.Context == nil && len(lines) > 1 { // a trace may also follow the context
			if message, context, extra := splitMonologText(m[4]); context != nil {
				record.Message, record.Context, record.Extra = message+"\n"+strings.Join(lines[1:], "\n"), context, extra
			}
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

	context, _ := record.Context.(map[string]interface{})
	exception := context["exception"]
	if record.Context == nil {
		record.Message, exception = splitCutException(record.Message)
	}
	var trace []string
	entry.Message, trace = splitTrace(strings.TrimSpace(record.Message), exception != nil)
	setTrace(entry, append(trace, stray...))
	if notEmpty(record.Extra) {
		entry.SetField("extra", record.Extra)
	}
	if notEmpty(record.Context) {
		entry.SetField("context", record.Context)
	}
	if p.addContext != nil {
		p.addContext(entry, context)
	}
	setOrigin(entry, exception)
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

// splitCutException splits the text of an entry that the agent cut inside its context, which is
// no JSON then. The exception ends where its trace begins.
func splitCutException(text string) (message string, exception interface{}) {
	message, rest, found := strings.Cut(text, ` {"exception":"[object] `)
	if !found {
		return text, nil
	}
	head, trace, _ := strings.Cut(rest, "\n[")
	var outer string
	if json.Unmarshal([]byte(lineBreaks.Replace(`"[object] `+head+`"`)), &outer) != nil {
		return text, nil
	}
	if trace != "" {
		outer += "\n[" + trace
	}
	return message, outer
}

var traceStart = regexp.MustCompile(`(?m)^(?:Stack trace:|\s*#\d+ |\[stacktrace\]|\[previous exception\])`)

// splitTrace splits a text into the message and the lines after it. The text of an exception is
// whole, with its line breaks; of any other text the first line is the message.
func splitTrace(text string, isException bool) (message string, trace []string) {
	if at := traceStart.FindStringIndex(text); at != nil && at[0] > 0 {
		return strings.TrimSpace(text[:at[0]]), strings.Split(text[at[0]:], "\n")
	}
	if isException {
		return text, nil
	}
	lines := strings.Split(text, "\n")
	return lines[0], lines[1:]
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
