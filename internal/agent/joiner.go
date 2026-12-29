package agent

import (
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/good-yellow-bee/blazelog/internal/models"
	"github.com/good-yellow-bee/blazelog/internal/parser"
	"github.com/good-yellow-bee/blazelog/internal/position"
	"github.com/good-yellow-bee/blazelog/internal/privacy"
	"github.com/good-yellow-bee/blazelog/internal/tailer"
)

const (
	// MaxEntryBytes is the longest text of one entry, the mark on cut text included.
	// message, raw and fields.stack_trace are never longer.
	MaxEntryBytes = 64 * 1024

	// entryQuiet is how long a file must stay unchanged before its last entry is complete.
	entryQuiet = time.Second

	cutMarkBytes = 64 // room for cutMark

	// The reader keeps cutMargin more than an entry does, so that a value of up to that
	// length at the cut is seen whole and masked.
	cutMargin    = 1024
	maxLineBytes = MaxEntryBytes + cutMargin
)

// joiner turns the lines of one source into entries. Lines of different files never mix.
type joiner struct {
	parser   parser.Parser
	multi    parser.MultiLineParser // nil when each line is an entry
	masker   *privacy.Masker        // nil when masking is disabled for this source
	hasNamed bool                   // true when masking is on and a regex format has named values
	open     map[position.FileID]*openEntry
	// half tracks unfinished lines until a newline or file retirement.
	half map[position.FileID]partialLine
}

type partialLine struct {
	text       string
	incomplete bool
}

type openEntry struct {
	hideAll bool
	// origin sees every line, also those left out of lines.
	origin     parser.Origin
	lines      []string
	whole      string // the first line as it was read, if it was cut
	cutLine    string // a later line as it was read, if line.Cut > 0
	cutLineIdx int    // index of cutLine in lines (0-based; always >= 1)
	bytes      int
	cut        int64
	last       tailer.Line
	// starts tells whether a line begins the next entry; set with the second line.
	starts func(line string) bool
}

type joined struct {
	entry    *models.LogEntry
	unparsed bool
	why      error // why it is unparsed
	cut      bool
}

func newJoiner(p parser.Parser, m *privacy.Masker) *joiner {
	multi, _ := p.(parser.MultiLineParser)
	return &joiner{
		parser:   p,
		multi:    multi,
		masker:   m,
		hasNamed: m != nil && parser.HasNamedGroups(p),
		open:     make(map[position.FileID]*openEntry),
		half:     make(map[position.FileID]partialLine),
	}
}

// add takes the next line and returns the entry it completes, if any.
func (j *joiner) add(line *tailer.Line) []joined {
	id := line.Position.File
	if line.Quiet {
		if line.Retired {
			delete(j.half, id)
		}
		return j.close(id)
	}

	open := j.open[id] // always nil when each line is an entry
	text := validText(line.Text)
	if line.Cut > 0 && j.masker != nil {
		// Counted in the bytes that were read: invalid ones can shrink to a single character.
		limit := len(validText(line.Text[:max(0, len(line.Text)-cutMargin)]))
		kept := j.masker.SafeCut(text, limit)
		shorter := *line
		shorter.Cut += int64(len(text) - len(kept))
		text, line = kept, &shorter
	}
	starts := text != "" && j.multi != nil && j.startsEntry(open, text)
	hideAll := j.masker != nil && j.crossed(id, text, line)
	if open == nil && !starts {
		if text == "" && line.Cut == 0 {
			return nil
		}
		single := &openEntry{hideAll: hideAll}
		single.add(text, line, false)
		return []joined{j.entry(single)}
	}

	var done []joined
	if starts {
		done = j.close(id)
		open = &openEntry{}
		j.open[id] = open
	}
	open.add(text, line, j.hasNamed)
	open.hideAll = open.hideAll || hideAll
	return done
}

// halfBytes is how much of an unfinished line is kept to mask its rest with.
const halfBytes = 1024

// A parser can transform a value, so hide the whole entry when masking spans a pause.
func (j *joiner) crossed(id position.FileID, text string, line *tailer.Line) bool {
	prev, found := j.half[id]
	unknown := prev.incomplete || (line.Continued && !found)
	before := prev.text
	if line.Partial {
		next := partialLine{incomplete: unknown || line.Cut > 0 || len(before)+len(text) > halfBytes}
		if !next.incomplete {
			next.text = strings.Clone(before + text)
		}
		j.half[id] = next
	} else if found {
		delete(j.half, id)
	}
	if unknown || (found && line.Cut > 0) {
		return true
	}
	if !found || text == "" {
		return false
	}
	return j.masker.MaskText(before+text) != j.masker.MaskText(before)+j.masker.MaskText(text)
}

