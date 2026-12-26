package privacy

import (
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

// textHints summarizes character classes present in a string in a single byte pass.
type textHints uint32

const (
	hintDigit textHints = 1 << iota
	hintUpper
	hintSpace
	hintAt
	hintPercent
	hintColon
	hintEq
	hintDot
	hintDash
	hintUnderscore
	hintSlash
	hintPlus
	hintQuery
	hintAngle
	hintNonASCII
	hintSpaceUpper
)

// scanHints scans s once to collect character-class hints and count digits.
func scanHints(s string) (textHints, int) {
	var h textHints
	digits := 0
	prevSpace := false
	for i := 0; i < len(s); i++ {
		c := s[i]
		isSp := false
		switch {
		case c >= 'a' && c <= 'z':
		case c >= '0' && c <= '9':
			h |= hintDigit
			digits++
		case c >= 'A' && c <= 'Z':
			h |= hintUpper
			if prevSpace {
				h |= hintSpaceUpper
			}
		case c == ' ' || c == '\t' || c == '\n' || c == '\r':
			h |= hintSpace
			isSp = true
		case c == ':':
			h |= hintColon
		case c == '=':
			h |= hintEq
		case c == '.':
			h |= hintDot
		case c == '-':
			h |= hintDash
		case c == '_':
			h |= hintUnderscore
		case c == '/':
			h |= hintSlash
		case c == '@':
			h |= hintAt
		case c == '%':
			h |= hintPercent
		case c == '+':
			h |= hintPlus
		case c == '?' || c == '&':
			h |= hintQuery
		case c == '<':
			h |= hintAngle
		case c >= 0x80:
			h |= hintNonASCII | hintUpper
			if prevSpace {
				h |= hintSpaceUpper
			}
		}
		prevSpace = isSp
	}
	return h, digits
}

// hasFieldSeparator returns true if s contains '=', '%3D'/'%3d', or a ':' that could
// belong to a key:value field (not a HH:MM:SS timestamp or standard log level like "ERROR:").
func hasFieldSeparator(s string, h textHints) bool {
	if h&hintEq != 0 {
		return true
	}
	if h&hintPercent != 0 && containsFoldASCII(s, "%3d") {
		return true
	}
	if h&hintColon == 0 {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] != ':' {
			continue
		}
		// Skip :: (PHP static call / IPv6)
		if i+1 < len(s) && s[i+1] == ':' {
			i++
			continue
		}
		// Skip digit:digit timestamps (20:01:00, +00:00) unless preceded by a letter (e.g. street1:123)
		if i > 0 && s[i-1] >= '0' && s[i-1] <= '9' && i+1 < len(s) && s[i+1] >= '0' && s[i+1] <= '9' {
			d := i - 1
			for d > 0 && s[d-1] >= '0' && s[d-1] <= '9' {
				d--
			}
			if d == 0 || !isWordByte(s[d-1]) { // no digit can stand there
				continue
			}
		}
		// Skip standard Monolog/syslog level prefixes ("INFO:", "ERROR:", "WARNING:", etc.)
		if isLogLevelColon(s, i) {
			continue
		}
		return true
	}
	return false
}

func isLogLevelColon(s string, colonIdx int) bool {
	// Walk backwards over ASCII uppercase letters
	start := colonIdx
	for start > 0 && s[start-1] >= 'A' && s[start-1] <= 'Z' {
		start--
	}
	switch s[start:colonIdx] {
	case "DEBUG", "INFO", "NOTICE", "WARN", "WARNING", "ERROR", "CRITICAL", "ALERT", "EMERGENCY", "FATAL", "CONTEXT":
		return start == 0 || s[start-1] == '.' || s[start-1] == ' ' || s[start-1] == '['
	}
	return false
}

func containsAnyExact(s string, needles ...string) bool {
	for _, n := range needles {
		if strings.Contains(s, n) {
			return true
		}
	}
	return false
}

var (
	secretHints = newWords("pass", "pwd", "secret", "token", "key", "auth", "session",
		"cookie", "sig", "phpsessid", "frontend", "adminhtml")
	personalHints = newWords("name", "imi", "nazwisk", "street", "address", "post", "zip",
		"city", "ulic", "miast", "kod", "phone", "mobile", "fax",
		"telef", "order_", "orderid", "orderno", "ordernu", "orderin", "increment", "zam")
	labelledPhoneHints = newWords("tel", "phone", "mobile", "kom", "fax")
	orderHints         = newWords("order", "zam", "increment")
	authHints          = newWords("bearer", "basic", "token")
	streetHints        = newWords("ulica", "aleja", "aleje", "osiedle", "plac")
)

