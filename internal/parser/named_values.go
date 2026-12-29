package parser

import (
	"encoding/json"
	"fmt"
	"html"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/good-yellow-bee/blazelog/internal/models"
	"github.com/good-yellow-bee/blazelog/internal/privacy"
)

// CutLine is the uncut text of a continuation line at 0-based line Index in an entry (always >= 1).
type CutLine struct {
	Index int
	Text  string
}

// HasNamedGroups reports whether p has any regex format with named values to hide.
func HasNamedGroups(p Parser) bool {
	switch p := p.(type) {
	case *CustomParser:
		return !p.config.JSONMode && len(p.named) > 0
	case *autoParser:
		for _, member := range p.parsers {
			if c, ok := member.(*CustomParser); ok && !c.config.JSONMode && len(c.named) > 0 {
				return true
			}
		}
	}
	return false
}

// NamedValues are the values in an entry that the user's formats name as a sign-in name,
// a secret or customer data.
type NamedValues struct {
	raw, message namedText
	// fields has the shape of the fields of the entry, with a namedText for each text,
	// a namedMap for each JSON object, and the placeholder for each number that holds a value.
	fields map[string]any
	keys   map[string]namedText
}

type namedMap struct {
	values map[string]any
	keys   map[string]namedText
}

type namedText struct {
	text  string // before any masking
	spans []privacy.Span
}

type namedGroup struct {
	index int
	with  string
}

// match is a format, and where the groups of its pattern stand in a line; nil if it does not match.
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
func findNamed(entry *models.LogEntry, text, whole string, formats []match, multiline []*CustomParser, cutLines []CutLine) *NamedValues {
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
			// The pattern may match the line only before it was cut.
			groups = p.appendNamed(groups, whole, p.match(whole).loc, end)
		}
	}
	var extra []privacy.Span
	if len(multiline) > 0 && len(first) < len(text) {
		extra = appendLineNamed(nil, text, len(first)+1, multiline, cutLines)
	}

	found := &NamedValues{}
	spans := groups
	if len(extra) > 0 {
		spans = append(spans, extra...)
	}
	var message []privacy.Span
	// The sign-in names of a whole JSON line are masked already, unless another format took
	// a part of it.
	if hasJSON && (len(formats) > 1 || !strings.HasSuffix(strings.TrimSpace(entry.Raw), "}")) {
		spans = append(spans, signInSpans(text)...)
		mark := entry.Raw[len(text):]
		message = signInSpans(strings.TrimSuffix(entry.Message, mark))
		if trace, ok := entry.Fields["stack_trace"].(string); ok {
			found.addField("stack_trace", trace, signInSpans(strings.TrimSuffix(trace, mark)))
		}
	}
	msgPlaced := false
	msgStart, msgEnd := -1, -1
	if len(extra) > 0 {
		mark := entry.Raw[len(text):]
		if strings.Contains(entry.Message, "\n") {
			msgBody := strings.TrimSuffix(entry.Message, mark)
			if at := strings.Index(text, msgBody); at >= 0 {
				msgStart, msgEnd = at, at+len(msgBody)
				message = append(message, clipSpans(groups, msgStart, msgEnd)...)
				message = append(message, clipSpans(extra, msgStart, msgEnd)...)
				msgPlaced = true
			}
		}
		if trace, ok := entry.Fields["stack_trace"].(string); ok {
			traceBody := strings.TrimSuffix(trace, mark)
			if len(traceBody) > 0 {
				tail := text[len(first)+1:]
				if strings.HasSuffix(text, "\n"+traceBody) {
					found.addField("stack_trace", trace, clipSpans(extra, len(text)-len(traceBody), len(text)))
				} else if at := strings.Index(text, "\n"+traceBody); at >= 0 {
					found.addField("stack_trace", trace, clipSpans(extra, at+1, at+1+len(traceBody)))
				} else if strings.HasSuffix(traceBody, "\n"+tail) {
					prefixLen := len(traceBody) - len(tail)
					traceSpans := appendLineNamed(nil, traceBody[:prefixLen-1], 0, multiline, nil)
					shift := prefixLen - (len(first) + 1)
					for _, s := range extra {
						traceSpans = append(traceSpans, privacy.Span{From: s.From + shift, To: s.To + shift, With: s.With})
					}
					found.addField("stack_trace", trace, traceSpans)
				} else {
					traceSpans := appendLineNamed(nil, traceBody, 0, multiline, nil)
					type traceKey struct {
						val, with      string
						inStart, inEnd bool
					}
					rewritten := !strings.Contains(text, traceBody)
					seen := make(map[traceKey]struct{})
					for _, s := range extra {
						if msgStart >= 0 && s.From >= msgStart && s.To <= msgEnd {
							continue
						}
						rawVal := text[s.From:s.To]
						if rewritten {
							key := traceKey{rawVal, s.With, inWord(text, s.From), inWord(text, s.To)}
							if _, dup := seen[key]; dup {
								continue
							}
							seen[key] = struct{}{}
						}
						if placed := (namedText{text, []privacy.Span{s}}).locate(traceBody); len(placed) > 0 {
							traceSpans = append(traceSpans, placed...)
							continue
						}
						if unescaped := html.UnescapeString(rawVal); unescaped != rawVal {
							if placed := locateValue(traceBody, unescaped, text, s); len(placed) > 0 {
								traceSpans = append(traceSpans, placed...)
								continue
							}
						}
						if len(cutLines) > 0 {
							traceSpans = []privacy.Span{{From: 0, To: len(traceBody), With: privacy.Secret}}
							break
						}
					}
					found.addField("stack_trace", trace, traceSpans)
				}
			}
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
		if len(groups) > 0 || len(extra) > 0 {
			line := namedText{first, groups}
			var places *namedMap
			p := jsonReader(entry, first, formats, hasJSON)
			if p != nil && len(groups) > 0 {
				places = line.jsonPlaces()
			}
			if msgPlaced {
				placed = true
			}
			if places != nil {
				found.fromJSON(entry, *places)
				placed = true
				if field, ok := places.values[p.config.MessageField].(namedText); ok && field.text == entry.Message {
					message = append(message, field.spans...)
				}
			} else if p == nil {
				full := line
				if len(extra) > 0 {
					full = namedText{text, append(slices.Clone(groups), extra...)}
				}
				found.fromOthers(entry, full, first, formats)
				if !placed {
					message = append(message, full.locate(entry.Message)...)
					placed = true
				}
			}
			if !placed && len(groups) > 0 {
				message = append(message, line.locate(entry.Message)...)
			}
		}
	}
	found.raw = namedText{entry.Raw, spans}
	found.message = namedText{entry.Message, message}
	if len(spans) == 0 && len(message) == 0 && len(found.fields) == 0 && len(found.keys) == 0 {
		return nil
	}
	return found
}