func (j *joiner) startsEntry(open *openEntry, text string) bool {
	if open == nil {
		return parser.StartsEntry(j.multi, "", text)
	}
	if open.starts == nil {
		open.starts = parser.StartsAfter(j.multi, open.lines[0])
	}
	return open.starts(text)
}

// add appends a line, as long as the entry has room.
func (o *openEntry) add(text string, line *tailer.Line, keepCutLine bool) {
	o.last = *line
	o.cut += line.Cut
	o.origin.Add(text, line.Cut > 0)
	if o.bytes > MaxEntryBytes {
		o.cut += int64(len(text)) + 1
		return
	}
	if line.Cut > 0 {
		if len(o.lines) == 0 {
			o.whole = validText(line.Text)
		} else if keepCutLine && text != "" {
			if o.cutLine != "" {
				o.hideAll = true
			} else {
				o.cutLine = validText(line.Text)
				o.cutLineIdx = len(o.lines)
			}
		}
	}
	o.lines = append(o.lines, text)
	o.bytes += len(text) + 1
}

func (j *joiner) close(id position.FileID) []joined {
	open := j.open[id]
	if open == nil {
		return nil
	}
	delete(j.open, id)
	return []joined{j.entry(open)}
}

func (j *joiner) closeAll() []joined {
	done := make([]joined, 0, len(j.open))
	for id := range j.open {
		done = append(done, j.close(id)...)
	}
	return done
}

func (j *joiner) entry(open *openEntry) joined {
	text := strings.TrimRight(strings.Join(open.lines, "\n"), "\n")
	full := text
	left := open.cut
	whole := open.whole
	if whole == "" {
		whole, _, _ = strings.Cut(text, "\n")
	}
	if j.masker != nil && (left > 0 || len(text) > MaxEntryBytes) {
		kept := j.masker.SafeCut(text, MaxEntryBytes-cutMarkBytes)
		left += int64(len(text) - len(kept))
		text = kept
	}
	raw, wasCut := limitText(text, left)
	lines := strings.Split(raw, "\n")

	var entry *models.LogEntry
	var err error
	if len(lines) > 1 && j.multi != nil {
		entry, err = j.multi.ParseMultiLine(lines)
	} else {
		entry, err = j.parser.Parse(raw)
	}
	if err != nil {
		entry = models.NewLogEntry()
		entry.Type = j.parser.Type()
		entry.Timestamp = open.last.Time
		entry.Message = lines[0]
		if len(lines) > 1 {
			entry.SetField("stack_trace", strings.Join(lines[1:], "\n"))
			entry.SetField("multiline", true)
		}
	}
	entry.Raw = raw
	if wasCut {
		open.origin.Apply(entry)
	}
	if j.masker != nil {
		// Only the format knows where in its lines the sign-in name stands.
		var named *parser.NamedValues
		if own, ok := j.parser.(parser.SignInMasker); ok {
			var cutLines []parser.CutLine
			if j.hasNamed && (open.cutLine != "" || len(text) < len(full)) {
				cutLines = laterCutLines(full, text, open.cutLine, open.cutLineIdx)
			}
			named = own.MaskSignIn(entry, text, whole, cutLines...)
		}
		wasCut = maskEntry(j.masker, entry, left) || wasCut
		named.Hide(j.masker, entry, MaxEntryBytes)
	}
	if open.hideAll {
		entry.Raw, entry.Message, entry.Fields = privacy.Secret, privacy.Secret, map[string]any{}
	}
	entry.FilePath = validText(open.last.FilePath)
	pos := open.last.Position
	entry.Position = &pos
	return joined{entry: entry, unparsed: err != nil, why: err, cut: wasCut}
}

