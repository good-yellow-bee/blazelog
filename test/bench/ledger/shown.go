package ledger

import (
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"net"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"
)

// Masked is one text that the agent replaced with a placeholder, with what stands around it in its line.
type Masked struct{ Placeholder, Original, Before, After string }

var (
	placeholder  = regexp.MustCompile(`\[(?:email|ip|token|secret|card|name|address|phone|order|query)\]`)
	emailPattern = regexp.MustCompile(`^[^\s@/\\:]+@[\w-]+(\.[\w-]+)+$`)
	numberOnly   = regexp.MustCompile(`^[\d-]+$`)
	orderBefore  = regexp.MustCompile(`(?i)\b(orders?|zam[\pL]*|increment)[\s._-]*(nr|no|number|id|received)?["\s.:=#/]*$`)
	queryBefore  = regexp.MustCompile(`[?&][\w.%\[\]-]+=$`)
	wordAtEnd    = regexp.MustCompile(`[\pL\d_]$`)
	wordAtBegin  = regexp.MustCompile(`^[\pL\d_]`)
)

// maxMasked is the longest text one placeholder may stand for.
const maxMasked = 300

// PersonalData returns a judge for masked texts: an e-mail or IP address, a number behind the word order
// and the values in the query of a web address may be masked, and any text planted as personal data.
func PersonalData(planted ...string) func(Masked) bool {
	return func(m Masked) bool {
		switch m.Placeholder {
		case "[email]":
			return emailPattern.MatchString(m.Original)
		case "[ip]":
			if wordAtEnd.MatchString(m.Before) || wordAtBegin.MatchString(m.After) {
				return false
			}
			host, _, err := net.SplitHostPort(m.Original)
			return isAddress(m.Original) || err == nil && isAddress(host)
		case "[order]":
			return numberOnly.MatchString(m.Original) && orderBefore.MatchString(m.Before)
		case "[query]":
			return queryBefore.MatchString(m.Before) && !strings.ContainsAny(m.Original, "?& ")
		}
		return slices.Contains(planted, m.Original)
	}
}

// isAddress reports an IP address. The short IPv6 forms look like PHP, as "Cafe::add" does.
func isAddress(text string) bool {
	return net.ParseIP(text) != nil && (strings.Contains(text, ".") || strings.Count(text, ":") > 2 || text == "::1")
}

// SameShown compares a written entry with the one the API returns, which has no raw text: message,
// trace and context together must hold the whole entry behind head, with nothing left out or added.
// Of an access log entry only the message is compared. It returns what differs, or nothing.
func SameShown(written string, head *regexp.Regexp, row *Row, personal func(Masked) bool) string {
	text := written
	if row.Type == "apache" {
		text = unescapeApache(text)
	}
	if row.Type == "prestashop" && strings.HasPrefix(text, "*") {
		text = html.UnescapeString(text)
	}
	text = strings.ToValidUTF8(text, "\uFFFD")
	at := head.FindStringIndex(text)
	if len(at) == 0 || at[0] != 0 {
		return "the written entry has no known beginning"
	}
	if m := requestPattern.FindStringSubmatch(text); m != nil {
		request, _, _ := strings.Cut(m[1], " HTTP/")
		line := request + " " + m[2] // what the parsers build for a line of an access log
		if match(line, 0, row.Message, personal, func(end int) bool { return end == len(line) }) {
			return ""
		}
	}
	message, cut := cutMark(row.Message)
	problem := "the message differs from the log"
	if masked := firstForbidden(text, at[1], message, personal); masked != nil {
		problem = fmt.Sprintf("masked %q as %s, which is no personal data", masked.Original, masked.Placeholder)
	}
	match(text, at[1], message, personal, func(end int) bool {
		if cut {
			problem = checkCut(row.Message, len(written), len(text)-end)
			if problem == "" && row.Trace != "" {
				problem = "a trace behind a message that was cut"
			}
		} else {
			problem = sameRest(text, end, len(written), row, personal)
		}
		return problem == ""
	})
	return problem
}

// sameRest checks what follows the message: the trace, then the context of WooCommerce or Monolog.
func sameRest(text string, from, size int, row *Row, personal func(Masked) bool) string {
	if isMonolog(row.Type) {
		if msg, handled := sameMonologRest(text, from, size, row, personal); handled {
			return msg
		}
	}
	trace, cut := cutMark(row.Trace)
	context, _ := row.Fields["context"].(map[string]any)
	frames, _ := context["backtrace"].([]any)
	if trace == joinFrames(frames) {
		return sameContext(text[from:], size, row, personal)
	}
	if trace == "" {
		return "the trace is missing"
	}
	problem := "the trace differs from the log"
	if !strings.HasPrefix(text[from:], "\n") {
		return problem
	}
	if masked := firstForbidden(text, from+1, trace, personal); masked != nil {
		problem = fmt.Sprintf("masked %q as %s in the trace, which is no personal data", masked.Original, masked.Placeholder)
	}
	match(text, from+1, trace, personal, func(end int) bool {
		if cut {
			problem = checkCut(row.Trace, size, len(text)-end)
		} else {
			problem = sameContext(text[end:], size, row, personal)
		}
		return problem == ""
	})
	return problem
}