func maybeSecretField(s string) bool { return secretHints.in(s) }

func maybePersonalField(s string) bool { return personalHints.in(s) }

// maybeKnownKeyPrefix checks in one pass for sk-/pk-/rk-/gh*_/xox*-/AKIA.
func maybeKnownKeyPrefix(s string) bool {
	n := len(s)
	if n < 15 {
		return false
	}
	for i := 0; i < n-3; i++ {
		switch s[i] {
		case 's', 'p', 'r':
			if s[i+1] == 'k' && (s[i+2] == '-' || s[i+2] == '_') {
				return true
			}
		case 'g':
			if s[i+1] == 'h' && s[i+3] == '_' {
				return true
			}
		case 'x':
			if s[i+1] == 'o' && s[i+2] == 'x' && i+4 < n && s[i+4] == '-' {
				return true
			}
		case 'A':
			if s[i+1] == 'K' && s[i+2] == 'I' && s[i+3] == 'A' {
				return true
			}
		}
	}
	return false
}

func maybeLabelledPhone(s string) bool { return labelledPhoneHints.in(s) }

func maybeOrderWord(s string) bool { return orderHints.in(s) }

func maybePolishStreet(s string, h textHints) bool {
	if h&hintDot != 0 && containsAnyExact(s, "ul.", "al.", "os.", "pl.") {
		return true
	}
	return streetHints.in(s)
}

// maybeEnglishStreet checks if s has a house number followed by a capitalised word (e.g. "221B Baker").
func maybeEnglishStreet(s string) bool {
	n := len(s)
	for i := 0; i < n-2; i++ {
		if s[i] >= '0' && s[i] <= '9' {
			j := i + 1
			if j < n && ((s[j] >= 'A' && s[j] <= 'Z') || (s[j] >= 'a' && s[j] <= 'z')) {
				j++
			}
			if j+1 < n && s[j] == ' ' && s[j+1] >= 'A' && s[j+1] <= 'Z' {
				return true
			}
		}
	}
	return false
}

// maybeHonorific checks in one pass for Mr/Mrs/Ms/Dr/Pan/Pani/Państwo.
func maybeHonorific(s string) bool {
	n := len(s)
	for i := 0; i < n-2; i++ {
		switch s[i] {
		case 'M':
			if s[i+1] == 'r' || s[i+1] == 's' {
				return true
			}
		case 'D':
			if s[i+1] == 'r' && (s[i+2] == '.' || s[i+2] == ' ') {
				return true
			}
		case 'P':
			if s[i+1] == 'a' && (s[i+2] == 'n' || s[i+2] >= 0x80) {
				return true
			}
		}
	}
	return false
}

func maybeRoleWord(s string) bool {
	// reRoleName requires whitespace and a capital after the role. Leave non-ASCII initials to the regexp.
	for _, role := range []string{"customer", "client", "klient", "klienta", "klientka", "klientki", "recipient", "odbiorca", "buyer", "kupujący"} {
		rest := s
		for {
			_, after, found := strings.Cut(rest, role)
			if !found {
				break
			}
			i := 0
			for i < len(after) && isSpaceByte(after[i]) {
				i++
			}
			if i > 0 && i < len(after) && (isUpper(after[i]) || after[i] >= utf8.RuneSelf) {
				return true
			}
			rest = after
		}
	}
	return false
}

func maybeIPv6(s string) bool {
	return strings.Contains(s, "::") || strings.Count(s, ":") >= 7
}

// maybePolishPostcode checks if s contains \d\d-\d\d\d.
func maybePolishPostcode(s string) bool {
	for i := 2; i+3 < len(s); i++ {
		if s[i] == '-' &&
			s[i-2] >= '0' && s[i-2] <= '9' &&
			s[i-1] >= '0' && s[i-1] <= '9' &&
			s[i+1] >= '0' && s[i+1] <= '9' &&
			s[i+2] >= '0' && s[i+2] <= '9' &&
			s[i+3] >= '0' && s[i+3] <= '9' {
			return true
		}
	}
	return false
}

