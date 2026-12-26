package parser

import (
	"encoding/json"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/good-yellow-bee/blazelog/internal/models"
	"github.com/good-yellow-bee/blazelog/internal/privacy"
)

// NamedValues are the values in an entry that the user's formats name as a sign-in name,
// a secret or customer data.
type NamedValues struct {
	raw, message namedText
	// fields has the shape of the fields of the entry, with a namedText for each text and
	// the placeholder for each number that holds a value.
	fields map[string]any
}

type namedText struct {
	text  string // before any masking
	spans []privacy.Span
}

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

// names tells whether the group itself is a value to hide.
func (m match) names(index int) bool {
	return slices.ContainsFunc(m.named, func(g namedGroup) bool { return g.index == index })
}

// took tells whether the field is the text of a group in the line.
func (m match) took(field string, value any, line string) bool {
	group, ok := m.groupNames[field]
	return ok && m.loc != nil && m.loc[2*group] >= 0 && value == line[m.loc[2*group]:m.loc[2*group+1]]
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
	var groups []privacy.Span
	hasJSON := false
	for _, p := range formats {
		if p.config.JSONMode {
			hasJSON = true
			continue
		}
		groups = p.appendNamed(groups, first, p.loc, end)
		if whole != first {
			// A cut line may no longer show the pattern what it holds.
			groups = p.appendNamed(groups, whole, p.match(whole).loc, end)
		}
	}

	found := &NamedValues{}
	spans := groups
	var message []privacy.Span
	// The sign-in names of a JSON line are masked already, unless it was cut or another
	// format took a part of it.
	if hasJSON && (len(formats) > 1 || whole != first || entry.Raw != text) {
		spans = append(spans, signInSpans(text)...)
		if whole != first {
			spans = append(spans, clipSpans(signInSpans(whole), 0, end)...)
		}
		mark := entry.Raw[len(text):]
		message = signInSpans(strings.TrimSuffix(entry.Message, mark))
		if trace, ok := entry.Fields["stack_trace"].(string); ok {
			found.addField("stack_trace", trace, signInSpans(strings.TrimSuffix(trace, mark)))
		}
	}
	if hasJSON {
		for _, p := range formats {
			// A message taken from a key has lost the name that would mask it.
			value, ok := entry.Fields[p.config.MessageField].(string)
			if ok && p.config.JSONMode && p.messageAs != "" && value == entry.Message && isSignIn(value) {
				message = append(message, privacy.Span{To: len(value), With: p.messageAs})
			}
		}
	}

	if len(spans) > 0 {
		inGroups, placed := found.fromGroups(entry, first, spans, formats)
		message = append(message, inGroups...)
		if len(groups) > 0 {
			found.fromOthers(entry, namedText{first, groups}, formats)
			if !placed {
				message = append(message, namedText{first, groups}.locate(entry.Message)...)
			}
		}
	}
	found.raw = namedText{entry.Raw, spans}
	found.message = namedText{entry.Message, message}
	if len(spans) == 0 && len(message) == 0 && len(found.fields) == 0 {
		return nil
	}
	return found
}

// fromGroups adds the fields that groups took from the first line, with the parts of the
// spans in them. It returns those in the message, and whether a group or the line is its text.
func (v *NamedValues) fromGroups(entry *models.LogEntry, first string, spans []privacy.Span, formats []match) ([]privacy.Span, bool) {
	var message []privacy.Span
	placed := false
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
			// A field that is masked by its own name has nothing left to hide.
			if text, ok := entry.Fields[name].(string); ok && text == first[from:to] && !p.names(group) {
				v.addField(name, text, clipSpans(spans, from, to))
			}
			if name == p.config.MessageField && entry.Message == first[from:to] {
				message, placed = append(message, clipSpans(spans, from, to)...), true
			}
		}
	}
	return message, placed
}

func (v *NamedValues) addField(name, text string, spans []privacy.Span) {
	if len(spans) == 0 {
		return
	}
	field, _ := v.fields[name].(namedText)
	v.setField(name, namedText{text, append(field.spans, spans...)})
}

