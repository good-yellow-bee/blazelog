package parser

import (
	"encoding/json"
	"regexp"
	"strings"

	"github.com/good-yellow-bee/blazelog/internal/models"
	"github.com/good-yellow-bee/blazelog/internal/privacy"
)

// NamedValues are the values in an entry that the user's formats name as a sign-in name,
// a secret or customer data.
type NamedValues struct {
	raw, message namedText
	fields       map[string]namedText
	// groups are the values that a pattern found in a JSON line.
	groups []namedValue
}

type namedText struct {
	text  string // before any masking
	spans []privacy.Span
}

type namedValue struct{ text, with string }

type namedGroup struct {
	index int
	with  string
}

// match is a format that knows a line, and where the groups of its pattern stand in it.
type match struct {
	*CustomParser
	loc []int
}

func (p *CustomParser) match(line string) match {
	if p.config.JSONMode {
		return match{p, nil}
	}
	return match{p, p.regex.FindStringSubmatchIndex(line)}
}

// reads tells whether Parse takes the line that the format matches.
func (m match) reads(line string) bool {
	if m.loc == nil {
		_, err := m.Parse(line)
		return err == nil
	}
	group, ok := m.groupNames[m.config.TimestampField]
	if !ok || m.loc[2*group] < 0 {
		return true
	}
	at := line[m.loc[2*group]:m.loc[2*group+1]]
	_, err := m.parseLocal(m.config.TimestampFormat, at)
	return at == "" || err == nil
}

// placeholderOf returns what stands for the value of a group or key with this name, or "".
func placeholderOf(name string) string {
	if name == "remote_user" {
		return privacy.Name
	}
	if privacy.IsSecretKey(name) {
		return privacy.Secret
	}
	return privacy.PersonalPlaceholder(name)
}

// findNamed looks for the values of every format in the entry as it was read, so that no
// format changes what another one finds. text is the entry without the mark on cut text,
// whole its first line before it was cut.
func findNamed(entry *models.LogEntry, text, whole string, formats []match) *NamedValues {
	first, _, _ := strings.Cut(entry.Raw, "\n")
	end := min(len(first), len(text))
	var spans []privacy.Span
	hasJSON := false
	for _, p := range formats {
		if p.config.JSONMode {
			hasJSON = true
			continue
		}
		spans = p.appendNamed(spans, first, p.loc, end)
		if whole != first {
			// A cut line may no longer show the pattern what it holds.
			spans = p.appendNamed(spans, whole, p.match(whole).loc, end)
		}
	}

	found := &NamedValues{fields: map[string]namedText{}}
	var message []privacy.Span
	if hasJSON {
		for _, s := range spans {
			found.groups = append(found.groups, namedValue{jsonText(first[s.From:s.To]), s.With})
		}
		spans = append(spans, signInSpans(text)...)
		if whole != first {
			spans = append(spans, clipSpans(signInSpans(whole), 0, end)...)
		}
		mark := entry.Raw[len(text):]
		message = signInSpans(strings.TrimSuffix(entry.Message, mark))
		if trace, ok := entry.Fields["stack_trace"].(string); ok {
			found.addField("stack_trace", trace, signInSpans(strings.TrimSuffix(trace, mark)))
		}
		for _, p := range formats {
			// A message taken from a key has lost the name that would mask it.
			value, ok := entry.Fields[p.config.MessageField].(string)
			if ok && p.config.JSONMode && p.messageAs != "" && value == entry.Message && isSignIn(value) {
				message = append(message, privacy.Span{To: len(value), With: p.messageAs})
			}
		}
	}

	if len(spans) > 0 {
		message = append(message, found.fromLine(entry, first, spans, formats)...)
	}
	found.raw = namedText{entry.Raw, spans}
	found.message = namedText{entry.Message, message}
	if len(spans) == 0 && len(message) == 0 && len(found.fields) == 0 {
		return nil
	}
	return found
}

