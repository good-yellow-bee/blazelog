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
	monologStart = regexp.MustCompile(`^(?:\[\d{4}-\d{2}-\d{2}[T ]\d{2}:\d{2}:\d{2}|\{"message":".*"(?:context|level_name)":)`)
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
	// cut is the exception of an entry that the agent cut inside its context.
	cut interface{}
}

// split reads message, context and extra from the text and returns the lines after them.
func (r *monologRecord) split(text string) []string {
	var after []string
	r.Message, r.Context, r.Extra = splitMonologText(text, new(int))
	if r.Context != nil {
		return nil
	}
	r.Message, r.Context, r.Extra, after = splitLinesAfterContext(text)
	context, _ := r.Context.(map[string]interface{})
	if context["exception"] != nil || !cutMark.MatchString(text) {
		return after
	}
	// The context of a cut entry is at its end, unless a trace or an extra part follows it.
	message, cut := splitCutException(text)
	if cut == nil && (r.Extra != nil || hasTrace(after)) {
		return after
	}
	r.Message, r.Context, r.Extra, r.cut = message, nil, nil, cut
	return nil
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
	var after []string // lines after the record
	var timestamp time.Time
	var err error
	if strings.HasPrefix(lines[0], "{") {
		if json.Unmarshal([]byte(lines[0]), &record) != nil || record.Level == "" {
			return nil, ErrInvalidFormat
		}
		timestamp, err = p.jsonTime(record.Datetime)
		after = lines[1:]
	} else {
		m := monologRegex.FindStringSubmatch(lines[0])
		if m == nil {
			return nil, ErrInvalidFormat
		}
		record.Channel, record.Level = m[2], m[3]
		text := strings.Join(append([]string{m[4]}, lines[1:]...), "\n")
		after = record.split(text)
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
	if record.cut != nil {
		exception = record.cut
	}
	message, trace := splitTrace(strings.TrimSpace(record.Message), exception != nil)
	entry.Message = message
	if hasTrace(after) {
		trace, after = append(trace, after...), nil
	}
	setTrace(entry, trace)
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
	if len(after) > 0 {
		if trace := entry.GetFieldString("stack_trace"); trace != "" {
			after = append(strings.Split(trace, "\n"), after...)
		}
		setTrace(entry, after)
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

const (
	// maxContextTries limits the places in a message that are tried as the start of the context.
	maxContextTries = 100
	// maxLineTries limits the lines that are tried as the end of the context.
	maxLineTries = 10
	// maxContextText is the longest entry whose context is read; the agent cuts entries far below.
	maxContextText = 1024 * 1024
)

var (
	// jsonStart matches where a JSON object or array can begin after a space.
	jsonStart = regexp.MustCompile(` (?:\{["}]|\[[\]\[{"\d\-tfn])`)
	// lineBreaks puts back the codes that Monolog replaces by real line breaks in its JSON.
	lineBreaks = strings.NewReplacer("\n", `\n`, "\r", `\r`)
	// dumpedKey matches a line of PHP's print_r, which looks like the start of an array.
	dumpedKey = regexp.MustCompile(`^\[-?\w{0,64}\] =>`)
	cutMark   = regexp.MustCompile(` \[cut by blazelog: \d+ bytes left out\]$`)
	// cutEscape matches an escape of JSON that the agent's cut left unfinished.
	cutEscape = regexp.MustCompile(`\\(?:u[0-9a-fA-F]{0,3})?( \[cut by blazelog: \d+ bytes left out\])$`)
)

// contextStarts returns the places where the context can begin.
func contextStarts(text string) []int {
	var starts []int
	for _, at := range jsonStart.FindAllStringIndex(text, -1) {
		if len(starts) == maxContextTries {
			break
		}
		if !dumpedKey.MatchString(text[at[0]+1:]) {
			starts = append(starts, at[0])
		}
	}
	return starts
}

// splitMonologText splits "message {context} [extra]". The context begins at the first place
// from which everything up to the end is JSON. tries counts the places over several calls.
func splitMonologText(text string, tries *int) (message string, context, extra interface{}) {
	if len(text) > maxContextText {
		return text, nil, nil
	}
	escaped := lineBreaks.Replace(text)
	for _, start := range contextStarts(text) {
		if *tries++; *tries > maxContextTries {
			break
		}
		// Every line break before the place is one byte longer in the escaped text.
		breaks := strings.Count(text[:start], "\n") + strings.Count(text[:start], "\r")
		values, ok := jsonValues(escaped[start+breaks+1:])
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

// splitLinesAfterContext splits an entry with more lines, such as a trace, behind its context.
func splitLinesAfterContext(text string) (message string, context, extra interface{}, after []string) {
	lines, tries := 0, 0
	for at := 1; at < len(text) && lines < maxLineTries && tries < maxContextTries; at++ {
		if text[at] != '\n' {
			continue
		}
		record := strings.TrimRight(text[:at], " ")
		if !strings.HasSuffix(record, "]") && !strings.HasSuffix(record, "}") {
			continue
		}
		lines++
		if message, context, extra = splitMonologText(record, &tries); context != nil {
			return message, context, extra, strings.Split(text[at+1:], "\n")
		}
	}
	return text, nil, nil, nil
}

// splitCutException splits an entry that the agent cut inside its context, which is no JSON then.
func splitCutException(text string) (message string, exception interface{}) {
	const key = `"exception":`
	before, value, found := strings.Cut(text, key+`"[object] `)
	if !found {
		return text, nil
	}
	for _, start := range contextStarts(before + key) {
		if !json.Valid([]byte(before[start+1:] + key + "null}")) {
			continue
		}
		value = lineBreaks.Replace(`"[object] ` + value)
		var whole string
		if json.NewDecoder(strings.NewReader(value)).Decode(&whole) == nil {
			return before[:start], whole
		}
		if json.Unmarshal([]byte(value+`"`), &whole) == nil ||
			json.Unmarshal([]byte(cutEscape.ReplaceAllString(value, "$1")+`"`), &whole) == nil {
			return before[:start], whole
		}
		break
	}
	return text, nil
}

// traceStart matches a heading or a real frame; "#1 some text" may be a line of a message.
var traceStart = regexp.MustCompile(`(?m)^(?:Stack trace:|\[stacktrace\]|\[previous exception\]|\s*#\d+ (?:\{main\}|\[internal function\]|.+\(\d+\): |.+ called at \[.+:\d+\]))`)

func hasTrace(lines []string) bool {
	return traceStart.MatchString(strings.Join(lines, "\n"))
}

// splitTrace splits off the trace. Without one, only an exception keeps more than its first line.
func splitTrace(text string, isException bool) (message string, trace []string) {
	first, rest, found := strings.Cut(text, "\n")
	if !found {
		return text, nil
	}
	if at := traceStart.FindStringIndex(rest); at != nil {
		return strings.TrimSpace(first + "\n" + rest[:at[0]]), strings.Split(rest[at[0]:], "\n")
	}
	if isException {
		return text, nil
	}
	return first, strings.Split(rest, "\n")
}

// jsonValues reads text that holds one or two JSON values and nothing else. It decodes them only
// after all are found, since most places that are tried are no JSON.
func jsonValues(text string) ([]interface{}, bool) {
	dec := json.NewDecoder(strings.NewReader(text))
	var found []json.RawMessage
	for {
		var raw json.RawMessage
		err := dec.Decode(&raw)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil || len(found) == 2 {
			return nil, false
		}
		found = append(found, raw)
	}
	values := make([]interface{}, len(found))
	for i, raw := range found {
		if json.Unmarshal(raw, &values[i]) != nil {
			return nil, false
		}
	}
	return values, len(values) > 0
}

// monologException matches "[object] (Class(code: 0): message at /file.php:12)".
// monolog1Prev matches the inline previous exception that Monolog 1 appends inside the brackets.
var (
	monologException = regexp.MustCompile(`(?s)^\[object\] \(([^\s()]+)\(code: .*?\):.* at ([^\n]+):(\d+)\)$`)
	monolog1Prev     = regexp.MustCompile(`:\d+(, [^\s()]+\(code: )`)
)

// setOrigin stores class, file and line of the outer exception.
func setOrigin(entry *models.LogEntry, exception interface{}) {
	var class, file, line string
	switch e := exception.(type) {
	case string:
		e = strings.TrimRight(e, "\n")
		lines := strings.Split(e, "\n")
		outer := e
		for _, next := range []string{"\n[previous exception]", "\n[stacktrace]"} {
			outer, _, _ = strings.Cut(outer, next)
		}
		var m []string
		if cut := monolog1Prev.FindStringSubmatchIndex(outer); cut != nil {
			m = monologException.FindStringSubmatch(outer[:cut[2]] + ")")
		}
		if m == nil {
			m = monologException.FindStringSubmatch(outer)
		}
		if m != nil {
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

const (
	originMark = `"exception":"[object] (`
	// Origin skips a longer class and looks for the place only that far from the end of a line.
	maxClassBytes = 512
	maxPlaceBytes = 4096
)

var originPlace = regexp.MustCompile(`^.* at ([^\n]+):(\d+)\)$`)

// Origin follows the lines of one Monolog entry, those it has no room for too, and keeps class,
// file and line of the outer exception. Magento writes them behind the whole trace.
type Origin struct {
	class, file string
	line        int
	done        bool
}

// Add takes the next line. cut says that the end of the line is missing.
func (o *Origin) Add(text string, cut bool) {
	if o.done {
		return
	}
	if o.class == "" {
		_, after, found := strings.Cut(text, originMark)
		if !found {
			return
		}
		class, rest, found := strings.Cut(after, "(code: ")
		if !found || len(class) > maxClassBytes {
			return
		}
		o.class, text = unescapeJSON(class), rest
	} else if strings.HasPrefix(text, "[stacktrace]") || strings.HasPrefix(text, "[previous exception]") {
		o.done = true
		return
	}
	// Only the line that ends the exception names its place.
	o.file, o.line = "", 0
	// A quote of the message is escaped, so this one closes the exception.
	if end := strings.Index(text, `)"`); end >= 0 {
		text, o.done = text[:end+1], true
	} else if cut {
		return
	}
	if previous := monolog1Prev.FindStringSubmatchIndex(text); previous != nil {
		text, o.done = text[:previous[2]]+")", true
	}
	m := originPlace.FindStringSubmatch(text[max(0, len(text)-maxPlaceBytes):])
	if m == nil {
		return
	}
	if number, err := strconv.Atoi(m[2]); err == nil {
		o.file, o.line = unescapeJSON(m[1]), number
	}
}

// Apply stores what was found on an entry of a Monolog format.
func (o *Origin) Apply(entry *models.LogEntry) {
	if _, monolog := entry.GetField("channel"); !monolog || o.class == "" {
		return
	}
	entry.SetField("is_exception", true)
	entry.SetField("exception_class", o.class)
	// Without its end, the last line may be one of the message.
	if o.done && o.file != "" {
		entry.SetField("exception_file", o.file)
		entry.SetField("exception_line", o.line)
	}
}

// unescapeJSON reads a part of a JSON string. A part that is none is kept as it is written.
func unescapeJSON(part string) string {
	var whole string
	if json.Unmarshal([]byte(`"`+part+`"`), &whole) != nil {
		return strings.Clone(part)
	}
	return whole
}

// Name returns the parser name.
func (p *monologParser) Name() string { return p.name }

// Type returns the log type this parser handles.
func (p *monologParser) Type() models.LogType { return p.logType }

// CanParse returns true if the line looks like a line written by Monolog.
func (p *monologParser) CanParse(line string) bool {
	if strings.HasPrefix(line, "{") {
		return monologStart.MatchString(line) && strings.Contains(line, `"level_name":`) || isJSONRecord(line)
	}
	return monologRegex.MatchString(line)
}

// IsStartOfEntry returns true if the line is the start of a new log entry.
func (p *monologParser) IsStartOfEntry(line string) bool {
	return monologStart.MatchString(line) || isJSONRecord(line)
}

// isJSONRecord recognizes a record of a formatter that writes the keys in another order.
func isJSONRecord(line string) bool {
	if !strings.HasPrefix(line, "{") || !strings.Contains(line, `"level_name":`) || !strings.Contains(line, `"datetime":`) {
		return false
	}
	var record struct {
		Level    string          `json:"level_name"`
		Datetime json.RawMessage `json:"datetime"`
	}
	return json.Unmarshal([]byte(line), &record) == nil && record.Level != "" && record.Datetime != nil
}
