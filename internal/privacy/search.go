package privacy

import (
	"math/bits"
	"regexp"
	"strings"
)

// Go's regexp tries a match from every byte of a text. The searches here only tell it where a
// match of a rule can start, so each finds exactly what the rule's own expression finds.

// words finds any of a set of lower-case ASCII words, ignoring ASCII case, in one pass.
// A set holds at most 32 words of two bytes or more: each is a bit, looked up by those two.
type words struct {
	list          []string
	first, second [256]uint32
}

func newWords(list ...string) *words {
	if len(list) > 32 {
		panic("too many words for one search")
	}
	w := &words{list: list}
	mark := func(table *[256]uint32, c byte, bit uint32) {
		table[c] |= bit
		if c >= 'a' && c <= 'z' {
			table[c-'a'+'A'] |= bit
		}
	}
	for n, word := range list {
		mark(&w.first, word[0], 1<<n)
		mark(&w.second, word[1], 1<<n)
	}
	return w
}

// index returns the first position from i on where one of the words starts, or -1.
func (w *words) index(s string, i int) int {
	for ; i+1 < len(s); i++ {
		for set := w.first[s[i]] & w.second[s[i+1]]; set != 0; set &= set - 1 {
			if hasFoldPrefix(s[i:], w.list[bits.TrailingZeros32(set)]) {
				return i
			}
		}
	}
	return -1
}

func (w *words) in(s string) bool { return w.index(s, 0) >= 0 }

// hasFoldPrefix does not compare the first byte: the tables of words already did.
func hasFoldPrefix(s, word string) bool {
	if len(s) < len(word) {
		return false
	}
	for j := 1; j < len(word); j++ {
		c := s[j]
		if c >= 'A' && c <= 'Z' {
			c += 'a' - 'A'
		}
		if c != word[j] {
			return false
		}
	}
	return true
}

// foldsBeyondASCII reports letters that (?i) takes for ASCII ones: long s and the Kelvin sign.
// The word searches do not see them, so such text is left to the whole expression.
func foldsBeyondASCII(s string) bool {
	return strings.Contains(s, "\u017F") || strings.Contains(s, "\u212A")
}

// keyed is an expression in which every match holds one of its keywords followed by a suffix.
// Before the keyword a match has only key bytes ([\w-]), and before those at most two bytes:
// a quote, an escaped quote or a bracket.
type keyed struct {
	full  *regexp.Regexp
	words *words
	at    *regexp.Regexp // keyword and suffix, anchored
}

func newKeyed(full *regexp.Regexp, w *words, keyword, suffix string) keyed {
	return keyed{full: full, words: w, at: regexp.MustCompile(`(?i)^(?:` + keyword + `)` + suffix)}
}

// failedChecks limits the keywords tried one by one: a suffix of many brackets runs to the
// end of the text from each of them.
const failedChecks = 16

// manyBrackets reports a keyword from which a suffix may run through brackets to the end
// of the text: trying it costs more than leaving it to the whole expression.
func manyBrackets(s string) bool {
	return strings.Count(s[:min(len(s), 128)], "[") > 12
}

// find returns what full.FindStringSubmatchIndex finds in text[from:], as positions in text.
// odd is foldsBeyondASCII(text), asked once for all the searches of a text.
func (k *keyed) find(text string, from int, odd bool) []int {
	start := from
	if !odd {
		i := k.words.index(text, from)
		for failed := 0; i >= 0 && failed < failedChecks && !manyBrackets(text[i:]) && !k.at.MatchString(text[i:]); failed++ {
			i = k.words.index(text, i+1)
		}
		if i < 0 {
			return nil
		}
		for i > from && (isWordByte(text[i-1]) || text[i-1] == '-') {
			i--
		}
		start = max(from, i-2) // \" or [
	}
	return shift(k.full.FindStringSubmatchIndex(text[start:]), start)
}

func shift(loc []int, by int) []int {
	for i := range loc {
		if loc[i] >= 0 {
			loc[i] += by
		}
	}
	return loc
}

// startsAt is an expression with the places where a match of it can begin.
type startsAt struct {
	full *regexp.Regexp
	at   *regexp.Regexp // full, anchored
	// next returns the first such place from i on, or -1. A leading \b of the expression
	// must hold there, because the anchored search does not see the byte before.
	next func(text string, i int) int
	// longest is the length no match can exceed, or 0. It keeps a try cheap on a long text.
	// It must be 0 for an expression that looks past its match, as a final \b does.
	longest int
	folds   bool // the expression ignores case
}

func newStartsAt(full *regexp.Regexp, longest int, next func(string, int) int) startsAt {
	return startsAt{full: full, at: regexp.MustCompile(`^(?:` + full.String() + `)`),
		next: next, longest: longest, folds: strings.HasPrefix(full.String(), "(?i)")}
}

