package ledger

import (
	"encoding/json"
	"fmt"
	"net"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"
)

// Masked is one text that the agent replaced with a placeholder.
type Masked struct{ Placeholder, Original string }

var (
	placeholder  = regexp.MustCompile(`\[(?:email|ip|token|secret|card|name|address|phone|order|query)\]`)
	emailPattern = regexp.MustCompile(`^[^\s@]+@[^\s@]+$`)
	orderPattern = regexp.MustCompile(`^[\d-]+$`)
)

// maxMasked is the longest text one placeholder may stand for.
const maxMasked = 300

// PersonalData returns a judge for masked texts: an e-mail or IP address, the number of an order and the
// values in the query of a web address may be masked, and any text that the trigger planted as personal data.
func PersonalData(planted ...string) func(Masked) bool {
	return func(m Masked) bool {
		switch m.Placeholder {
		case "[email]":
			return emailPattern.MatchString(m.Original)
		case "[ip]":
			host, _, err := net.SplitHostPort(m.Original)
			return net.ParseIP(m.Original) != nil || err == nil && net.ParseIP(host) != nil
		case "[order]":
			return orderPattern.MatchString(m.Original)
		case "[query]": // every value in the query of an address
			return !strings.ContainsAny(m.Original, "?& ")
		}
		return slices.Contains(planted, m.Original)
	}
}

// SameShown compares a written entry with the one the API returns, which has no raw text: message,
// trace and context together must hold the whole entry behind head, with nothing left out or added.
// It returns what differs, or nothing.
func SameShown(written string, head *regexp.Regexp, row *Row, personal func(Masked) bool) string {
	text := written
	if row.Type == "apache" {
		text = unescapeApache(text)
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
		} else {
			problem = sameRest(text, end, len(written), row, personal)
		}
		return problem == ""
	})
	return problem
}

// sameRest checks what follows the message: the trace, then the context of WooCommerce.
func sameRest(text string, from, size int, row *Row, personal func(Masked) bool) string {
	trace, cut := cutMark(row.Trace)
	if trace == "" {
		return sameContext(text[from:], size, row, personal)
	}
	context, _ := row.Fields["context"].(map[string]any)
	if frames, ok := context["backtrace"].([]any); ok && trace == joinFrames(frames) {
		return sameContext(text[from:], size, row, personal)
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

func sameValue(path string, want, got any, personal func(Masked) bool) string {
	switch want := want.(type) {
	case map[string]any:
		have, ok := got.(map[string]any)
		if !ok || len(have) != len(want) {
			return path + " differs from the log"
		}
		for key, value := range want {
			if problem := sameValue(path+"."+key, value, have[key], personal); problem != "" {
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
	if stored, ok := got.(string); ok &&
		match(original, 0, stored, personal, func(end int) bool { return end == len(original) }) {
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
		if personal(Masked{stored[at[0]:at[1]], text[from:end]}) && match(text, end, rest, personal, done) {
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