// maybeUKPostcode checks if s contains " \d[A-Z]{2}".
func maybeUKPostcode(s string) bool {
	for i := 0; i+3 < len(s); i++ {
		if s[i] == ' ' &&
			s[i+1] >= '0' && s[i+1] <= '9' &&
			s[i+2] >= 'A' && s[i+2] <= 'Z' &&
			s[i+3] >= 'A' && s[i+3] <= 'Z' {
			return true
		}
	}
	return false
}

// maybeNationalPhone checks if s has a separator (' ' or '-') followed by 3 digits
// and preceded by a digit or ')'.
func maybeNationalPhone(s string) bool {
	for i := 1; i+3 < len(s); i++ {
		c := s[i]
		if (c == ' ' || c == '-') &&
			(s[i-1] == ')' || (s[i-1] >= '0' && s[i-1] <= '9')) &&
			s[i+1] >= '0' && s[i+1] <= '9' &&
			s[i+2] >= '0' && s[i+2] <= '9' &&
			s[i+3] >= '0' && s[i+3] <= '9' {
			return true
		}
	}
	return false
}

// maskCardsFast replaces 13-19 digit card-like numbers (with optional single spaces or dashes)
// bounded by non-alphanumeric characters, not preceded by '.' nor followed by '.' + digit;
// before ',' + digit only a number with a valid check digit is taken.
func maskCardsFast(text string) string {
	n := len(text)
	var b strings.Builder
	cursor := 0
	i := 0
	for i < n {
		if text[i] < '0' || text[i] > '9' {
			i++
			continue
		}
		start := i
		// Check left boundary: (?<![A-Za-z0-9.])
		if start > 0 {
			prev := text[start-1]
			if (prev >= 'a' && prev <= 'z') || (prev >= 'A' && prev <= 'Z') || (prev >= '0' && prev <= '9') || prev == '.' {
				for i < n && text[i] >= '0' && text[i] <= '9' {
					i++
				}
				continue
			}
		}
		digits := 1
		end := start + 1
		firstRunEnd := start + 1
		for firstRunEnd < n && text[firstRunEnd] >= '0' && text[firstRunEnd] <= '9' {
			firstRunEnd++
		}
		lastValidEnd := -1
		for digits < 19 && end < n {
			if digits >= 13 && (text[end] == ' ' || text[end] == '-') {
				lastValidEnd = end
			}
			if text[end] >= '0' && text[end] <= '9' {
				digits++
				end++
			} else if (text[end] == ' ' || text[end] == '-') && end+1 < n && text[end+1] >= '0' && text[end+1] <= '9' {
				digits++
				end += 2
			} else {
				break
			}
		}
		if digits >= 13 {
			// Check right boundary: (?![A-Za-z0-9]|[.,]\d)
			matchEnd := end
			ok := true
			if matchEnd < n {
				next := text[matchEnd]
				if (next >= 'a' && next <= 'z') || (next >= 'A' && next <= 'Z') || (next >= '0' && next <= '9') {
					ok = false
				} else if (next == '.' || next == ',') && matchEnd+1 < n && text[matchEnd+1] >= '0' && text[matchEnd+1] <= '9' {
					// A comma also parts list items and CSV columns: a valid card number is one.
					ok = next == ',' && luhnValid(cardDigits(text[start:matchEnd]))
				}
			}
			if !ok && lastValidEnd > 0 {
				matchEnd = lastValidEnd
				ok = true
			}
			if ok {
				if cursor == 0 {
					b.Grow(n)
				}
				b.WriteString(text[cursor:start])
				b.WriteString(Card)
				cursor = matchEnd
				i = matchEnd
				continue
			}
		}
		i = firstRunEnd
	}
	if cursor == 0 {
		return text
	}
	b.WriteString(text[cursor:])
	return b.String()
}

// cardDigits is s without the spaces and dashes between the digits.
func cardDigits(s string) string {
	return strings.Map(func(r rune) rune {
		if r == ' ' || r == '-' {
			return -1
		}
		return r
	}, s)
}

