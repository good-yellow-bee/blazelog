package parser

import (
	"context"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/good-yellow-bee/blazelog/internal/models"
)

const (
	phpTimeFormat          = "02-Jan-2006 15:04:05"
	wordPressDatabaseError = "WordPress database error"
)

var (
	// [15-Jan-2024 10:23:45 Europe/Warsaw] text; PHP-FPM names no zone
	phpDateRegex = regexp.MustCompile(`^\[(\d{2}-[A-Za-z]{3}-\d{4} \d{2}:\d{2}:\d{2}(?:\.\d+)?)(?: ([^\]]+))?\] (.*)$`)
	phpStart     = regexp.MustCompile(`^\[\d{2}-[A-Za-z]{3}-\d{4} \d{2}:\d{2}:\d{2}`)

	phpInLine = regexp.MustCompile(` in (\S+\.php) on line (\d+)`)
	phpColon  = regexp.MustCompile(` in (\S+\.php):(\d+)`)
	// PHP writes the place at the end of the line; places before it belong to the text. A path may
	// have spaces in its folders. The greedy start finds the last " in /".
	phpEnd = regexp.MustCompile(`^.* in ((?:/|[A-Za-z]:\\)(?:[^:,]*[/\\])?[^\s:]+\.php)(?::| on line )(\d+)\s*$`)

	fpmLevel = regexp.MustCompile(`^(DEBUG|NOTICE|WARNING|ERROR|ALERT): (.*)$`)
	// fpmCaller is what log_level = debug puts before a text: "pid 8, fpm_init(), line 83: "
	fpmCaller = regexp.MustCompile(`^(?:pid \d+, )?\S+\(\), line \d+: +`)
	// fpmStart matches what a PHP-FPM worker writes, which has no time. Only its known texts
	// count, so a line of a message such as "ERROR: x" does not split it.
	fpmStart = regexp.MustCompile(`^(?:DEBUG|NOTICE|WARNING|ERROR|ALERT): (?:(?:pid \d+, )?\S+\(\), line \d+: +)?(?:PHP message: |Access to the script |\[pool |failed to |unable to )`)
	// fpmBare is a diagnostic of PHP itself without the level of PHP-FPM; stack trace lines are not.
	fpmBare  = regexp.MustCompile(`^PHP message: PHP (?:(?:Recoverable |Catchable )?[Ff]atal error|Parse error|Error|Warning|Notice|Deprecated|Strict Standards): `)
	fpmPool  = regexp.MustCompile(`^\[pool ([^\]]+)\] (.*)$`)
	fpmChild = regexp.MustCompile(`^child \d+ said into std(?:out|err): "(.*?)"?(?:, pipe is closed)?$`)
	// fpmWorker matches a line of a worker that PHP-FPM wrapped (decorate_workers_output = yes).
	fpmWorker = regexp.MustCompile(`^\[([^\]]+)\] WARNING: (?:pid \d+, \S+\(\), line \d+: )?(\[pool [^\]]+\] child \d+) said into stderr: "(.*?)"?(?:, pipe is closed)?$`)
	// recordStart matches the first line of a record that a program writes to stderr by itself.
	recordStart = regexp.MustCompile(`^(?:\[\d|\{")`)
	fpmAccess   = regexp.MustCompile(`^(\S+) - (\S*) (\d{2}/[A-Z][a-z]{2}/\d{4}:\d{2}:\d{2}:\d{2} [+-]\d{4}) "(\S+) ([^"]*)" (\d{3})(?: .*)?$`)
)

// zones caches loaded time zones; names that do not exist are not kept, so it stays small.
var zones sync.Map

// zoneByName finds a zone by its name or offset, or returns nil.
func zoneByName(name string) *time.Location {
	if loc, ok := zones.Load(name); ok {
		return loc.(*time.Location)
	}
	if t, err := time.Parse("-07:00", name); err == nil {
		return t.Location()
	}
	if name == "" || name == "Local" {
		return nil
	}
	loc, err := time.LoadLocation(name)
	if err != nil {
		return nil
	}
	zones.Store(name, loc)
	return loc
}

