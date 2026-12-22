// Package ledger compares what was caused, what reached the log files and what blazelog stored.
package ledger

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"slices"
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
}

// Options tunes a comparison.
type Options struct {
	// TimeTolerance is the allowed distance between caused and stored time.
	TimeTolerance time.Duration
	// Background accepts stored rows without an ID, for real shops that log on their own.
	Background bool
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

	byID := map[string][]Row{}
	for _, row := range rows {
		found := ids(strings.Join(append([]string{row.Raw, row.Message}, row.Extra...), "\n"))
		if len(found) == 0 && !opts.Background {
			res.Damaged++
			note("damaged", "row without an ID")
		}
		for _, id := range found {
			byID[id] = append(byID[id], row)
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
			badText := w.Count == 1 && !SameText(w.Text, row)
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
func SameText(written string, row Row) bool {
	if kept, marked := cutMark(row.Raw); marked {
		if len(written) <= maxText || len(row.Raw) > maxText || len(kept) < maxText/2 || !strings.HasPrefix(written, kept) {
			return false
		}
		written, row.Raw = kept, kept
		row.Message, _ = cutMark(row.Message)
		row.Trace, _ = cutMark(row.Trace)
	}
	return sameLines(written, row.Raw) && wholeMessage(written, row.Message) && inOrder(written, row.Trace)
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

// messageEnd matches what may follow a whole message in its log line.
var messageEnd = regexp.MustCompile(`^(\s*$|\s*\n|\s+[\[{]|"\s*[,}]|"? while |, (client|server|referer|upstream|request): |\s+in /| CONTEXT: )`)

// wholeMessage reports whether the message belongs to the written entry and is not cut.
func wholeMessage(written, message string) bool {
	if strings.TrimSpace(message) == "" {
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
	}

	found := false
	for from := 0; ; {
		at := strings.Index(written[from:], message)
		if at < 0 {
			break
		}
		found = true
		from += at + len(message)
		if messageEnd.MatchString(written[from:]) {
			return true
		}
	}
	return !found && composed(written, message)
}

// composed reports whether a message that is no piece of the entry is at least built from its words,
// each used no more often than it was written. The parsers for access logs build such messages.
func composed(written, message string) bool {
	left := map[string]int{}
	for _, word := range words(written) {
		left[word]++
	}
	for _, word := range words(message) {
		if left[word]--; left[word] < 0 {
			return false
		}
	}
	return true
}

func words(text string) []string {
	return strings.FieldsFunc(text, func(r rune) bool { return unicode.IsSpace(r) || strings.ContainsRune(`"[]{},`, r) })
}

// inOrder reports whether each line of the trace is part of the written entry, in the same order.
func inOrder(written, trace string) bool {
	rest := lines(written)
	if !utf8.ValidString(written) {
		trace = ascii(trace)
		for i := range rest {
			rest[i] = ascii(rest[i])
		}
	} else if strings.HasPrefix(written, "{") {
		rest = lines(unescape(written))
	}
	for _, line := range lines(trace) {
		at := slices.IndexFunc(rest, func(w string) bool { return strings.Contains(w, strings.TrimSpace(line)) })
		if at < 0 {
			return false
		}
		rest = rest[at+1:]
	}
	return true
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
