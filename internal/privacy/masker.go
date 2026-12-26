// Package privacy masks personal data and secrets in log text and structured fields.
package privacy

import (
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"
)

// Fixed placeholders agreed across agent, server, and panel.
// Token and Secret are kept distinct so grouping fingerprints remain stable.
const (
	Email   = "[email]"
	IP      = "[ip]"
	Token   = "[token]"
	Secret  = "[secret]"
	Card    = "[card]"
	Name    = "[name]"
	Address = "[address]"
	Phone   = "[phone]"
	Order   = "[order]"
	Query   = "[query]"
)

// CustomPattern defines an owner-supplied masking rule applied after built-in rules.
type CustomPattern struct {
	Name        string
	Pattern     string
	Replacement string
}

type compiledCustom struct {
	re          *regexp.Regexp
	replacement string
}

// Masker masks personal data and secrets in log text and structured values.
// A Masker is safe for concurrent use by multiple goroutines.
type Masker struct {
	custom []compiledCustom
}

var defaultMasker = &Masker{}

// reShopVersion matches PrestaShop's own versions: 1.x.y.z, 8.x.y and 9.x.y.
var reShopVersion = regexp.MustCompile(`^(1\.[4-7](\.\d{1,3}){2}|[89](\.\d{1,3}){2})$`)

// Default returns a Masker with the built-in rules and no custom patterns.
func Default() *Masker {
	return defaultMasker
}

// New creates a Masker with the built-in rules plus any custom owner patterns.
func New(patterns []CustomPattern) (*Masker, error) {
	if len(patterns) == 0 {
		return defaultMasker, nil
	}
	compiled := make([]compiledCustom, 0, len(patterns))
	for i, p := range patterns {
		if p.Pattern == "" {
			return nil, fmt.Errorf("custom masking pattern[%d] (%s): pattern is required", i, p.Name)
		}
		re, err := regexp.Compile(p.Pattern)
		if err != nil {
			return nil, fmt.Errorf("custom masking pattern[%d] (%s): %w", i, p.Name, err)
		}
		repl := p.Replacement
		if repl == "" {
			repl = Secret
		}
		compiled = append(compiled, compiledCustom{re: re, replacement: repl})
	}
	return &Masker{custom: compiled}, nil
}

// MaskText masks personal data and secrets in text while preserving leading
// [request_id:<20 hex>] tags, class names, file paths, versions, SQL codes, and times.
func (m *Masker) MaskText(text string) string {
	if len(text) < 4 && len(m.custom) == 0 {
		return sanitizeText(text)
	}
	text = sanitizeText(text)

	// Preserve leading [request_id:<20 hex>] before running any rules.
	prefix := ""
	if strings.HasPrefix(text, "[request_id:") {
		if loc := reLeadingRequestID.FindStringIndex(text); loc != nil {
			prefix = text[:loc[1]]
			text = text[loc[1]:]
		}
	}

	text = applyBuiltinRules(text)

	for _, c := range m.custom {
		text = c.re.ReplaceAllString(text, c.replacement)
	}

	if prefix == "" {
		return text
	}
	return prefix + text
}

// SafeCut returns at most limit bytes of text, less where the cut would split a value that is masked only when whole.
func (m *Masker) SafeCut(text string, limit int) string {
	if len(text) <= limit {
		return text
	}
	masked := m.MaskText(text)
	for least := 1; limit > 0; least *= 2 {
		for limit > 0 && !utf8.RuneStart(text[limit]) {
			limit--
		}
		// A rule may need the end of the text, or a character after the value: test the cut with both.
		differs := 0
		for _, end := range []string{"", "\n."} {
			start := strings.TrimSuffix(m.MaskText(text[:limit]+end), end)
			same := 0
			for same < min(len(start), len(masked)) && start[same] == masked[same] {
				same++
			}
			differs = max(differs, len(start)-same)
		}
		if differs == 0 {
			return text[:limit]
		}
		limit -= max(differs, least)
	}
	return ""
}