// laterCutLines returns the uncut text of any continuation line in text that was cut
// either when read (cutLine at 0-based line index cutLineIdx) or when full was shortened to text.
func laterCutLines(full, text, cutLine string, cutLineIdx int) []parser.CutLine {
	lastNL := strings.LastIndexByte(text, '\n')
	if lastNL < 0 {
		return nil
	}
	lastIdx := strings.Count(text[:lastNL+1], "\n")
	var out []parser.CutLine
	if cutLine != "" && cutLineIdx > 0 && cutLineIdx <= lastIdx {
		out = append(out, parser.CutLine{Index: cutLineIdx, Text: cutLine})
	}
	if len(text) < len(full) && full[len(text)] != '\n' && lastNL+1 < len(text) {
		if cutLine == "" || lastIdx != cutLineIdx {
			wholeLast, _, _ := strings.Cut(full[lastNL+1:], "\n")
			out = append(out, parser.CutLine{Index: lastIdx, Text: wholeLast})
		}
	}
	return out
}

// maskEntry masks every text that came from the log, but not the mark on cut text.
// left is the number of bytes cut before. It reports whether it had to cut text itself.
func maskEntry(m *privacy.Masker, entry *models.LogEntry, left int64) bool {
	cut := false
	mask := func(text string) string {
		body := text
		if left > 0 {
			body = strings.TrimSuffix(text, cutMark(left))
		}
		before := left
		marked := len(body) < len(text)
		if !marked {
			before = 0
		}
		body = m.MaskText(body)
		if !marked && len(body) <= MaxEntryBytes {
			return body
		}
		cut = cut || len(body) > MaxEntryBytes // a placeholder can be longer than what it replaces
		body, _ = limitText(body, before)
		return body
	}

	sameText := entry.Message == entry.Raw
	privacy.MaskRemoteUser(entry.Fields, &entry.Raw, &entry.Message)
	raw := entry.Raw
	entry.Raw = mask(raw)
	if sameText {
		entry.Message = entry.Raw
	} else {
		entry.Message = mask(entry.Message)
	}
	trace, hasTrace := entry.Fields["stack_trace"].(string)
	var maskedTrace string
	if hasTrace {
		delete(entry.Fields, "stack_trace")
		maskedTrace = maskTrace(m, mask, raw, entry.Raw, trace)
	}
	entry.Fields = m.MaskFields(entry.Fields)
	if hasTrace {
		entry.SetField("stack_trace", maskedTrace)
	}
	entry.Labels = m.MaskLabels(entry.Labels)
	return cut
}

// maskTrace masks the lines of the trace. A value that starts before them is hidden in
// them only when the whole text is masked: then only the last lines that both ways mask
// alike are kept.
func maskTrace(m *privacy.Masker, mask func(string) string, raw, maskedRaw, trace string) string {
	masked := mask(trace)
	head, tail, more := strings.Cut(raw, "\n")
	// A parser can keep several lines before the trace.
	if before, ok := strings.CutSuffix(raw, "\n"+trace); ok {
		head, tail, more = before, trace, true
	}
	if !more {
		return masked
	}
	// Compared without the length limit, which mask applies to the parts and the whole apart.
	whole, apart := maskedRaw, masked
	if strings.HasSuffix(whole, cutMarkEnd) {
		whole = m.MaskText(raw)
	}
	if trace != tail || strings.HasSuffix(apart, cutMarkEnd) {
		apart = m.MaskText(tail)
	}
	if whole == m.MaskText(head)+"\n"+apart {
		return masked
	}
	// A parser that took something off the lines leaves nothing to compare.
	if trace != tail {
		return privacy.Secret
	}
	a, b := strings.Split(maskedRaw, "\n"), strings.Split(masked, "\n")
	same := 0
	for same < min(len(a), len(b)) && a[len(a)-1-same] == b[len(b)-1-same] {
		same++
	}
	if same == 0 {
		return privacy.Secret
	}
	return strings.Join(a[len(a)-same:], "\n")
}

// validText replaces bytes that are not UTF-8, which cannot be sent.
func validText(text string) string {
	return strings.ToValidUTF8(text, "\uFFFD")
}

// limitText cuts text to MaxEntryBytes at a character and marks the cut.
// left is the number of bytes that were left out before.
func limitText(text string, left int64) (string, bool) {
	if left == 0 && len(text) <= MaxEntryBytes {
		return text, false
	}
	if room := MaxEntryBytes - cutMarkBytes; len(text) > room {
		end := room
		for end > 0 && !utf8.RuneStart(text[end]) {
			end--
		}
		left += int64(len(text) - end)
		text = text[:end]
	}
	return text + cutMark(left), true
}

const cutMarkEnd = " bytes left out]"

func cutMark(left int64) string {
	return fmt.Sprintf(" [cut by blazelog: %d"+cutMarkEnd, left)
}
