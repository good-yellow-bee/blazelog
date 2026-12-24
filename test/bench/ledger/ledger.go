// Package ledger compares what was caused, what reached the log files and what blazelog stored.
package ledger

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

var idPattern = regexp.MustCompile(`BLZ-[0-9a-z]+-\d{7}`)

// ID returns the marker that ties one caused error to its log entry and its stored row.
func ID(run string, n int) string {
	return fmt.Sprintf("BLZ-%s-%07d", run, n)
}

// Caused is one error the driver caused. A zero Time means the stored time is not checked.
type Caused struct {
	ID   string
	Time time.Time
}

// Written is what the log files hold for one ID.
type Written struct {
	Count int
	Text  string // the last copy, lines joined with \n
}

// Row is one entry stored by blazelog.
type Row struct {
	Raw     string
	Message string
	Trace   string
	Extra   []string // every text found in the structured fields
	Time    time.Time

	// Only read by SameShown and the checks of the shop runs.
	Level, Type string
	Fields      map[string]any
}

// Options tunes a comparison.
type Options struct {
	// TimeTolerance is the allowed distance between caused and stored time.
	TimeTolerance time.Duration
	// Background accepts stored rows without an ID, for real shops that log on their own.
	Background bool
	// Same replaces the comparison with SameText.
	Same func(id, written string, row *Row) bool
}

// Result holds the counts of one case.
type Result struct {
	Caused, Written, Read, Lost, Doubled, Damaged int
	// Silent counts errors that never reached a log file; blazelog cannot be blamed for them.
	Silent int
	// Example names one failed ID per kind.
	Example string
}

// Kinds names what went wrong; it is empty when nothing was lost, doubled or damaged.
func (r Result) Kinds() []string {
	var kinds []string
	for i, n := range []int{r.Lost, r.Doubled, r.Damaged} {
		if n > 0 {
			kinds = append(kinds, allKinds[i])
		}
	}
	if r.Lost > 0 && r.Read == 0 {
		kinds[0] = lostAll
	}
	return kinds
}

// ScanFile adds the entries of a log file to found. An entry begins at a line matching start;
// a nil start makes every line an entry.
func ScanFile(path string, start *regexp.Regexp, found map[string]Written) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()

	var entry []string
	flush := func() {
		text := strings.Join(entry, "\n")
		for _, id := range ids(text) {
			w := found[id]
			w.Count++
			w.Text = text
			found[id] = w
		}
		entry = nil
	}
	r := bufio.NewReader(f)
	for {
		line, err := r.ReadString('\n')
		if line != "" {
			line = strings.TrimSuffix(strings.TrimSuffix(line, "\n"), "\r")
			if start == nil || start.MatchString(line) {
				flush()
			}
			entry = append(entry, line)
		}
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return fmt.Errorf("read %s: %w", path, err)
		}
	}
	flush()
	return nil
}

// Compare counts lost, doubled and damaged entries, always against the written side.
func Compare(caused []Caused, written map[string]Written, rows []Row, opts Options) Result {
	res := Result{Caused: len(caused)}
	examples := map[string]string{}
	note := func(kind, id string) {
		if examples[kind] == "" {
			examples[kind] = id
		}
	}

	same := opts.Same
	if same == nil {
		same = func(_, written string, row *Row) bool { return SameText(written, row) }
	}
	known := map[string]bool{}
	for _, c := range caused {
		known[c.ID] = true
	}
	byID := map[string][]*Row{}
	for i := range rows {
		row := &rows[i]
		found := ids(strings.Join(append([]string{row.Raw, row.Message}, row.Extra...), "\n"))
		if len(found) == 0 && !opts.Background {
			res.Damaged++
			note("damaged", "row without an ID")
		}
		for _, id := range found {
			byID[id] = append(byID[id], row)
			if !known[id] && !opts.Background {
				res.Damaged++
				note("damaged", id+" was never caused")
			}
		}
	}

	for _, c := range caused {
		w := written[c.ID]
		got := byID[c.ID]
		res.Written += w.Count
		res.Read += len(got)
		if w.Count == 0 {
			res.Silent++
			note("not logged", c.ID)
		}
		if n := w.Count - len(got); n > 0 {
			res.Lost += n
			note("lost", c.ID)
		} else if n < 0 {
			res.Doubled -= n
			note("doubled", c.ID)
		}
		for _, row := range got {
			// With several entries per ID the text of the others is unknown, so only single ones are checked.
			badText := w.Count == 1 && !same(c.ID, w.Text, row)
			if badText || !timeOK(c.Time, row.Time, opts.TimeTolerance) {
				res.Damaged++
				note("damaged", c.ID)
			}
		}
	}

	var parts []string
	for _, kind := range []string{"lost", "doubled", "damaged", "not logged"} {
		if id := examples[kind]; id != "" {
			parts = append(parts, kind+": "+id)
		}
	}
	res.Example = strings.Join(parts, ", ")
	return res
}