func sameContext(rest string, size int, row *Row, personal func(Masked) bool) string {
	if isMonolog(row.Type) {
		return sameMonologContextOnly(rest, size, row, personal)
	}
	rest = strings.TrimRight(rest, " \t\r\n")
	if rest == "" {
		if row.Fields["context"] != nil || row.Fields["context_text"] != nil {
			return "a context that is not in the log"
		}
		return ""
	}
	written, ok := strings.CutPrefix(rest, " CONTEXT: ")
	if !ok {
		return fmt.Sprintf("left out: %.120q", rest)
	}
	if stored, ok := row.Fields["context_text"].(string); ok {
		kept, cut := cutMark(stored)
		problem := "the context differs from the log"
		match(written, 0, kept, personal, func(end int) bool {
			problem = ""
			if cut {
				problem = checkCut(stored, size, len(written)-end)
			} else if end < len(written) {
				problem = fmt.Sprintf("left out: %.120q", written[end:])
			}
			return problem == ""
		})
		return problem
	}
	var want any
	if err := json.Unmarshal([]byte(written), &want); err != nil {
		return "the written context is no JSON: " + err.Error()
	}
	return sameValue("context", want, row.Fields["context"], personal)
}

func isMonolog(typ string) bool {
	return typ == "shopware" || typ == "magento" || typ == "prestashop"
}

var (
	monologLineBreaks = strings.NewReplacer("\n", `\n`, "\r", `\r`)
	monologTraceStart = regexp.MustCompile(`(?m)^(?:Stack trace:|\[stacktrace\]|\[previous exception\]|\s*#\d+ (?:\{main\}|\[internal function\]|.+\(\d+\): |.+ called at \[.+:\d+\]))`)
)

func sameMonologContextOnly(rest string, size int, row *Row, personal func(Masked) bool) string {
	rest = strings.TrimLeft(rest, " \t\r\n")
	if rest == "" {
		if row.Fields["context"] != nil || row.Fields["extra"] != nil {
			return "a context that is not in the log"
		}
		return ""
	}
	wantCtx, wantExtra, after, ok := splitMonologTail(rest)
	if !ok || len(after) > 0 {
		return fmt.Sprintf("left out: %.120q", rest)
	}
	return checkMonologFields(wantCtx, wantExtra, size, row, personal)
}

func sameMonologRest(text string, from, size int, row *Row, personal func(Masked) bool) (string, bool) {
	rest := strings.TrimLeft(text[from:], " \t\r\n")
	if rest == "" {
		if row.Trace != "" {
			return "a trace that is not in the log", true
		}
		if row.Fields["context"] != nil || row.Fields["extra"] != nil {
			return "a context that is not in the log", true
		}
		return "", true
	}
	if rest[0] != '{' && rest[0] != '[' {
		return "", false
	}
	wantCtx, wantExtra, after, ok := splitMonologTail(rest)
	if !ok {
		if strings.HasPrefix(text[from:], "\n") {
			return "", false
		}
		return fmt.Sprintf("left out: %.120q", rest), true
	}
	wantTrace := monologExpectedTrace(wantCtx, after)
	// Oversized entry cut inside context/extra: parser drops context/extra and keeps is_exception.
	cutInContext := size > maxText && row.Fields["context"] == nil && row.Fields["extra"] == nil
	if cutInContext {
		if trace, cut := cutMark(row.Trace); cut {
			if wantTrace == "" {
				return "the trace differs from the log", true
			}
			problem := "the trace differs from the log"
			match(wantTrace, 0, trace, personal, func(end int) bool {
				problem = checkMonologCut(row.Trace, size, len(wantTrace)-end, len(rest))
				return problem == ""
			})
			return problem, true
		}
		if row.Trace != "" && wantTrace != "" && row.Fields["is_exception"] == true &&
			len(after) == 0 && len(row.Trace) <= maxText &&
			match(wantTrace, 0, row.Trace, personal, func(end int) bool { return end == len(wantTrace) }) {
			return "", true
		}
		if row.Trace == "" && row.Fields["is_exception"] == true &&
			(wantTrace == "" || monologTraceAfterCut(text, wantTrace)) {
			return "", true
		}
	}
	if problem := checkMonologFields(wantCtx, wantExtra, size, row, personal); problem != "" {
		return problem, true
	}
	if wantTrace == "" {
		if row.Trace != "" {
			return "a trace that is not in the log", true
		}
		return "", true
	}
	if row.Trace == "" {
		return "the trace is missing", true
	}
	trace, cut := cutMark(row.Trace)
	problem := "the trace differs from the log"
	match(wantTrace, 0, trace, personal, func(end int) bool {
		if cut {
			problem = checkCut(row.Trace, size, len(wantTrace)-end)
		} else if end == len(wantTrace) {
			problem = ""
		}
		return problem == ""
	})
	return problem, true
}

