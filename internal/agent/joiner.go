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
)

// joiner turns the lines of one source into entries. Lines of different files never mix.
type joiner struct {
	parser parser.Parser
	multi  parser.MultiLineParser // nil when each line is an entry
	masker *privacy.Masker        // nil when masking is disabled for this source
	open   map[position.FileID]*openEntry
}

type openEntry struct {
	lines []string
	bytes int
	cut   int64
	last  tailer.Line
}

// joined is a complete entry.
type joined struct {
	entry    *models.LogEntry
	unparsed bool
	cut      bool
}

func newJoiner(p parser.Parser, m *privacy.Masker) *joiner {
	multi, _ := p.(parser.MultiLineParser)
	return &joiner{parser: p, multi: multi, masker: m, open: make(map[position.FileID]*openEntry)}
}

// add takes the next line and returns the entry it completes, if any.
func (j *joiner) add(line tailer.Line) []joined {
	id := line.Position.File
	if line.Quiet {
		return j.close(id)
	}

	open := j.open[id] // always nil when each line is an entry
	text := validText(line.Text)
	starts := text != "" && j.multi != nil && j.multi.IsStartOfEntry(text)
	if open == nil && !starts {
		if text == "" {
			return nil
		}
		return []joined{j.entry(&openEntry{lines: []string{text}, bytes: len(text), cut: line.Cut, last: line})}
	}

	var done []joined
	if starts {
		done = j.close(id)
		open = &openEntry{}
		j.open[id] = open
	}
	open.add(text, line)
	return done
}

// add appends a line, as long as the entry has room.
func (o *openEntry) add(text string, line tailer.Line) {
	o.last = line
	o.cut += line.Cut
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

// closeAll returns the entries that are still open.
func (j *joiner) closeAll() []joined {
	var done []joined
	for id := range j.open {
		done = append(done, j.close(id)...)
	}
	return done
}

func (j *joiner) entry(open *openEntry) joined {
	uncutRaw := strings.TrimRight(strings.Join(open.lines, "\n"), "\n")
	lines := strings.Split(uncutRaw, "\n")

	var entry *models.LogEntry
	var err error
	if len(lines) > 1 && j.multi != nil {
		entry, err = j.multi.ParseMultiLine(lines)
	} else {
		entry, err = j.parser.Parse(uncutRaw)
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

	raw := uncutRaw
	if j.masker != nil {
		origMsg := entry.Message
		entry.Message = j.masker.MaskText(entry.Message)
		if len(entry.Fields) > 0 {
			entry.Fields = j.masker.MaskFields(entry.Fields)
		}
		if len(entry.Labels) > 0 {
			entry.Labels = j.masker.MaskLabels(entry.Labels)
		}
		if raw == origMsg {
			raw = entry.Message
		} else {
			raw = j.masker.MaskText(raw)
		}
	}

	raw, wasCut := limitText(raw, open.cut)
	if wasCut {
		if trace, ok := entry.Fields["stack_trace"].(string); ok && trace != "" {
			if len(entry.Message) > MaxEntryBytes {
				entry.Message, _ = limitText(entry.Message, 0)
			}
			traceCut := open.cut
			if traceCut == 0 && len(trace) <= MaxEntryBytes {
				if diff := len(uncutRaw) - len(raw); diff > 0 {
					traceCut = int64(diff)
				} else {
					traceCut = 1
				}
			}
			entry.Fields["stack_trace"], _ = limitText(trace, traceCut)
		} else {
			msgCut := open.cut
			if msgCut == 0 && len(entry.Message) <= MaxEntryBytes {
				if diff := len(uncutRaw) - len(raw); diff > 0 {
					msgCut = int64(diff)
				} else {
					msgCut = 1
				}
			}
			entry.Message, _ = limitText(entry.Message, msgCut)
		}
	}
	entry.Raw = raw
	entry.FilePath = validText(open.last.FilePath)
	pos := open.last.Position
	entry.Position = &pos
	return joined{entry: entry, unparsed: err != nil, cut: wasCut}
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

func cutMark(left int64) string {
	return fmt.Sprintf(" [cut by blazelog: %d bytes left out]", left)
}