// maskIPv4Fast replaces dotted-quad IPv4 addresses (0-255 per octet) while preserving
// software versions like "Shopware/6.7.17.1".
func maskIPv4Fast(text string) string {
	n := len(text)
	var b strings.Builder
	cursor := 0
	i := 0
	for i < n {
		if text[i] < '0' || text[i] > '9' {
			i++
			continue
		}
		start := i
		if start > 0 && (isWordByte(text[start-1]) || text[start-1] == '.') {
			for i < n && text[i] >= '0' && text[i] <= '9' {
				i++
			}
			continue
		}
		// Parse 4 octets
		pos := start
		valid := true
		for oct := 0; oct < 4; oct++ {
			if oct > 0 {
				if pos >= n || text[pos] != '.' {
					valid = false
					break
				}
				pos++
			}
			if pos >= n || text[pos] < '0' || text[pos] > '9' {
				valid = false
				break
			}
			val := 0
			d := 0
			for pos < n && text[pos] >= '0' && text[pos] <= '9' && d < 3 {
				val = val*10 + int(text[pos]-'0')
				pos++
				d++
			}
			if val > 255 || (pos < n && text[pos] >= '0' && text[pos] <= '9') {
				valid = false
				break
			}
		}
		if valid {
			// Check right boundary (allow trailing sentence period '.', reject '.digit')
			// and software version pattern ("Shopware/6.7.17.1", not URL paths like "/api/ip/203.0.113.7").
			if pos < n && (isWordByte(text[pos]) || (text[pos] == '.' && pos+1 < n && text[pos+1] >= '0' && text[pos+1] <= '9')) {
				valid = false
			} else if isSoftwareVersionPrefix(text, start) {
				valid = false
			}
		}
		if valid {
			if cursor == 0 {
				b.Grow(n)
			}
			b.WriteString(text[cursor:start])
			b.WriteString(IP)
			cursor = pos
			i = pos
			continue
		}
		i = start + 1
	}
	if cursor == 0 {
		return text
	}
	b.WriteString(text[cursor:])
	return b.String()
}

// isSoftwareVersionPrefix returns true when text[:ipStart] ends with a product/version prefix
// like "Shopware/" (capitalized token not preceded by '/'), distinguishing versions from URL paths.
func isSoftwareVersionPrefix(text string, ipStart int) bool {
	if ipStart < 2 || text[ipStart-1] != '/' {
		return false
	}
	w := ipStart - 1
	for w > 0 && ((text[w-1] >= 'a' && text[w-1] <= 'z') || (text[w-1] >= 'A' && text[w-1] <= 'Z') || (text[w-1] >= '0' && text[w-1] <= '9') || text[w-1] == '-' || text[w-1] == '_') {
		w--
	}
	if w == ipStart-1 {
		return false
	}
	if w > 0 && text[w-1] == '/' {
		return false
	}
	return text[w] >= 'A' && text[w] <= 'Z'
}

// reTableName matches names of tables and indexes: at least three words of lower-case letters joined
// by underscores, each with at most four digits at its end. Agreed with the Shop Agent panel, which
// uses the same expression.
var reTableName = regexp.MustCompile(`^[a-z]{2,}[0-9]{0,4}(?:_[a-z]{2,}[0-9]{0,4}){2,}$`)

// maskLongTokensFast replaces 32+ char [A-Za-z0-9_-] tokens containing both a letter and a digit,
// except table names.
func maskLongTokensFast(text string) string {
	n := len(text)
	if n < 32 {
		return text
	}
	var b strings.Builder
	cursor := 0
	i := 0
	for i < n {
		if !isTokenByte(text[i]) {
			i++
			continue
		}
		start := i
		hasAlpha, hasNum := false, false
		for i < n && isTokenByte(text[i]) {
			c := text[i]
			if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') {
				hasAlpha = true
			} else if c >= '0' && c <= '9' {
				hasNum = true
			}
			i++
		}
		if i-start >= 32 && hasAlpha && hasNum {
			s, e := start, i
			for s < e && text[s] == '-' {
				s++
			}
			for e > s && text[e-1] == '-' {
				e--
			}
			if e-s >= 32 && !reTableName.MatchString(text[s:e]) {
				if cursor == 0 {
					b.Grow(n)
				}
				b.WriteString(text[cursor:s])
				b.WriteString(Token)
				cursor = e
			}
		}
	}
	if cursor == 0 {
		return text
	}
	b.WriteString(text[cursor:])
	return b.String()
}