// parseZoned parses a time in the named zone. A name that is no zone counts as none.
func (p *BaseParser) parseZoned(layout, value, zone string) (time.Time, error) {
	if loc := zoneByName(zone); loc != nil {
		if t, err := time.ParseInLocation(layout, value, loc); err == nil {
			return t, nil
		}
		return time.Time{}, ErrInvalidFormat
	}
	return p.parseLocal(layout, value)
}

// parsePHPLevel takes the level off a PHP error message ("Fatal error:  text").
func parsePHPLevel(message string) (models.LogLevel, string) {
	name, text, found := strings.Cut(message, ":")
	if found {
		text = strings.TrimSpace(text)
		switch name {
		case "Fatal error", "Parse error", "Catchable fatal error", "Recoverable fatal error":
			return models.LevelFatal, text
		case "Error":
			return models.LevelError, text
		case "Warning", "Deprecated":
			return models.LevelWarning, text
		case "Notice", "Strict Standards":
			return models.LevelInfo, text
		}
	}
	return models.LevelUnknown, message
}

// setPHPLocation stores the place of the first line that names one, "in file.php on line 12" or "in file.php:12".
func setPHPLocation(entry *models.LogEntry, lines []string) {
	for _, line := range lines {
		for _, regex := range []*regexp.Regexp{phpEnd, phpInLine, phpColon} {
			if m := regex.FindStringSubmatch(line); m != nil {
				if strings.Contains(m[1], ".php ") {
					continue // two places
				}
				entry.SetField("php_file", m[1])
				entry.SetField("php_line", m[2])
				return
			}
		}
	}
}

// phpParser parses the PHP error log, the PHP-FPM log and what PHP-FPM writes in a container.
type phpParser struct {
	*BaseParser
}

// NewPHPParser creates a parser for PHP and PHP-FPM logs.
func NewPHPParser(opts *Options) Parser {
	return &phpParser{BaseParser: NewBaseParser(opts)}
}

// Parse parses a single line.
func (p *phpParser) Parse(line string) (*models.LogEntry, error) {
	return p.ParseWithContext(context.Background(), line)
}

// ParseWithContext parses a single line with context support.
func (p *phpParser) ParseWithContext(_ context.Context, line string) (*models.LogEntry, error) {
	return p.ParseMultiLine([]string{line})
}

// startsAfter keeps the lines of one PHP message together, which PHP-FPM wraps one by one, and
// other lines apart from an access entry, which has only one line.
func (p *phpParser) startsAfter(first, line string, starts bool) bool {
	return (starts || fpmAccess.MatchString(first)) && !p.continuesMessage(first, line)
}

// continuesMessage returns true for a line of the same worker at the same moment that is no
// record of its own.
func (p *phpParser) continuesMessage(first, line string) bool {
	open, next := fpmWorker.FindStringSubmatch(first), fpmWorker.FindStringSubmatch(line)
	if open == nil || next == nil || open[2] != next[2] || !strings.Contains(open[3], "PHP message: ") {
		return false
	}
	// A message of PHP itself can come without the level in front.
	if fpmStart.MatchString(next[3]) || recordStart.MatchString(next[3]) || fpmBare.MatchString(next[3]) {
		return false
	}
	began, err := time.Parse(phpTimeFormat, open[1])
	if err != nil {
		return false
	}
	at, err := time.Parse(phpTimeFormat, next[1])
	return err == nil && at.Sub(began).Abs() < 2*time.Second
}