// SameText reports whether the row holds the written entry: every line once and in order in Raw,
// a whole message, and no foreign line in the stack trace.
// Text over the size limit may end with the agent's mark instead.
func SameText(written string, stored *Row) bool {
	row := *stored
	if kept, marked := cutMark(row.Raw); marked {
		if len(written) <= maxText || len(row.Raw) > maxText || len(kept) < maxText/2 || !strings.HasPrefix(written, kept) {
			return false
		}
		var left int
		mark := strings.TrimPrefix(row.Raw, kept)
		if _, err := fmt.Sscanf(mark, " [cut by blazelog: %d", &left); err != nil {
			return false
		}
		if off := len(written) - len(kept) - left; off < -1 || off > 1 { // the last line end may count
			return false
		}
		written, row.Raw = kept, kept
		row.Message, _ = cutMark(row.Message)
		row.Trace, _ = cutMark(row.Trace)
	}
	return sameLines(written, row.Raw) && wholeMessage(written, row.Message) && wholeTrace(written, row.Trace)
}

const maxText = 64 * 1024 // the agent's limit for one entry

var markPattern = regexp.MustCompile(` \[cut by blazelog: \d+ bytes left out\]$`)

// cutMark takes the agent's mark off a text that was cut on purpose.
func cutMark(text string) (kept string, marked bool) {
	if at := markPattern.FindStringIndex(text); at != nil {
		return text[:at[0]], true
	}
	return text, false
}

func sameLines(written, raw string) bool {
	return slices.EqualFunc(lines(written), lines(raw), func(want, got string) bool {
		if utf8.ValidString(want) {
			return want == got
		}
		// Any readable conversion of an unknown encoding is accepted, but not leaving the letters out.
		return ascii(want) == ascii(got) && ascii(got) != got
	})
}

// messageStart matches what may stand before a whole message in its log line.
var messageStart = regexp.MustCompile(`(^|[\]:"][ \t]*|\*\d+ |\b(DEBUG|INFO|NOTICE|WARNING|ERROR|CRITICAL|ALERT|EMERGENCY) )$`)

// messageEnd matches what may follow a whole message in its log line.
var messageEnd = regexp.MustCompile(`^(\s*$|\s*\n|\s+(\{["}]|\[[\]\["{])|"\s*(?:$|[,}\n])|"? while |, (client|server|referer|upstream|request): |\s+in /| CONTEXT: )`)

// wholeMessage reports whether the message belongs to the written entry and is not cut.
func wholeMessage(written, message string) bool {
	if !strings.ContainsFunc(message, unicode.IsLetter) {
		return false
	}
	head, _, _ := strings.Cut(written, "\n")
	if id := idPattern.FindString(head); !strings.Contains(message, id) {
		return false
	}
	if !utf8.ValidString(written) {
		written, message = ascii(written), ascii(message)
	}
	if strings.HasPrefix(written, "{") {
		written += "\n" + unescape(written)
	} else {
		// A parser may take the client out of the text around it.
		written += "\n" + clientPattern.ReplaceAllString(unescapeApache(written), "") + "\n" + html.UnescapeString(written)
	}

	found := false
	for from := 0; ; {
		at := strings.Index(written[from:], message)
		if at < 0 {
			break
		}
		found = true
		before := written[:from+at]
		from += at + len(message)
		if messageStart.MatchString(before) && messageEnd.MatchString(written[from:]) {
			return true
		}
	}
	return !found && composed(written, message)
}

var requestPattern = regexp.MustCompile(`"([^"]*)" (\d{3})(?: |$)`)

// composed reports whether the message is the one the parsers build for a line of an access log.
func composed(written, message string) bool {
	m := requestPattern.FindStringSubmatch(written)
	if m == nil {
		return false
	}
	request, _, _ := strings.Cut(m[1], " HTTP/")
	return message == request+" "+m[2]
}