func isTokenByte(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_' || c == '-'
}

// isUpperNameRune mirrors _UP = "A-ZÀ-ÖØ-ÞĄĆĘŁŃŚŹŻ".
func isUpperNameRune(r rune) bool {
	if r >= 'A' && r <= 'Z' {
		return true
	}
	if r < 0x80 {
		return false
	}
	if (r >= 0x00C0 && r <= 0x00D6) || (r >= 0x00D8 && r <= 0x00DE) {
		return true
	}
	switch r {
	case 'Ą', 'Ć', 'Ę', 'Ł', 'Ń', 'Ś', 'Ź', 'Ż':
		return true
	}
	return false
}

// isLowerNameRune mirrors _LOW = "a-zß-öø-ÿąćęłńśźż".
func isLowerNameRune(r rune) bool {
	if r >= 'a' && r <= 'z' {
		return true
	}
	if r < 0x80 {
		return false
	}
	if (r >= 0x00DF && r <= 0x00F6) || (r >= 0x00F8 && r <= 0x00FF) {
		return true
	}
	switch r {
	case 'ą', 'ć', 'ę', 'ł', 'ń', 'ś', 'ź', 'ż':
		return true
	}
	return false
}

// scanCapWord checks if s[i:] starts with a capitalised word (including double-barrelled)
// and returns the end byte index, or -1.
func scanCapWord(s string, i int) int {
	r, sz := utf8.DecodeRuneInString(s[i:])
	if !isUpperNameRune(r) {
		return -1
	}
	j := i + sz
	lowCount := 0
	for j < len(s) {
		r, sz = utf8.DecodeRuneInString(s[j:])
		if !isLowerNameRune(r) {
			break
		}
		j += sz
		lowCount++
	}
	if lowCount == 0 {
		return -1
	}
	if j < len(s) && s[j] == '-' {
		r2, sz2 := utf8.DecodeRuneInString(s[j+1:])
		if isUpperNameRune(r2) {
			k := j + 1 + sz2
			low2 := 0
			for k < len(s) {
				r2, sz2 = utf8.DecodeRuneInString(s[k:])
				if !isLowerNameRune(r2) {
					break
				}
				k += sz2
				low2++
			}
			if low2 > 0 {
				j = k
			}
		}
	}
	return j
}

// maskListedNamesFast scans for runs of 2+ capitalised words and replaces a listed first name
// plus the 1-2 capitalised words after it with [name].
func maskListedNamesFast(text string) string {
	n := len(text)
	var b strings.Builder
	cursor := 0
	i := 0
	for i < n {
		c := text[i]
		if c < 0x80 && (c < 'A' || c > 'Z') {
			i++
			continue
		}
		if isWordRuneBefore(text, i) {
			_, sz := utf8.DecodeRuneInString(text[i:])
			i += sz
			continue
		}
		end1 := scanCapWord(text, i)
		if end1 < 0 {
			_, sz := utf8.DecodeRuneInString(text[i:])
			i += sz
			continue
		}
		var words [][2]int
		words = append(words, [2]int{i, end1})
		pos := end1
		for pos < n {
			wsStart := pos
			for pos < n {
				r, sz := utf8.DecodeRuneInString(text[pos:])
				if !unicode.IsSpace(r) {
					break
				}
				pos += sz
			}
			if pos == wsStart || pos >= n {
				break
			}
			wEnd := scanCapWord(text, pos)
			if wEnd < 0 {
				break
			}
			words = append(words, [2]int{pos, wEnd})
			pos = wEnd
		}
		runEnd := words[len(words)-1][1]
		if len(words) >= 2 {
			for k := 0; k < len(words)-1; k++ {
				if _, ok := firstNames[text[words[k][0]:words[k][1]]]; ok {
					lastIdx := k + 2
					if lastIdx >= len(words) {
						lastIdx = len(words) - 1
					}
					if cursor == 0 {
						b.Grow(n)
					}
					b.WriteString(text[cursor:words[k][0]])
					b.WriteString(Name)
					cursor = words[lastIdx][1]
					k = lastIdx
				}
			}
		}
		i = runEnd
	}
	if cursor == 0 {
		return text
	}
	b.WriteString(text[cursor:])
	return b.String()
}
