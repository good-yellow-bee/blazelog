package parser

import (
	"context"
	"errors"
	"strings"

	"github.com/good-yellow-bee/blazelog/internal/models"
	"github.com/good-yellow-bee/blazelog/internal/privacy"
)

// autoParser picks the parser for each entry by its first line.
type autoParser struct {
	parsers []Parser
}

func newAutoParser(opts *Options) Parser {
	p := &autoParser{}
	for _, registered := range DefaultRegistry.All() {
		if member, ok := New(registered.Name(), opts); ok {
			if magento, isMagento := member.(*MagentoParser); isMagento {
				magento.utc = false // it also reads the lines of other shops
			}
			p.parsers = append(p.parsers, member)
		}
	}
	return p
}

// Parse parses a single line.
func (p *autoParser) Parse(line string) (*models.LogEntry, error) {
	return p.ParseWithContext(context.Background(), line)
}

// ParseWithContext parses a single line with context support.
func (p *autoParser) ParseWithContext(ctx context.Context, line string) (*models.LogEntry, error) {
	rejected := ErrInvalidFormat
	for _, member := range p.parsers {
		if member.CanParse(line) {
			entry, err := member.ParseWithContext(ctx, line)
			if err == nil {
				return entry, nil
			}
			if errors.Is(err, ErrTimestamp) {
				rejected = err
			}
		}
	}
	return nil, rejected
}

// MaskSignIn asks the format that reads the line, then the others that match it, until one
// finds the name. The values to hide are those of every format that matches the line, also
// only before it was cut.
func (p *autoParser) MaskSignIn(entry *models.LogEntry, text, whole string, cutLines ...CutLine) *NamedValues {
	line := entry.Raw
	first, _, _ := strings.Cut(line, "\n")
	hasMore := len(first) < len(text)
	var matching, naming []match
	var multiline []*CustomParser
	for _, member := range p.parsers {
		custom, ok := member.(*CustomParser)
		if !ok {
			continue
		}
		if hasMore && !custom.config.JSONMode && len(custom.named) > 0 {
			multiline = append(multiline, custom)
		}
		m := custom.match(first)
		if m.loc != nil || custom.config.JSONMode && custom.CanParse(first) {
			matching = append(matching, m)
			naming = append(naming, m)
		} else if whole != first && custom.CanParse(whole) {
			naming = append(naming, m)
		}
	}
	named := findNamed(entry, text, whole, naming, multiline, cutLines)
	if len(matching) > 1 {
		// First the one that reads it: another may match the line and reject its time.
		for _, m := range matching {
			if m.reads(first) {
				m.maskSignIn(entry, line, privacy.Name)
				break
			}
		}
	}
	for _, m := range matching {
		if entry.Raw != line {
			break
		}
		m.maskSignIn(entry, line, privacy.Name)
	}
	return named
}

// Name returns the parser name.
func (p *autoParser) Name() string { return "auto" }

// Type returns the type of lines no parser knows.
func (p *autoParser) Type() models.LogType { return models.LogTypeUnknown }

// CanParse returns true if any parser knows the line.
func (p *autoParser) CanParse(line string) bool {
	for _, member := range p.parsers {
		if member.CanParse(line) {
			return true
		}
	}
	return false
}

// IsStartOfEntry returns true if the line begins an entry of any format.
func (p *autoParser) IsStartOfEntry(line string) bool {
	for _, member := range p.parsers {
		if multi, ok := member.(MultiLineParser); ok {
			// A start pattern of the user may fit the lines of other formats.
			if multi.IsStartOfEntry(line) && (member.Type() != models.LogTypeCustom || member.CanParse(line)) {
				return true
			}
		} else if member.CanParse(line) {
			return true
		}
	}
	return false
}

// startsAfter asks the parser of the open entry.
func (p *autoParser) startsAfter(first, line string, starts bool) bool {
	return p.after(first)(line, starts)
}

// after picks the parser of the entry that begins with first and returns its answer for
// each following line.
func (p *autoParser) after(first string) func(line string, starts bool) bool {
	for _, member := range p.parsers {
		if member.CanParse(first) {
			if c, ok := member.(contextual); ok {
				return func(line string, starts bool) bool { return c.startsAfter(first, line, starts) }
			}
			return func(_ string, starts bool) bool { return starts }
		}
	}
	always := !p.IsStartOfEntry(first) || accessStart.MatchString(first)
	return func(_ string, starts bool) bool { return starts || always }
}

// ParseMultiLine parses the lines of one entry.
func (p *autoParser) ParseMultiLine(lines []string) (*models.LogEntry, error) {
	if len(lines) == 0 {
		return nil, ErrEmptyLine
	}
	rejected := ErrInvalidFormat
	for _, member := range p.parsers {
		multi, ok := member.(MultiLineParser)
		if ok && multi.CanParse(lines[0]) {
			entry, err := multi.ParseMultiLine(lines)
			if err == nil {
				return entry, nil
			}
			if errors.Is(err, ErrTimestamp) {
				rejected = err
			}
		}
	}
	return nil, rejected
}