func (v *NamedValues) setField(name string, places any) {
	if v.fields == nil {
		v.fields = map[string]any{}
	}
	v.fields[name] = places
}

// fromOthers adds the fields that JSON or another parser took from the line.
func (v *NamedValues) fromOthers(entry *models.LogEntry, line namedText, formats []match) {
	for name, value := range entry.Fields {
		if name == "stack_trace" || slices.ContainsFunc(formats, func(p match) bool { return p.took(name, value, line.text) }) {
			continue
		}
		if places := line.places(value); places != nil {
			v.setField(name, places)
		}
	}
}

// places returns what to hide in a value from the line, in the shape of NamedValues.fields.
func (t namedText) places(value any) any {
	switch v := value.(type) {
	case string:
		if spans := t.locate(v); len(spans) > 0 {
			return namedText{v, spans}
		}
	case float64:
		for _, s := range t.spans {
			n, err := strconv.ParseFloat(strings.Trim(t.text[s.From:s.To], `"}], `), 64)
			if err == nil && n == v {
				return s.With
			}
		}
	case map[string]any:
		places := map[string]any{}
		for key, item := range v {
			if inner := t.places(item); inner != nil {
				places[key] = inner
			}
		}
		if len(places) > 0 {
			return places
		}
	case []any:
		places := make([]any, len(v))
		found := false
		for i, item := range v {
			places[i] = t.places(item)
			found = found || places[i] != nil
		}
		if found {
			return places
		}
	}
	return nil
}

// locate returns the parts of the spans in part, a text that was taken from t.
func (t namedText) locate(part string) []privacy.Span {
	if part == "" {
		return nil
	}
	var spans []privacy.Span
	for _, s := range t.spans {
		for at := max(0, s.From-len(part)+1); at < s.To; at++ {
			i := strings.Index(t.text[at:min(len(t.text), s.To+len(part)-1)], part)
			if i < 0 {
				break
			}
			at += i
			covered := at >= s.From && at+len(part) <= s.To
			// A short text can stand in a longer value by chance.
			if !covered || len(part) == s.To-s.From || strings.Count(t.text, part) == 1 {
				spans = append(spans, clipSpans([]privacy.Span{s}, at, at+len(part))...)
			}
			if covered {
				break
			}
		}

		raw := t.text[s.From:s.To]
		value := jsonText(raw)
		// A text that is not in the line was decoded or put together.
		if strings.Contains(part, value) && (value != raw || !strings.Contains(t.text, part)) {
			for at := 0; ; at += len(value) {
				i := strings.Index(part[at:], value)
				if i < 0 {
					break
				}
				at += i
				spans = append(spans, privacy.Span{From: at, To: at + len(value), With: s.With})
			}
		}
	}
	return spans
}

// Hide replaces the values in the entry after it was masked. Nothing that is masked
// already comes back, and no text grows over limit.
func (v *NamedValues) Hide(m *privacy.Masker, entry *models.LogEntry, limit int) {
	if v == nil {
		return
	}
	entry.Raw = v.raw.hide(m, entry.Raw, limit)
	entry.Message = v.message.hide(m, entry.Message, limit)
	hidePlaces(m, entry.Fields, v.fields, limit)
}

// hidePlaces returns the masked value without what stands in the places.
func hidePlaces(m *privacy.Masker, value, places any, limit int) any {
	switch p := places.(type) {
	case namedText:
		if text, ok := value.(string); ok {
			return p.hide(m, text, limit)
		}
	case string:
		if _, ok := value.(float64); ok {
			return p
		}
	case map[string]any:
		fields, _ := value.(map[string]any)
		for key, inner := range p {
			if _, ok := fields[key]; !ok {
				key = m.MaskText(key) // as the masker does
			}
			if item, ok := fields[key]; ok {
				fields[key] = hidePlaces(m, item, inner, limit)
			}
		}
	case []any:
		items, _ := value.([]any)
		for i := range items {
			items[i] = hidePlaces(m, items[i], p[i], limit)
		}
	}
	return value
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

// jsonText returns the text that a part of a JSON line stands for.
func jsonText(raw string) string {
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
