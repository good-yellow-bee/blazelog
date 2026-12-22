// Package ledger compares what was caused, what reached the log files and what blazelog stored.
package ledger

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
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

// OK reports whether nothing was lost, doubled or damaged.
func (r Result) OK() bool {
	return r.Lost == 0 && r.Doubled == 0 && r.Damaged == 0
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

// SameText reports whether the row holds every line of the written entry and no line of another one.
// Text over the size limit may end with the agent's mark instead.
func SameText(written string, row Row) bool {
	if kept, marked := cutMark(row.Raw); marked {
		message, _ := cutMark(row.Message)
		return len(written) > maxText && len(row.Raw) <= maxText && strings.HasPrefix(written, kept) && strings.Contains(kept, message)
	}
	if cut(written, row.Message) {
		return false
	}
	want := map[string]bool{} // line -> found
	for _, line := range lines(written) {
		if !utf8.ValidString(line) {
			line = asciiKey(line)
		}
		want[line] = false
	}
	find := func(line string) bool {
		for _, key := range []string{line, asciiKey(line)} {
			if _, ok := want[key]; ok {
				want[key] = true
				return true
			}
		}
		return false
	}
	for _, line := range lines(row.Raw) {
		if !find(line) {
			return false
		}
	}
	for _, text := range append([]string{row.Message}, row.Extra...) {
		for _, line := range lines(text) {
			find(line)
		}
	}
	for _, found := range want {
		if !found {
			return false
		}
	}
	return true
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

// cut reports whether the message ends inside a word or a letter of the written text.
func cut(written, message string) bool {
	if message == "" || !utf8.ValidString(written) {
		return false
	}
	if strings.ContainsRune(message, utf8.RuneError) {
		return !strings.ContainsRune(written, utf8.RuneError)
	}
	i := strings.Index(written, message)
	if i < 0 {
		return false // composed by the parser
	}
	last, _ := utf8.DecodeLastRuneInString(message)
	next, _ := utf8.DecodeRuneInString(written[i+len(message):])
	return unicode.IsLetter(last) && unicode.IsLetter(next)
}

// asciiKey stands for a line in an unknown encoding: any readable conversion of it is accepted,
// so only its ASCII part counts. The prefix keeps it apart from ordinary lines.
func asciiKey(line string) string {
	return "\x00" + strings.Map(func(r rune) rune {
		if r > unicode.MaxASCII {
			return -1
		}
		return r
	}, line)
}

func timeOK(caused, stored time.Time, tolerance time.Duration) bool {
	return caused.IsZero() || caused.Sub(stored).Abs() <= tolerance
}

// lines returns the non-blank lines, trimmed.
func lines(text string) []string {
	var out []string
	for _, line := range strings.Split(text, "\n") {
		if line = strings.TrimSpace(line); line != "" {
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