var (
	framePattern = regexp.MustCompile(`^\s*#\d+ `)
	quotedFrame  = regexp.MustCompile(`"(\s*#\d+ )`)
)

// wholeTrace reports whether the trace is one whole piece of the written entry and does not begin or
// end between two frames. It may be missing: Raw holds it too.
func wholeTrace(written, trace string) bool {
	got := lines(trace)
	if len(got) == 0 {
		return true
	}
	if !utf8.ValidString(written) {
		written, got = ascii(written), lines(ascii(trace))
	}
	// Some formats hold the trace in one line: escaped, or as a JSON list.
	split := unescape(strings.ReplaceAll(written, `","`, "\"\n"))
	return holds(lines(written), got) || holds(lines(unescapeApache(written)), got) ||
		holds(lines(workerPattern.ReplaceAllString(written, "$1")), got) || holds(lines(html.UnescapeString(written)), got) ||
		holds(lines(quotedFrame.ReplaceAllString(split, "\"\n$1")), got)
}

func holds(want, got []string) bool {
	for from := 0; from+len(got) <= len(want); from++ {
		to := from + len(got)
		if !slices.EqualFunc(want[from:to], got, sameTraceLine) {
			continue
		}
		cutBefore := from > 0 && framePattern.MatchString(want[from-1]) && framePattern.MatchString(got[0])
		cutAfter := to < len(want) && framePattern.MatchString(want[to])
		if !cutBefore && !cutAfter {
			return true
		}
	}
	return false
}

// sameTraceLine allows the log format to go on behind a frame, after a quotation mark or with JSON.
func sameTraceLine(want, got string) bool {
	want, got = strings.TrimSpace(want), strings.TrimSpace(got)
	if framePattern.MatchString(want) || framePattern.MatchString(got) {
		rest, ok := strings.CutPrefix(want, got)
		return ok && (rest == "" || rest[0] == '"' || rest[0] == ' ' && onlyJSON(rest))
	}
	return strings.Contains(want, got)
}

func onlyJSON(text string) bool {
	dec := json.NewDecoder(strings.NewReader(text))
	for {
		var value json.RawMessage
		if err := dec.Decode(&value); err != nil {
			return errors.Is(err, io.EOF)
		}
	}
}

var (
	// workerPattern matches a line of a PHP-FPM worker, which is wrapped by itself.
	workerPattern = regexp.MustCompile(`(?m)^\[[^\]]+\] WARNING: \[pool [^\]]+\] child \d+ said into stderr: "(.*)"$`)
	clientPattern = regexp.MustCompile(` \[client [^\]]+\]`)
	apacheEscape  = regexp.MustCompile(`\\x[0-9a-f]{2}|\\[nt"\\]`)
)

// unescapeApache puts back the letters and line breaks that Apache writes as codes.
func unescapeApache(text string) string {
	return apacheEscape.ReplaceAllStringFunc(text, func(escape string) string {
		if code, err := strconv.ParseUint(strings.TrimPrefix(escape, `\x`), 16, 8); err == nil {
			if code < 0x80 {
				return escape
			}
			return string([]byte{byte(code)})
		}
		return map[string]string{`\n`: "\n", `\t`: "\t", `\"`: `"`, `\\`: `\`}[escape]
	})
}

var escapePattern = regexp.MustCompile(`(\\u[0-9a-fA-F]{4})+|\\.`)

func unescape(text string) string {
	return escapePattern.ReplaceAllStringFunc(text, func(escape string) string {
		var out string
		if err := json.Unmarshal([]byte(`"`+escape+`"`), &out); err != nil {
			return escape
		}
		return out
	})
}

func ascii(text string) string {
	return strings.Map(func(r rune) rune {
		if r > unicode.MaxASCII {
			return -1
		}
		return r
	}, text)
}

func timeOK(caused, stored time.Time, tolerance time.Duration) bool {
	return caused.IsZero() || caused.Sub(stored).Abs() <= tolerance
}

// lines returns the non-blank lines without white space at their ends.
func lines(text string) []string {
	var out []string
	for line := range strings.SplitSeq(text, "\n") {
		if line = strings.TrimRightFunc(line, unicode.IsSpace); line != "" {
			out = append(out, line)
		}
	}
	return out
}

func ids(text string) []string {
	var out []string
	seen := map[string]bool{}
	for _, id := range idPattern.FindAllString(text, -1) {
		if !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	return out
}