func monologTraceAfterCut(text, wantTrace string) bool {
	head, _, _ := strings.Cut(wantTrace, "\n")
	if head == "" {
		return true
	}
	raw, err := json.Marshal(head)
	if err != nil || len(raw) < 2 {
		return false
	}
	escaped := string(raw[1 : len(raw)-1])
	at := strings.Index(text, escaped)
	if at < 0 {
		at = strings.Index(text, head)
	}
	return at > maxText/2
}

func checkMonologFields(wantCtx, wantExtra any, _ int, row *Row, personal func(Masked) bool) string {
	if notEmptyJSON(wantCtx) {
		if problem := sameValue("context", wantCtx, row.Fields["context"], personal); problem != "" {
			return problem
		}
	} else if row.Fields["context"] != nil {
		return "a context that is not in the log"
	}
	if notEmptyJSON(wantExtra) {
		if problem := sameValue("extra", wantExtra, row.Fields["extra"], personal); problem != "" {
			return problem
		}
	} else if row.Fields["extra"] != nil {
		return "an extra field that is not in the log"
	}
	return ""
}

func splitMonologTail(rest string) (ctx, extra any, after []string, ok bool) {
	trimmed := strings.TrimRight(rest, " \t\r\n")
	if vals, valid := monologJSONValues(trimmed); valid {
		return unpackMonologValues(vals, nil)
	}
	lines := 0
	for at := 1; at < len(rest) && lines < 10; at++ {
		if rest[at] != '\n' {
			continue
		}
		record := strings.TrimRight(rest[:at], " \t\r")
		if !strings.HasSuffix(record, "]") && !strings.HasSuffix(record, "}") {
			continue
		}
		lines++
		if vals, valid := monologJSONValues(record); valid {
			tail := strings.TrimRight(rest[at+1:], "\r\n")
			var afterLines []string
			if tail != "" {
				afterLines = strings.Split(tail, "\n")
			}
			return unpackMonologValues(vals, afterLines)
		}
	}
	return nil, nil, nil, false
}

func unpackMonologValues(vals []any, after []string) (ctx, extra any, outAfter []string, ok bool) {
	if len(vals) == 2 {
		return vals[0], vals[1], after, true
	}
	if len(vals) == 1 {
		if obj, isObj := vals[0].(map[string]any); isObj {
			return obj, nil, after, true
		}
	}
	return nil, nil, nil, false
}

func monologJSONValues(text string) ([]any, bool) {
	dec := json.NewDecoder(strings.NewReader(monologLineBreaks.Replace(text)))
	var found []json.RawMessage
	for {
		var raw json.RawMessage
		err := dec.Decode(&raw)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, false
		}
		if len(found) == 2 {
			return nil, false
		}
		found = append(found, raw)
	}
	if len(found) == 0 {
		return nil, false
	}
	values := make([]any, len(found))
	for i, raw := range found {
		if json.Unmarshal(raw, &values[i]) != nil {
			return nil, false
		}
	}
	return values, true
}

func notEmptyJSON(v any) bool {
	switch x := v.(type) {
	case map[string]any:
		return len(x) > 0
	case []any:
		return len(x) > 0
	default:
		return false
	}
}

func monologExpectedTrace(ctx any, after []string) string {
	if len(after) > 0 && monologTraceStart.MatchString(strings.Join(after, "\n")) {
		return strings.TrimRight(strings.Join(after, "\n"), "\r\n")
	}
	var lines []string
	if m, ok := ctx.(map[string]any); ok {
		if ex, ok := m["exception"].(string); ok {
			ex = strings.TrimRight(ex, "\n")
			all := strings.Split(ex, "\n")
			outer := ex
			for _, next := range []string{"\n[previous exception]", "\n[stacktrace]"} {
				outer, _, _ = strings.Cut(outer, next)
			}
			if tail := all[strings.Count(outer, "\n")+1:]; len(tail) > 0 {
				lines = append(lines, tail...)
			}
		}
	}
	if len(after) > 0 {
		lines = append(lines, after...)
	}
	return strings.TrimRight(strings.Join(lines, "\n"), "\r\n")
}

