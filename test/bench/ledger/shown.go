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
	trace, cut := cutMark(row.Trace)
	context, _ := row.Fields["context"].(map[string]any)
	frames, _ := context["backtrace"].([]any)
	wantTrace := joinFrames(frames)
	if wantTrace == "" {
		wantTrace = monologExceptionTrace(context)
	}
	if trace == wantTrace {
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
	rest = strings.TrimRight(rest, " \t\r\n")
	if rest == "" {
		if row.Fields["context"] != nil || row.Fields["context_text"] != nil || row.Fields["extra"] != nil {
			return "a context that is not in the log"
		}
		return ""
	}
	written, ok := strings.CutPrefix(rest, " CONTEXT: ")
	if !ok {
		if monologRest, ok := strings.CutPrefix(rest, " "); ok && (row.Type == "prestashop" || row.Type == "magento" || row.Type == "shopware") && !strings.HasPrefix(row.Message, "*") {
			if problem, handled := sameMonologContext(monologRest, row, personal); handled {
				return problem
			}
		}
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

// monologExceptionTrace derives the exact trace Monolog's parser extracts from context.exception.
func monologExceptionTrace(context map[string]any) string {
	exc, ok := context["exception"].(string)
	if !ok || exc == "" {
		return ""
	}
	exc = strings.TrimRight(exc, "\n")
	outer := exc
	for _, next := range []string{"\n[previous exception]", "\n[stacktrace]"} {
		outer, _, _ = strings.Cut(outer, next)
	}
	lines := strings.Split(exc, "\n")
	start := strings.Count(outer, "\n") + 1
	if start >= len(lines) {
		return ""
	}
	return strings.Join(lines[start:], "\n")
}

func sameMonologContext(written string, row *Row, personal func(Masked) bool) (string, bool) {
	escaped := strings.NewReplacer("\n", `\n`, "\r", `\r`).Replace(written)
	dec := json.NewDecoder(strings.NewReader(escaped))
	var values []any
	for {
		var v any
		err := dec.Decode(&v)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil || len(values) == 2 {
			return "", false
		}
		switch v.(type) {
		case map[string]any, []any:
			values = append(values, v)
		default:
			return "", false
		}
	}
	if len(values) == 0 {
		return "", false
	}
	if len(values) == 1 {
		if _, isObj := values[0].(map[string]any); !isObj {
			return "", false
		}
	}
	nonEmpty := func(v any) bool {
		switch m := v.(type) {
		case map[string]any:
			return len(m) > 0
		case []any:
			return len(m) > 0
		}
		return false
	}
	if nonEmpty(values[0]) {
		if problem := sameValue("context", values[0], row.Fields["context"], personal); problem != "" {
			return problem, true
		}
	} else if row.Fields["context"] != nil {
		return "a context that is not in the log", true
	}
	if len(values) == 2 && nonEmpty(values[1]) {
		if problem := sameValue("extra", values[1], row.Fields["extra"], personal); problem != "" {
			return problem, true
		}
	} else if row.Fields["extra"] != nil {
		return "extra fields that are not in the log", true
	}
	return "", true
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