// appendLineNamed matches parsers against each line in text starting at byte offset start.
func appendLineNamed(spans []privacy.Span, text string, start int, parsers []*CustomParser, cutLines []CutLine) []privacy.Span {
	lineIdx := 1
	for offset := start; offset < len(text); lineIdx++ {
		line, _, more := strings.Cut(text[offset:], "\n")
		var whole string
		for _, c := range cutLines {
			if c.Index == lineIdx {
				whole = c.Text
				break
			}
		}
		for _, p := range parsers {
			before := len(spans)
			if loc := p.regex.FindStringSubmatchIndex(line); loc != nil {
				spans = p.appendNamed(spans, line, loc, len(line))
			}
			if whole != "" && whole != line {
				if loc := p.regex.FindStringSubmatchIndex(whole); loc != nil {
					spans = p.appendNamed(spans, whole, loc, len(line))
				}
			}
			for i := before; i < len(spans); i++ {
				spans[i].From += offset
				spans[i].To += offset
			}
		}
		if !more {
			break
		}
		offset += len(line) + 1
	}
	return spans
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

func (v *NamedValues) addKey(name string, key namedText) {
	if len(key.spans) == 0 {
		return
	}
	if v.keys == nil {
		v.keys = map[string]namedText{}
	}
	prev := v.keys[name]
	v.keys[name] = namedText{key.text, append(prev.spans, key.spans...)}
}

// jsonReader returns the JSON format that the entry was read by, if one was.
func jsonReader(entry *models.LogEntry, first string, formats []match, hasJSON bool) *CustomParser {
	if !hasJSON || entry.Type != models.LogTypeCustom {
		return nil
	}
	for _, p := range formats {
		if p.reads(first) {
			if p.config.JSONMode {
				return p.CustomParser
			}
			return nil
		}
	}
	return nil
}

// fromJSON adds the fields and keys of a JSON line, each by its place in it.
func (v *NamedValues) fromJSON(entry *models.LogEntry, places namedMap) {
	multiline := strings.Contains(entry.Raw, "\n")
	for name, inner := range places.values {
		if name == "stack_trace" && multiline {
			continue // the field has the lines after the first
		}
		if field, ok := inner.(namedText); ok {
			v.addField(name, field.text, field.spans)
		} else if inner != nil {
			v.setField(name, inner)
		}
	}
	for name, key := range places.keys {
		if name == "stack_trace" && multiline {
			continue
		}
		v.addKey(name, key)
	}
}

// jsonPlaces returns what to hide in the fields and keys of a JSON line.
func (t namedText) jsonPlaces() *namedMap {
	// As the parser does.
	from := len(t.text) - len(strings.TrimLeftFunc(t.text, unicode.IsSpace))
	line := namedText{t.text[from:], clipSpans(t.spans, from, len(t.text))}
	places, ok := (&jsonReading{json.NewDecoder(strings.NewReader(line.text)), line}).next().(namedMap)
	if !ok {
		return nil
	}
	return &places
}

type jsonReading struct {
	*json.Decoder
	line namedText
}

func (j *jsonReading) tokenSpan() (json.Token, int, int, error) {
	from := int(j.InputOffset())
	from += len(j.line.text[from:]) - len(strings.TrimLeft(j.line.text[from:], " \t\r\n:,"))
	token, err := j.Token()
	return token, from, int(j.InputOffset()), err
}

// next reads a value and returns what to hide in it, in the shape of NamedValues.fields.
func (j *jsonReading) next() any {
	token, from, to, err := j.tokenSpan()
	if err != nil {
		return nil
	}
	switch token := token.(type) {
	case string:
		if spans := clipSpans(j.line.spans, from+1, to-1); len(spans) > 0 {
			return namedText{token, decodedSpans(j.line.text[from+1:to-1], spans)}
		}
	case float64:
		if spans := clipSpans(j.line.spans, from, to); len(spans) > 0 {
			return spans[0].With
		}
	case json.Delim:
		if token == '[' {
			items := []any{}
			for j.More() {
				items = append(items, j.next())
			}
			_, _ = j.Token()
			return items
		}
		fields, keys := map[string]any{}, map[string]namedText{}
		for j.More() {
			key, keyFrom, keyTo, err := j.tokenSpan()
			if err != nil {
				break
			}
			keyStr := fmt.Sprint(key)
			if spans := keySpans(j.line.spans, keyFrom, keyTo); len(spans) > 0 {
				prev := keys[keyStr]
				keys[keyStr] = namedText{keyStr, append(prev.spans, decodedSpans(j.line.text[keyFrom+1:keyTo-1], spans)...)}
			}
			if inner := j.next(); inner != nil {
				if nm, ok := inner.(namedMap); !ok || len(nm.values) > 0 || len(nm.keys) > 0 {
					fields[keyStr] = inner
				}
			}
		}
		_, _ = j.Token()
		return namedMap{values: fields, keys: keys}
	}
	return nil
}

var reEscape = regexp.MustCompile(`\\u[dD][89abAB]..\\u....|\\u....|\\.`)

// decodedSpans moves the spans of a JSON string to the text it stands for.
func decodedSpans(raw string, spans []privacy.Span) []privacy.Span {
	escapes := reEscape.FindAllStringIndex(raw, -1)
	if len(escapes) == 0 {
		return spans
	}
	for i := range spans {
		s := &spans[i]
		for _, e := range escapes {
			if e[0] < s.From && s.From < e[1] {
				s.From = e[0]
			}
			if e[0] < s.To && s.To < e[1] {
				s.To = e[1]
			}
		}
		s.From, s.To = len(jsonText(raw[:s.From])), len(jsonText(raw[:s.To]))
	}
	return spans
}

// fromOthers adds the fields that a built-in parser took from the entry.
func (v *NamedValues) fromOthers(entry *models.LogEntry, line namedText, first string, formats []match) {
	multiline := strings.Contains(entry.Raw, "\n")
	for name, value := range entry.Fields {
		if name == "stack_trace" && multiline || slices.ContainsFunc(formats, func(p match) bool { return p.took(name, value, first) }) {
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
		var keys map[string]namedText
		for key, item := range v {
			if spans := t.locateKey(key); len(spans) > 0 {
				if keys == nil {
					keys = map[string]namedText{}
				}
				keys[key] = namedText{key, spans}
			}
			if inner := t.places(item); inner != nil {
				places[key] = inner
			}
		}
		if len(places) > 0 || len(keys) > 0 {
			return namedMap{values: places, keys: keys}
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

// locateKey locates spans targeting a map key, skipping spans that strictly enclose
// the quoted key (such as a span covering an outer JSON object).
func (t namedText) locateKey(key string) []privacy.Span {
	if key == "" {
		return nil
	}
	quoted := `"` + key + `"`
	var spans []privacy.Span
	for _, s := range t.spans {
		if s.To-s.From > len(quoted) && strings.Contains(t.text[s.From+1:s.To-1], quoted) {
			continue
		}
		spans = append(spans, s)
	}
	if len(spans) == 0 {
		return nil
	}
	return (namedText{t.text, spans}).locate(key)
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
			if !covered || len(part) == s.To-s.From || strings.Count(t.text, part) == strings.Count(t.text[s.From:s.To], part) {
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
			spans = append(spans, locateValue(part, value, t.text, s)...)
		}
	}
	return spans
}

func locateValue(part, value, orig string, s privacy.Span) []privacy.Span {
	if value == "" {
		return nil
	}
	var spans []privacy.Span
	for at := 0; ; at += len(value) {
		i := strings.Index(part[at:], value)
		if i < 0 {
			break
		}
		at += i
		if inWord(part, at) && !inWord(orig, s.From) || inWord(part, at+len(value)) && !inWord(orig, s.To) {
			continue
		}
		spans = append(spans, privacy.Span{From: at, To: at + len(value), With: s.With})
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
	hidePlaces(m, entry.Fields, namedMap{values: v.fields, keys: v.keys}, limit)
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
	case namedMap:
		fields, _ := value.(map[string]any)
		for key, inner := range p.values {
			if _, ok := fields[key]; !ok {
				key = m.MaskText(key) // as the masker does
			}
			if item, ok := fields[key]; ok {
				fields[key] = hidePlaces(m, item, inner, limit)
			}
		}
		if len(p.keys) > 0 && len(fields) > 0 {
			renameKeys(m, fields, p.keys, limit)
		}
	case []any:
		items, _ := value.([]any)
		// Of keys masked to the same text only one is left.
		for i := range min(len(items), len(p)) {
			items[i] = hidePlaces(m, items[i], p[i], limit)
		}
	}
	return value
}

func renameKeys(m *privacy.Masker, fields map[string]any, keys map[string]namedText, limit int) {
	renames := make(map[string]string, len(keys))
	for _, orig := range slices.Sorted(maps.Keys(keys)) {
		cur := orig
		if _, ok := fields[cur]; !ok {
			cur = m.MaskText(orig)
			if _, ok := fields[cur]; !ok {
				continue
			}
		}
		if renamed := keys[orig].hide(m, cur, limit); renamed != cur {
			renames[cur] = renamed
		}
	}
	if len(renames) == 0 {
		return
	}
	moved := make(map[string]any, len(renames))
	for cur := range renames {
		moved[cur] = fields[cur]
		delete(fields, cur)
	}
	for _, cur := range slices.Sorted(maps.Keys(renames)) {
		fields[renames[cur]] = moved[cur]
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

// inWord tells whether a word of the text goes on over the place.
func inWord(text string, at int) bool {
	before, _ := utf8.DecodeLastRuneInString(text[:at])
	after, _ := utf8.DecodeRuneInString(text[at:])
	return (unicode.IsLetter(before) || unicode.IsDigit(before)) && (unicode.IsLetter(after) || unicode.IsDigit(after))
}

// jsonText returns the text that a part of a JSON line stands for.
func jsonText(raw string) string {
	var text string
	if !strings.Contains(raw, `\`) || json.Unmarshal([]byte(`"`+raw+`"`), &text) != nil {
		return raw
	}
	return text
}

// appendNamed adds the values of the groups whose name hides them, as far as end.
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

// keySpans clips spans that target a JSON key at [from, to], ignoring spans that
// strictly enclose the whole quoted key (for example a span covering an outer object).
func keySpans(spans []privacy.Span, from, to int) []privacy.Span {
	var clipped []privacy.Span
	for _, s := range spans {
		if s.From < from && s.To > to {
			continue
		}
		if start, end := max(s.From, from+1), min(s.To, to-1); start < end {
			clipped = append(clipped, privacy.Span{From: start - (from + 1), To: end - (from + 1), With: s.With})
		}
	}
	return clipped
}
