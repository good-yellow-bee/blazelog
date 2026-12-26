package agent

import (
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode"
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
	parser parser.Parser
	multi  parser.MultiLineParser // nil when each line is an entry
	masker *privacy.Masker        // nil when masking is disabled for this source
	open   map[position.FileID]*openEntry
	// half holds, per file, the end of a line whose rest is still to come.
	half map[position.FileID]string
}

type openEntry struct {
	// origin sees every line, also those left out of lines.
	origin parser.Origin
	lines  []string
	bytes  int
	cut    int64
	last   tailer.Line
	// hidden are the starts of lines that continue a value of what came before them.
	hidden []string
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
	return &joiner{parser: p, multi: multi, masker: m, open: make(map[position.FileID]*openEntry), half: make(map[position.FileID]string)}
}

// add takes the next line and returns the entry it completes, if any.
func (j *joiner) add(line *tailer.Line) []joined {
	id := line.Position.File
	if line.Quiet {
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
	var crossed string
	if j.masker != nil {
		crossed = j.crossed(id, text, line.Partial)
	}
	if open == nil && !starts {
		if text == "" && line.Cut == 0 {
			return nil
		}
		single := &openEntry{}
		single.hide(crossed)
		single.add(text, line)
		return []joined{j.entry(single)}
	}

	var done []joined
	if starts {
		done = j.close(id)
		open = &openEntry{}
		j.open[id] = open
	}
	open.add(text, line)
	open.hide(crossed)
	return done
}

// halfBytes is how much of an unfinished line is kept to mask its rest with.
const halfBytes = 1024

// crossed remembers the end of an unfinished line and returns how the next part of it
// begins, if that continues a value that is masked with what came before.
func (j *joiner) crossed(id position.FileID, text string, partial bool) string {
	before, continued := j.half[id]
	delete(j.half, id)
	if partial {
		kept := before + text
		from := max(0, len(kept)-halfBytes)
		for from < len(kept) && !utf8.RuneStart(kept[from]) {
			from++
		}
		j.half[id] = strings.Clone(kept[from:]) // not the whole line behind it
	}
	if !continued || text == "" {
		return ""
	}
	whole, head, alone := j.masker.MaskText(before+text), j.masker.MaskText(before), j.masker.MaskText(text)
	if whole == head+alone {
		return ""
	}
	same := 0
	for same < min(len(whole), len(alone)) && whole[len(whole)-1-same] == alone[len(alone)-1-same] {
		same++
	}
	for same > 0 && !utf8.RuneStart(alone[len(alone)-same]) {
		same--
	}
	return alone[:len(alone)-same]
}

func (o *openEntry) hide(start string) {
	if start != "" {
		o.hidden = append(o.hidden, start)
	}
}

// hideCrossed hides them in the texts of the masked entry, and reports whether it had to
// cut one. A text that shows words of one in another form is hidden whole, and so is all
// of an entry of a format that takes parts of words by their place.
func hideCrossed(entry *models.LogEntry, hidden []string, placed bool, left int64) bool {
	if len(hidden) == 0 {
		return false
	}
	if placed {
		entry.Raw, entry.Message, entry.Fields = privacy.Secret, privacy.Secret, map[string]any{}
		return false
	}
	cut := false
	hide := func(text string) string {
		for _, start := range hidden {
			words := strings.FieldsFunc(placeholders.Replace(start), notInWord)
			text = strings.ReplaceAll(text, start, privacy.Secret)
			if slices.ContainsFunc(strings.FieldsFunc(text, notInWord), func(word string) bool {
				return slices.Contains(words, word)
			}) {
				return privacy.Secret
			}
		}
		if len(text) > MaxEntryBytes {
			cut = true
			text, _ = limitText(strings.TrimSuffix(text, cutMark(left)), left)
		}
		return text
	}
	var walk func(value any) any
	walk = func(value any) any {
		switch v := value.(type) {
		case string:
			return hide(v)
		case map[string]any:
			for key, item := range v {
				v[key] = walk(item)
			}
		case []any:
			for i, item := range v {
				v[i] = walk(item)
			}
		}
		return value
	}
	entry.Raw, entry.Message = hide(entry.Raw), hide(entry.Message)
	walk(entry.Fields)
	return cut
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
func (o *openEntry) add(text string, line *tailer.Line) {
	o.last = *line
	o.cut += line.Cut
	o.origin.Add(text, line.Cut > 0)
	if o.bytes > MaxEntryBytes {
		o.cut += int64(len(text)) + 1
		return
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
	left := open.cut
	uncut := text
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
		own, ok := j.parser.(parser.SignInMasker)
		var before map[string]string
		if ok {
			before = textsOf(entry)
			own.MaskSignIn(entry, uncut, privacy.Name)
			dropUnchanged(before, textsOf(entry))
			// With raw changed, the trace may no longer be seen to continue a value of it.
			if _, hasTrace := entry.Fields["stack_trace"].(string); hasTrace && before["raw"] != "" {
				before["field stack_trace"] = before["raw"]
			}
		}
		wasCut = maskEntry(j.masker, entry, left) || wasCut
		keepHidden(j.masker, entry, before)
	}
	// A format of the user, also one auto picks, takes parts of words by their place, and
	// auto can decode or cut a value into a form that no longer matches what was read.
	_, placed := j.parser.(parser.SignInMasker)
	wasCut = hideCrossed(entry, open.hidden, placed, left) || wasCut
	entry.FilePath = validText(open.last.FilePath)
	pos := open.last.Position
	entry.Position = &pos
	return joined{entry: entry, unparsed: err != nil, why: err, cut: wasCut}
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
	trace, hasTrace := entry.Fields["stack_trace"].(string)
	var maskedTrace string
	if hasTrace {
		delete(entry.Fields, "stack_trace")
		maskedTrace = maskTrace(m, mask, raw, entry.Raw, trace)
	}
	if sameText {
		entry.Message = entry.Raw
	} else {
		entry.Message = mask(entry.Message)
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
	if strings.HasSuffix(whole, parser.CutMarkEnd) {
		whole = m.MaskText(raw)
	}
	if trace != tail || strings.HasSuffix(apart, parser.CutMarkEnd) {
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

// textsOf returns the texts of an entry: raw, message and the text fields.
func textsOf(entry *models.LogEntry) map[string]string {
	texts := map[string]string{"raw": entry.Raw, "message": entry.Message}
	for key, value := range entry.Fields {
		if text, ok := value.(string); ok {
			texts["field "+key] = text
		}
	}
	return texts
}

func dropUnchanged(before, after map[string]string) {
	for key, text := range before {
		if after[key] == text {
			delete(before, key)
		}
	}
}

// keepHidden guards the texts the parser changed before they were masked. A placeholder
// can take from a rule what it needs to see the rest of a secret: a text that shows a
// word the rules would have hidden in the original is hidden whole.
func keepHidden(m *privacy.Masker, entry *models.LogEntry, original map[string]string) {
	now := textsOf(entry)
	for key, text := range original {
		if showsOnly(now[key], m.MaskText(text)) {
			continue
		}
		switch key {
		case "raw":
			entry.Raw = privacy.Secret
		case "message":
			entry.Message = privacy.Secret
		default:
			entry.Fields[strings.TrimPrefix(key, "field ")] = privacy.Secret
		}
	}
}

var placeholderList = []string{privacy.Email, privacy.IP, privacy.Token, privacy.Secret, privacy.Card,
	privacy.Name, privacy.Address, privacy.Phone, privacy.Order, privacy.Query}

var placeholders = func() *strings.Replacer {
	pairs := make([]string, 0, 2*len(placeholderList))
	for _, p := range placeholderList {
		pairs = append(pairs, p, " ")
	}
	return strings.NewReplacer(pairs...)
}()

// beginsOne reports whether word begins one of the words still allowed.
func beginsOne(left map[string]int, word string) bool {
	for whole, n := range left {
		if n > 0 && strings.HasPrefix(whole, word) {
			return true
		}
	}
	return false
}

// showsOnly reports whether each word of text, placeholders aside, is in allowed at
// least as often. The mark on cut text is not compared.
func showsOnly(text, allowed string) bool {
	cut := strings.HasSuffix(text, parser.CutMarkEnd)
	if cut {
		if i := strings.LastIndex(text, parser.CutMark); i >= 0 {
			text = text[:i]
		}
	}
	left := map[string]int{}
	// A placeholder's word allows nothing.
	for _, word := range strings.FieldsFunc(placeholders.Replace(allowed), notInWord) {
		left[word]++
	}
	// The cut can end inside a placeholder, or inside a word.
	if i := strings.LastIndexByte(text, '['); cut && i >= 0 && slices.ContainsFunc(placeholderList, func(p string) bool {
		return strings.HasPrefix(p, text[i:])
	}) {
		text = text[:i]
	}
	words := strings.FieldsFunc(placeholders.Replace(text), notInWord)
	for n, word := range words {
		if left[word] == 0 {
			if cut && n == len(words)-1 && strings.HasSuffix(text, word) && beginsOne(left, word) {
				continue
			}
			return false
		}
		left[word]--
	}
	return true
}

func notInWord(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) }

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

func cutMark(left int64) string {
	return fmt.Sprintf(parser.CutMark+"%d"+parser.CutMarkEnd, left)
}