// MaskValue recursively masks structured values (maps, slices, strings, and Luhn-valid card numbers).
// Map values whose key names a secret become [secret]; map values whose key names customer data
// become that placeholder whole (unless nil or bool).
func (m *Masker) MaskValue(value any) any {
	switch v := value.(type) {
	case nil, bool:
		return v
	case string:
		return m.MaskText(v)
	case int:
		if v >= 1_000_000_000_000 && luhnValid(strconv.Itoa(v)) {
			return Card
		}
		return v
	case int64:
		if v >= 1_000_000_000_000 && luhnValid(strconv.FormatInt(v, 10)) {
			return Card
		}
		return v
	case uint64:
		if v >= 1_000_000_000_000 && luhnValid(strconv.FormatUint(v, 10)) {
			return Card
		}
		return v
	case uint:
		return m.MaskValue(uint64(v))
	case json.Number:
		if luhnValid(v.String()) {
			return Card
		}
		return v
	case []byte:
		return m.MaskText(string(v))
	case float64:
		if v >= 1e12 && v < 1e19 && math.Trunc(v) == v {
			if luhnValid(strconv.FormatInt(int64(v), 10)) {
				return Card
			}
		}
		return v
	case map[string]any:
		out := make(map[string]any, len(v))
		// In order, so that of keys masked to the same text the same one stays.
		for _, k := range slices.Sorted(maps.Keys(v)) {
			val := v[k]
			mk := m.MaskText(k)
			if s, ok := val.(string); ok && k == "prestashop_version" && reShopVersion.MatchString(s) {
				out[mk] = s // four numbers look like an IP address
				continue
			}
			if IsSecretKey(k) {
				out[mk] = Secret
				continue
			}
			if ph := PersonalPlaceholder(k); ph != "" && val != nil {
				if _, isBool := val.(bool); !isBool {
					out[mk] = ph
					continue
				}
			}
			out[mk] = m.MaskValue(val)
		}
		return out
	case map[string]string:
		out := make(map[string]any, len(v))
		for k, val := range v {
			out[k] = val
		}
		return m.MaskValue(out)
	case []any:
		out := make([]any, len(v))
		for i, item := range v {
			out[i] = m.MaskValue(item)
		}
		return out
	case []string:
		out := make([]string, len(v))
		for i, item := range v {
			out[i] = m.MaskText(item)
		}
		return out
	default:
		return v
	}
}

// MaskFields masks a log entry's Fields map in place (returning a new map).
func (m *Masker) MaskFields(fields map[string]any) map[string]any {
	if len(fields) == 0 {
		return fields
	}
	res, _ := m.MaskValue(fields).(map[string]any)
	return res
}

// MaskLabels masks a log entry's Labels map (returning a new map).
func (m *Masker) MaskLabels(labels map[string]string) map[string]string {
	if len(labels) == 0 {
		return labels
	}
	out := make(map[string]string, len(labels))
	for _, k := range slices.Sorted(maps.Keys(labels)) {
		v := labels[k]
		mk := m.MaskText(k)
		if IsSecretKey(k) {
			out[mk] = Secret
			continue
		}
		if ph := PersonalPlaceholder(k); ph != "" {
			out[mk] = ph
			continue
		}
		out[mk] = m.MaskText(v)
	}
	return out
}

// reAccessUser finds the sign-in name of an access line the parser rejected, for example one
// with a log format of its own: address, dash, name, time.
var reAccessUser = regexp.MustCompile(`^((?:\S+ )?[0-9a-fA-F]*[.:][0-9a-fA-F.:]+ - )(.+?)( \[?\d{2}/[A-Z][a-z]{2}/\d{4}:\d{2}:\d{2}:\d{2} [+-]\d{4}\]?(?:\s|$))`)