// ParseMultiLine parses the lines of one entry.
func (p *phpParser) ParseMultiLine(lines []string) (*models.LogEntry, error) {
	if len(lines) == 0 || lines[0] == "" {
		return nil, ErrEmptyLine
	}
	entry := models.NewLogEntry()
	entry.Type = models.LogTypePHP

	var err error
	switch m := phpDateRegex.FindStringSubmatch(lines[0]); {
	case m != nil:
		if entry.Timestamp, err = p.parseZoned(phpTimeFormat, m[1], m[2]); err != nil {
			return nil, err
		}
		if m[2] != "" {
			entry.SetField("timezone", m[2])
		}
		setPHPMessage(entry, m[3])
	case fpmLevel.MatchString(lines[0]):
		entry.Timestamp = time.Now() // the output of PHP-FPM in a container has no time
		setPHPMessage(entry, lines[0])
	default:
		if err := setFPMAccess(entry, lines[0]); err != nil {
			return nil, err
		}
	}
	trace := make([]string, 0, len(lines))
	for _, line := range lines[1:] {
		if m := fpmWorker.FindStringSubmatch(line); m != nil {
			line = m[3]
		}
		trace = append(trace, line)
	}
	for len(trace) > 0 && trace[len(trace)-1] == "" {
		trace = trace[:len(trace)-1]
	}
	setPHPLocation(entry, append([]string{entry.Message}, trace...))
	setTrace(entry, trace)

	p.ApplyOptions(entry, strings.Join(lines, "\n"))
	return entry, nil
}

// setPHPMessage takes off what PHP-FPM and PHP put before the message.
func setPHPMessage(entry *models.LogEntry, text string) {
	takeLevel := func() {
		if m := fpmLevel.FindStringSubmatch(text); m != nil {
			entry.Level, text = fpmLevelToLogLevel(m[1]), fpmCaller.ReplaceAllString(m[2], "")
		}
	}
	takeLevel()
	if m := fpmPool.FindStringSubmatch(text); m != nil {
		entry.SetField("pool", m[1])
		text = m[2]
	}
	if m := fpmChild.FindStringSubmatch(text); m != nil {
		text = m[1]
		takeLevel()
	}
	text = strings.TrimPrefix(text, "PHP message: ")
	if message, ok := strings.CutPrefix(text, "PHP "); ok {
		if level, message := parsePHPLevel(message); level != models.LevelUnknown {
			entry.Level, text = level, message
		}
	} else if strings.HasPrefix(text, wordPressDatabaseError) {
		entry.Level = models.LevelError
	}
	entry.Message = text
}

func fpmLevelToLogLevel(level string) models.LogLevel {
	switch level {
	case "DEBUG":
		return models.LevelDebug
	case "NOTICE":
		return models.LevelInfo
	case "WARNING":
		return models.LevelWarning
	case "ERROR":
		return models.LevelError
	default: // ALERT
		return models.LevelFatal
	}
}

// setFPMAccess reads a line of the PHP-FPM access log, which a container mixes in.
func setFPMAccess(entry *models.LogEntry, line string) error {
	m := fpmAccess.FindStringSubmatch(line)
	if m == nil {
		return ErrInvalidFormat
	}
	timestamp, err := time.Parse(accessTimeFormat, m[3])
	if err != nil {
		return ErrInvalidFormat
	}
	status, err := strconv.Atoi(m[6])
	if err != nil {
		return ErrInvalidFormat
	}
	entry.Timestamp = timestamp
	entry.Level = statusToLevel(status)
	entry.Message = m[4] + " " + m[5] + " " + m[6]
	entry.SetField("remote_addr", m[1])
	setText(entry, "remote_user", m[2])
	entry.SetField("method", m[4])
	entry.SetField("request_uri", m[5])
	entry.SetField("status", status)
	return nil
}

// Name returns the parser name.
func (p *phpParser) Name() string { return "php" }

// Type returns the log type this parser handles.
func (p *phpParser) Type() models.LogType { return models.LogTypePHP }

// CanParse returns true if the line looks like a PHP or PHP-FPM log.
func (p *phpParser) CanParse(line string) bool { return p.IsStartOfEntry(line) }

// IsStartOfEntry returns true if the line is the start of a new log entry.
func (p *phpParser) IsStartOfEntry(line string) bool {
	return phpStart.MatchString(line) || fpmStart.MatchString(line) || fpmAccess.MatchString(line)
}