// fromLine adds the parts of the spans of the first line that its groups hold, and returns
// those in the message.
func (v *NamedValues) fromLine(entry *models.LogEntry, first string, spans []privacy.Span, formats []match) []privacy.Span {
	var message []privacy.Span
	placed := entry.Message == ""
	// The message of a rejected line is the whole first line.
	if entry.Message == first {
		message, placed = clipSpans(spans, 0, len(first)), true
	}
	for _, p := range formats {
		if p.loc == nil {
			continue
		}
		for name, group := range p.groupNames {
			from, to := p.loc[2*group], p.loc[2*group+1]
			if from < 0 {
				continue
			}
			if entry.Fields[name] == first[from:to] {
				v.addField(name, first[from:to], clipSpans(spans, from, to))
			}
			if name == p.config.MessageField && entry.Message == first[from:to] {
				message, placed = append(message, clipSpans(spans, from, to)...), true
			}
		}
	}
	if placed {
		return message
	}
	// Another parser took the message from the line.
	for from := 0; ; from++ {
		i := strings.Index(first[from:], entry.Message)
		if i < 0 {
			return message
		}
		from += i
		for _, s := range spans {
			if s.From >= from && s.To <= from+len(entry.Message) {
				message = append(message, privacy.Span{From: s.From - from, To: s.To - from, With: s.With})
			}
		}
	}
}

func (v *NamedValues) addField(name, text string, spans []privacy.Span) {
	if len(spans) > 0 {
		v.fields[name] = namedText{text, append(v.fields[name].spans, spans...)}
	}
}

// Hide replaces the values in the entry after it was masked. Nothing that is masked
// already comes back, and no text grows over limit.
func (v *NamedValues) Hide(m *privacy.Masker, entry *models.LogEntry, limit int) {
	if v == nil {
		return
	}
	entry.Raw = v.raw.hide(m, entry.Raw, limit)
	entry.Message = v.message.hide(m, entry.Message, limit)
	for name, field := range v.fields {
		if text, ok := entry.Fields[name].(string); ok {
			entry.Fields[name] = field.hide(m, text, limit)
		}
	}
	for _, value := range v.groups {
		hideEqual(entry.Fields, m.MaskText(value.text), value.with)
	}
}

func (t namedText) hide(m *privacy.Masker, masked string, limit int) string {
	hidden := m.HideSpans(t.text, masked, t.spans)
	if len(hidden) <= limit {
		return hidden
	}
	for i := range t.spans {
		t.spans[i].With = ""
	}
	return m.HideSpans(t.text, masked, t.spans)
}

// hideEqual replaces the texts at any depth of a JSON line that are the value.
func hideEqual(value any, text, with string) {
	switch v := value.(type) {
	case map[string]any:
		for key, item := range v {
			if item == text {
				v[key] = with
			} else {
				hideEqual(item, text, with)
			}
		}
	case []any:
		for i, item := range v {
			if item == text {
				v[i] = with
			} else {
				hideEqual(item, text, with)
			}
		}
	}
}

// jsonText returns the text that a part of a JSON line stands for. A group can take the
// quotes and brackets around it, too.
func jsonText(raw string) string {
	raw = strings.Trim(raw, `"{}[],`)
	var text string
	if !strings.Contains(raw, `\`) || json.Unmarshal([]byte(`"`+raw+`"`), &text) != nil {
		return raw
	}
	return text
}

// appendNamed adds the values of the named groups that begin before end.
func (p *CustomParser) appendNamed(spans []privacy.Span, line string, loc []int, end int) []privacy.Span {
	if loc == nil {
		return spans
	}
	for _, group := range p.named {
		from, to := loc[2*group.index], loc[2*group.index+1]
		if from >= 0 && from < end && isSignIn(line[from:to]) {
			spans = append(spans, privacy.Span{From: from, To: min(to, end), With: group.with})
		}
	}
	return spans
}

// reCutSignIn is reJSONSignIn for a text that can end inside the name.
var reCutSignIn = regexp.MustCompile(`"remote_user"\s*:\s*(?:"((?:[^"\\]|\\.)*)(?:"|\\?$)|(-?\d[\d.eE+-]*))`)

// signInSpans returns the sign-in names in the text of a JSON line.
func signInSpans(text string) []privacy.Span {
	var spans []privacy.Span
	for _, m := range reCutSignIn.FindAllStringSubmatchIndex(text, -1) {
		if m[4] >= 0 {
			spans = append(spans, privacy.Span{From: m[4], To: m[5], With: `"` + privacy.Name + `"`})
		} else if isSignIn(text[m[2]:m[3]]) {
			spans = append(spans, privacy.Span{From: m[2], To: m[3], With: privacy.Name})
		}
	}
	return spans
}

// clipSpans returns the parts of the spans between from and to, counted from from.
func clipSpans(spans []privacy.Span, from, to int) []privacy.Span {
	var clipped []privacy.Span
	for _, s := range spans {
		if start, end := max(s.From, from), min(s.To, to); start < end {
			clipped = append(clipped, privacy.Span{From: start - from, To: end - from, With: s.With})
		}
	}
	return clipped
}