// reAccessUserElsewhere finds it when something stands before the address, the ident is not "-"
// or the time is ISO. A request must follow the time, so that ordinary text stays.
var reAccessUserElsewhere = regexp.MustCompile(`(?:^|[^0-9a-fA-F.:])` +
	`(?:\d{1,3}(?:\.\d{1,3}){3}(?::\d+)?|(?:[0-9a-fA-F]{1,4}:)+:[0-9a-fA-F:.]*|::[0-9a-fA-F:.]+|(?:[0-9a-fA-F]{1,4}:){7}[0-9a-fA-F]{1,4}) [^\s\[\]]+ ([^\[\]\n]+?)` +
	`(?: \[(?:` + clfTime + `|\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(?:[.,]\d+)?(?:Z|[+-]\d\d:?\d\d)?)\]| ` + clfTime + `) "(?:(?:GET|HEAD|POST|PUT|PATCH|PURGE|DELETE|OPTIONS|CONNECT|TRACE|PROPFIND) |-")`)

const clfTime = `\d{2}/[A-Z][a-z]{2}/\d{4}:\d{2}:\d{2}:\d{2} [+-]\d{4}`

// MaskRemoteUser masks the sign-in name of an access log entry in its fields and in texts: in front
// of the bracketed time (nginx, Apache) or after the dash (PHP-FPM). "-" and empty names stay.
func MaskRemoteUser(fields map[string]any, texts ...*string) {
	user, ok := fields["remote_user"].(string)
	if !ok {
		for _, text := range texts {
			if m := reAccessUser.FindStringSubmatchIndex(*text); len(m) > 0 {
				maskUser(text, m[4], m[5])
			}
			maskUserElsewhere(text)
		}
		return
	}
	if noUser(user) {
		return
	}
	fields["remote_user"] = Name
	for _, text := range texts {
		before, after := " ", " ["
		if !strings.Contains(*text, before+user+after) {
			before, after = " - ", " " // PHP-FPM
		}
		*text = strings.Replace(*text, before+user+after, before+Name+after, 1)
	}
}

// accessHead is how far before the request reAccessUserElsewhere looks: address, ident, name and time.
const accessHead = 512

// maskUserElsewhere runs reAccessUserElsewhere only where a quoted request follows a time:
// over a whole long entry it takes milliseconds.
func maskUserElsewhere(text *string) {
	for from := 0; ; {
		i := strings.Index((*text)[from:], ` "`)
		if i < 0 {
			return
		}
		i += from
		from = i + 2
		if i == 0 || (*text)[i-1] != ']' && ((*text)[i-1] < '0' || (*text)[i-1] > '9') {
			continue
		}
		start := max(0, i-accessHead)
		window := (*text)[start:min(len(*text), i+len(` "PROPFIND `))]
		if m := reAccessUserElsewhere.FindStringSubmatchIndex(window); len(m) > 0 {
			maskUser(text, start+m[2], start+m[3])
			return
		}
	}
}

func maskUser(text *string, start, end int) {
	if user := (*text)[start:end]; !noUser(user) && user != Name {
		*text = (*text)[:start] + Name + (*text)[end:]
	}
}

func noUser(user string) bool { return strings.Trim(user, "- ") == "" || user == `""` }

// sanitizeText removes NUL bytes and replaces invalid UTF-8 sequences.
func sanitizeText(text string) string {
	if strings.IndexByte(text, 0) >= 0 {
		text = strings.ReplaceAll(text, "\x00", "")
	}
	return strings.ToValidUTF8(text, "\uFFFD")
}

// luhnValid returns true if digits is 13 to 19 ASCII digits passing the Luhn check.
func luhnValid(digits string) bool {
	if len(digits) < 13 || len(digits) > 19 {
		return false
	}
	total := 0
	alt := false
	for i := len(digits) - 1; i >= 0; i-- {
		c := digits[i]
		if c < '0' || c > '9' {
			return false
		}
		d := int(c - '0')
		if alt {
			d *= 2
			if d > 9 {
				d -= 9
			}
		}
		total += d
		alt = !alt
	}
	return total%10 == 0
}