// findAll returns what full.FindAllStringSubmatchIndex(text, -1) returns.
func (s *startsAt) findAll(text string) [][]int {
	if s.folds && foldsBeyondASCII(text) {
		return s.full.FindAllStringSubmatchIndex(text, -1)
	}
	var locs [][]int
	for i := s.next(text, 0); i >= 0; {
		window := text[i:]
		if s.longest > 0 && len(window) > s.longest {
			window = window[:s.longest]
		}
		loc := s.at.FindStringSubmatchIndex(window)
		if loc == nil {
			i = s.next(text, i+1)
			continue
		}
		loc = shift(loc, i)
		locs = append(locs, loc)
		i = s.next(text, loc[1])
	}
	return locs
}

// replaceAll replaces every match with repl, taken as it is.
func (s *startsAt) replaceAll(text, repl string) string {
	locs := s.findAll(text)
	if len(locs) == 0 {
		return text
	}
	var b strings.Builder
	cursor := 0
	for _, loc := range locs {
		b.WriteString(text[cursor:loc[0]])
		b.WriteString(repl)
		cursor = loc[1]
	}
	b.WriteString(text[cursor:])
	return b.String()
}

// wordStarts are the places where one of the words begins a word.
func wordStarts(w *words) func(string, int) int {
	return func(text string, i int) int {
		i = w.index(text, i)
		for i > 0 && isWordByte(text[i-1]) {
			i = w.index(text, i+1)
		}
		return i
	}
}

const phoneBytes = "0123456789 ()-"

// nationalPhoneStarts are a digit or ( that begins at least ten phone bytes.
func nationalPhoneStarts(text string, i int) int {
	const shortest = 10
	end := i
	for ; i+shortest <= len(text); i++ {
		if c := text[i]; c != '(' && !isDigit(c) {
			continue
		}
		end = max(end, i)
		for end < len(text) && end < i+shortest && strings.IndexByte(phoneBytes, text[end]) >= 0 {
			end++
		}
		if end >= i+shortest {
			return i
		}
		i, end = end, end+1 // no start before the byte that is not a phone byte
	}
	return -1
}

func isDigit(c byte) bool { return c >= '0' && c <= '9' }

func isUpper(c byte) bool { return c >= 'A' && c <= 'Z' }

// isSpaceByte is \s.
func isSpaceByte(c byte) bool { return c == ' ' || c == '\t' || c == '\n' || c == '\f' || c == '\r' }

// houseNumberStarts is where \b\d{1,5}[A-Za-z]?\s+[A-Z] can begin.
func houseNumberStarts(text string, i int) int {
	for ; i < len(text); i++ {
		if !isDigit(text[i]) || (i > 0 && isWordByte(text[i-1])) {
			continue
		}
		j := i + 1
		for j < len(text) && j < i+5 && isDigit(text[j]) {
			j++
		}
		if j < len(text) && (isUpper(text[j]) || text[j] >= 'a' && text[j] <= 'z') {
			j++
		}
		k := j
		for k < len(text) && isSpaceByte(text[k]) {
			k++
		}
		if k > j && k < len(text) && isUpper(text[k]) {
			return i
		}
	}
	return -1
}

// ukPostcodeStarts is where \b[A-Z]{1,2}\d can begin.
func ukPostcodeStarts(text string, i int) int {
	for ; i+1 < len(text); i++ {
		if !isUpper(text[i]) || (i > 0 && isWordByte(text[i-1])) {
			continue
		}
		if isDigit(text[i+1]) || isUpper(text[i+1]) && i+2 < len(text) && isDigit(text[i+2]) {
			return i
		}
	}
	return -1
}

// queryStarts is where reURLQuery matches: [?&], a name, "=" and a value. It decides the whole
// match, because a name may hold "?" and trying every one of a long run takes quadratic time.
func queryStarts(text string, i int) int {
	for i < len(text) {
		if text[i] != '?' && text[i] != '&' {
			i++
			continue
		}
		j := i + 1
		for j < len(text) && !isQueryStop(text[j]) && text[j] != '=' {
			j++
		}
		if j > i+1 && j+1 < len(text) && text[j] == '=' && !isQueryStop(text[j+1]) {
			return i
		}
		i = j // every "?" before j ends at the same byte
	}
	return -1
}

// isQueryStop is [&#\s"'<>].
func isQueryStop(c byte) bool {
	switch c {
	case '&', '#', '"', '\'', '<', '>':
		return true
	}
	return isSpaceByte(c)
}

// findIPv6 returns what reIPv6.FindAllStringIndex(text, -1) returns. A match is hex digits
// and at least two colons, so each run of those bytes is searched on its own.
func findIPv6(text string) [][]int {
	var locs [][]int
	start, colons := 0, 0
	for i := 0; i <= len(text); i++ {
		if i < len(text) {
			c := text[i]
			if c == ':' {
				colons++
				continue
			}
			if isDigit(c) || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F' {
				continue
			}
		}
		if colons >= 2 {
			for _, loc := range reIPv6.FindAllStringIndex(text[start:i], -1) {
				locs = append(locs, shift(loc, start))
			}
		}
		start, colons = i+1, 0
	}
	return locs
}