func checkMonologCut(stored string, size, unescapedMissing, rawRestLen int) string {
	if size <= maxText {
		return "cut although it is short"
	}
	mark := markPattern.FindString(stored)
	var left int
	if _, err := fmt.Sscanf(mark, " [cut by blazelog: %d", &left); err != nil {
		return "unreadable mark " + mark
	}
	// JSON escapes and the closing `"} []` make raw missing bytes >= unescapedMissing.
	if left < unescapedMissing-1 || left > rawRestLen {
		return fmt.Sprintf("the mark says %d bytes are missing, it is at least %d", left, unescapedMissing)
	}
	if size-left < maxText/2 {
		return "cut much shorter than needed"
	}
	return ""
}

func sameValue(path string, want, got any, personal func(Masked) bool) string {
	switch want := want.(type) {
	case map[string]any:
		have, ok := got.(map[string]any)
		if !ok || len(have) != len(want) {
			return path + " differs from the log"
		}
		for key, value := range want {
			stored, ok := have[key]
			if !ok {
				return path + "." + key + " is missing"
			}
			if problem := sameValue(path+"."+key, value, stored, personal); problem != "" {
				return problem
			}
		}
		return ""
	case []any:
		have, ok := got.([]any)
		if !ok || len(have) != len(want) {
			return path + " differs from the log"
		}
		for i := range want {
			if problem := sameValue(fmt.Sprintf("%s[%d]", path, i), want[i], have[i], personal); problem != "" {
				return problem
			}
		}
		return ""
	}
	if want == got {
		return ""
	}
	original := fmt.Sprint(want)
	if number, ok := want.(float64); ok {
		original = strconv.FormatFloat(number, 'f', -1, 64)
	}
	inside := func(m Masked) bool {
		m.Before = path + ": " + m.Before
		return personal(m)
	}
	if stored, ok := got.(string); ok && placeholder.MatchString(stored) &&
		match(original, 0, stored, inside, func(end int) bool { return end == len(original) }) {
		return ""
	}
	return fmt.Sprintf("%s is %.80q instead of %.80q", path, fmt.Sprint(got), original)
}

func joinFrames(frames []any) string {
	var out []string
	for _, frame := range frames {
		if text, ok := frame.(string); ok && text != "" {
			out = append(out, text)
		}
	}
	return strings.Join(out, "\n")
}

// checkCut judges a text with the agent's mark: only a long entry may be cut, and the mark names
// the number of bytes that are missing. Masking after the count may change it a little.
func checkCut(stored string, size, missing int) string {
	if size <= maxText {
		return "cut although it is short"
	}
	mark := markPattern.FindString(stored)
	var left int
	if _, err := fmt.Sscanf(mark, " [cut by blazelog: %d", &left); err != nil {
		return "unreadable mark " + mark
	}
	if off := missing - left; off < -1 || off > 1 {
		return fmt.Sprintf("the mark says %d bytes are missing, it is %d", left, missing)
	}
	if size-left < maxText/2 {
		return "cut much shorter than needed"
	}
	return ""
}

// match finds stored in text at the position from, where a placeholder stands for some text of the
// same line that personal accepts. It calls done with each possible end until done returns true.
func match(text string, from int, stored string, personal func(Masked) bool, done func(end int) bool) bool {
	at := placeholder.FindStringIndex(stored)
	if at == nil {
		return strings.HasPrefix(text[from:], stored) && done(from+len(stored))
	}
	// The log itself may hold such a text.
	if literal := stored[:at[1]]; strings.HasPrefix(text[from:], literal) &&
		match(text, from+len(literal), stored[at[1]:], personal, done) {
		return true
	}
	if !strings.HasPrefix(text[from:], stored[:at[0]]) {
		return false
	}
	from += at[0]
	rest := stored[at[1]:]
	literal := rest
	if next := placeholder.FindStringIndex(rest); next != nil {
		literal = rest[:next[0]]
	}
	limit := min(len(text), from+maxMasked)
	if end := strings.IndexByte(text[from:limit], '\n'); end >= 0 {
		limit = from + end
	}
	for end := from + 1; end <= limit; end++ {
		if end < len(text) && !utf8.RuneStart(text[end]) || !strings.HasPrefix(text[end:], literal) {
			continue
		}
		if personal(Masked{stored[at[0]:at[1]], text[from:end], text[max(0, from-maxMasked):from], text[end:min(len(text), end+utf8.UTFMax)]}) && match(text, end, rest, personal, done) {
			return true
		}
	}
	return false
}

// firstForbidden returns the first text that was masked although it is no personal data, when that
// alone explains why stored is not found in text.
func firstForbidden(text string, from int, stored string, personal func(Masked) bool) *Masked {
	found := func(judge func(Masked) bool) bool {
		return match(text, from, stored, judge, func(int) bool { return true })
	}
	if found(personal) {
		return nil
	}
	var masked *Masked
	budget := 10000 // every guess is allowed here, so the search needs an end
	if found(func(m Masked) bool {
		budget--
		if !personal(m) {
			masked = &m
		}
		return budget > 0
	}) {
		return masked
	}
	return nil
}
