package privacy

import (
	"net/netip"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	secretNamesPattern = `pass(?:word|wd)?|pwd|secret|token|api[_-]?key|apikey|access[_-]?key|auth(?:orization)?|` +
		`session(?:id)?|cookie|signature|sig|private[_-]?key|client[_-]?secret|key|phpsessid|frontend|` +
		`adminhtml|form_key`

	personalNamePattern    = `first_?name|last_?name|middle_?name|full_?name|sur_?name|customer_?name|contact_?name|imi[eę]|nazwisko`
	personalAddressPattern = `street(?:_?\d)?|address(?:_?(?:line_?)?\d)?|post_?code|postal_?code|zip(?:_?code)?|city|ulica|miasto|kod_?pocztowy`
	personalPhonePattern   = `tele?phone(?:_?number)?|phone(?:_?number)?|mobile_?(?:phone|number)|fax|telefon`
	personalOrderPattern   = `order_?(?:id|no|number|increment_?id)|increment_?id|numer_?zam[oó]wienia`

	secretSuffix = `(?:(?:\\?["'])?\s*(?:=>|=|%3D|:)\s*|\]?(?:\[\w*\]){0,9}\s*(?:=|%3D)[ \t]*)`
	// lateSecretSuffix finds what the first pass leaves: a bracket before the closing quote
	// ("login[password]":), and a value on another line than its separator.
	lateSecretSuffix = `(?:(?:\](?:\[\w*\]){0,9}|(?:\[\w*\]){1,9})\]?\\?["']\s*(?:=>|=|:)\s*|` +
		`\\?["']?(?:[^\S\n]*\n\s*(?:=|%3D|:)\s*|\s*(?:=|%3D|:)[^\S\n]*\n\s*))`
	printRSecretSuffix   = `(?::protected|:[\w\\]+:private)?\]\s*=>[ \t]*`
	printRPersonalSuffix = `\]\s*=>\s*`
	personalSuffix       = `(?:\]?\[\w*\])*\]?(?:\\?["'])?\s*(?:=>|=|%3D|:)\s*`

	anyPersonalPattern = personalNamePattern + `|` + personalAddressPattern + `|` + personalPhonePattern + `|` + personalOrderPattern

	upChars  = "A-ZÀ-ÖØ-ÞĄĆĘŁŃŚŹŻ"
	lowChars = "a-zß-öø-ÿąćęłńśźż"
	capWord  = `[` + upChars + `][` + lowChars + `]+(?:-[` + upChars + `][` + lowChars + `]+)?`
)

var (
	reLeadingRequestID = regexp.MustCompile(`^\[request_id:[0-9a-fA-F]{20}\]`)

	reSecretKey   = regexp.MustCompile(`(?i)(?:` + secretNamesPattern + `)$`)
	reBracketIdx  = regexp.MustCompile(`\[\d*\]`)
	rePersonalKey = []struct {
		placeholder string
		re          *regexp.Regexp
	}{
		{Name, regexp.MustCompile(`(?i)(?:` + personalNamePattern + `)$`)},
		{Address, regexp.MustCompile(`(?i)(?:` + personalAddressPattern + `)$`)},
		{Phone, regexp.MustCompile(`(?i)(?:` + personalPhonePattern + `)$`)},
		{Order, regexp.MustCompile(`(?i)(?:` + personalOrderPattern + `)$`)},
	}

	rePlaceholderExact = regexp.MustCompile(`^\[(?:secret|token|email|ip|card|name|address|phone|order|query)\]`)

	// 1. Cookie / Set-Cookie header
	reCookieHeader = regexp.MustCompile(`(?im)\b((?:set-)?cookie\s*:\s*)[^\r\n]*`)

	// 2. JWT
	reJWT = regexp.MustCompile(`\beyJ[\w-]{5,}\.[\w-]{5,}\.[\w-]{5,}`)

	// 3. Authorization bearer/basic/token
	reAuthHeader = regexp.MustCompile(`(?i)\b(bearer|basic|token)(\s+)[\w.~+/=-]{8,}`)

	// 3b. An Authorization value with its scheme, whose credential may outlive rule 5
	reAuthScheme = regexp.MustCompile(`(?i)authorization(?:\\?["'])?[ \t]*(?:=>|=|:)[ \t]*(?:\\?["'])?` +
		`(?:basic|bearer|token|digest|oauth|api-?key|key|hoba|mutual|negotiate|ntlm|aws4-hmac-sha256|sharedkey|hmac|jwt|splunk|ssws|geniekey|hawk|signature)[ \t]`)
	// What follows an Authorization scheme that rule 5 took for the value: a list of
	// name=value parameters, or one credential
	reAuthLeft = regexp.MustCompile(`(?i)authorization(?:\\?["'])?[ \t]*(?:=>|=|:)[ \t]*(?:\\?["'])?\[secret\][ \t]+`)
	reAuthList = regexp.MustCompile(`^[\w-]+[ \t]*=[ \t]*[^=\s,;]`)
	reAuthOne  = regexp.MustCompile(`^[^\s,;"'<>\\]+`) // one credential without quotes

	// The rest of a URL query value behind an apostrophe, as in O'Keefe
	reQueryTail = regexp.MustCompile(`([?&][^=&#\s"'<>?]+=)(?:\[query\])?(?:'+[\p{L}\p{N}%][^&#\s"'<>]*)+`)

	// What is glued to the "[secret]" of a password
	reGluedSecret = regexp.MustCompile(`(?i)((?:pass(?:word|wd)?|pwd)(?:\]?(?:\[\w*\]){0,9})(?:\\?["'])?[ \t]*` +
		`(?:=>|=|%3D|:)[ \t]*\[secret\])([^\s&,;"'}<>\\]+)`)

	// An e-mail address in any alphabet, and one of which rule 8 took only a part
	reUnicodeEmail = regexp.MustCompile(`[\p{L}\p{M}\p{N}_.+-]+(?:@|%40)[\p{L}\p{M}\p{N}_-]+(?:\.[\p{L}\p{M}\p{N}_-]+)+`)
	reEmailEnd     = regexp.MustCompile(`\[email\][\p{L}\p{M}\p{N}_-]*(?:\.[\p{L}\p{M}\p{N}_-]+)*`)
	reEmailStart   = regexp.MustCompile(`[\p{L}\p{M}\p{N}_.+-]*[\p{L}\p{M}]\[email\]`)

	// What every form field of the later personal pass holds; that search is not cheap.
	reFormLabel = regexp.MustCompile(`(?i)[\w\]]\[(?:address|phone|order)\]`)

	reFormIndexes = regexp.MustCompile(`^(?:\[\w*\]){1,9}`)

	// 4. user:pass@ in URL
	reURLCreds = regexp.MustCompile(`://([^/\s:@]+:[^/\s@]+)@`)

	// 5a. print_r secret field: [password] => ...
	rePrintRSecret = regexp.MustCompile(`(?i)\[[\w-]*?(?:` + secretNamesPattern + `)` + printRSecretSuffix)

	// 5b. Generic secret field prefix: name=val, name: val, "name": "val", \"name\":\"val\", 'name' => 'val', login[name]=val
	reSecretFieldPrefix = regexp.MustCompile(
		`(?i)((?:\\?["'])?[\w-]*?(?:` + secretNamesPattern + `)` + secretSuffix + `)`,
	)

	reLateSecretFieldPrefix = regexp.MustCompile(
		`(?i)((?:\\?["'])?[\w-]*?(?:` + secretNamesPattern + `)` + lateSecretSuffix + `)`,
	)

	// 6. Known key prefixes
	reKnownKeyPrefix = regexp.MustCompile(
		`\b(?:sk|pk|rk)[-_](?:live|test|ant|proj)?[-_]?[\w-]{12,}|\bgh[pousr]_\w{20,}|\bxox[abprs]-[\w-]{10,}|\bAKIA[0-9A-Z]{16}\b`,
	)

	// 7. Name before email: Jan Kowalski <jan@example.com>
	reNameBeforeEmail = regexp.MustCompile(capWord + `(?:\s+` + capWord + `){1,3}\s*<[^<>\s@]+(?:@|%40)`)

	// 8. Email (including %40)
	reEmail = regexp.MustCompile(`(?i)[\w.+-]+(?:@|%40)[\w-]+(?:\.[\w-]+)+`)

	// 9. Phones
	reIntlPhone     = regexp.MustCompile(`\+\d[\d ()-]{6,20}\d`)
	reLabelledPhone = regexp.MustCompile(`(?i)\b((?:tel|phone|telefon|telephone|mobile|kom|komórka|fax)\b\.?(?:\s+(?:nr|no)\b\.?)?\s*(?:[:=]\s*)?)(\+?\d[\d ()-]{5,18}\d)`)
	reNationalPhone = regexp.MustCompile(`(?:\(\d{3}\) ?|\d{3}-)\d{3}-\d{4}|\d{3}[ -]\d{3}[ -]\d{3}|\(?\d{2}\)?[ -]\d{3}[ -]\d{2}[ -]\d{2}|0\d{2,4} \d{3,4} ?\d{3,4}`)
	reExtension     = regexp.MustCompile(`(?i)\[phone\][ \t]+(?:(?:ext(?:ension)?|wew(?:n(?:ętrzny)?)?)[.:]?[ \t]*|x)\d+(?:-\d+)*\b`)

	// 12. IPv4 (handled by maskIPv4Fast)

	// 13. IPv6
	reIPv6 = regexp.MustCompile(`(?i)(?:[0-9a-f]{0,4}:){2,7}[0-9a-f]{0,4}`)
	// Apache writes address:port without brackets.
	reIPv6Port = regexp.MustCompile(`^:\d{1,5}(?::?$|:?[^\w:])`)

	// 14a. print_r personal field: [street] => ...
	rePrintRPersonal = regexp.MustCompile(`(?i)\[(?P<key>[\w-]*?(?:` + anyPersonalPattern + `))` + printRPersonalSuffix)

	// 14b. Generic personal field prefix
	rePersonalFieldPrefix = regexp.MustCompile(
		`(?i)((?:\\?["'])?(?P<key>[\w-]*?(?:` + anyPersonalPattern + `))` + personalSuffix + `)`,
	)

	// 15. Magento invalid value message
	reInvalidValue = regexp.MustCompile(`(Invalid value of ")([^"\n]*)("(?: provided for the ([\w ]{1,40}?) field)?)?`)

	// 16. Order numbers
	reOrderWord = regexp.MustCompile(
		`(?i)(\b(?:orders?|zamówieni(?:e|a|u|em)|zam\.|increment[_ ]id)\s*(?:(?:no|nr|number|numer|id)\b\.?\s*(?:[:#=]\s*)?|[:#=]\s*)#?\s*|\b(?:orders?|zamówieni(?:e|a|u|em)|zam\.|increment[_ ]id)\s+)(\d(?:[\d-]*\d)?)\b`,
	)
	reOrderURL = regexp.MustCompile(`(?i)(\border(?:_id|-received)/)\d+`)

	// 17. Street addresses
	rePolishStreet = regexp.MustCompile(
		`(?:(?:ul|al|os|pl)\.|(?i:ulica|aleja|aleje|osiedle|plac)\b)\s*(?:\d{1,2}\s+)?` + capWord +
			`(?:\s+(?:` + capWord + `|[IVX]+\b)){0,3}(?:\s+\d+[A-Za-z]?(?:\s*/\s*\d+[A-Za-z]?)?(?:\s*(?:m\.|lok\.)\s*\d+)?)?`,
	)
	reEnglishStreet = regexp.MustCompile(
		`\b\d{1,5}[A-Za-z]?\s+(?:[A-Z][a-z]+\s+){1,3}(?:Street|St|Road|Rd|Avenue|Ave|Lane|Ln|Drive|Dr|Boulevard|Blvd|Way|Close|Crescent|Terrace|Square|Place)\b\.?`,
	)

	// 18. Postcodes
	rePolishPostcode = regexp.MustCompile(`\d{2}-\d{3}(?:\s+` + capWord + `(?:[ -]` + capWord + `)?)?`)
	reUKPostcode     = regexp.MustCompile(`\b[A-Z]{1,2}\d[A-Z\d]? \d[A-Z]{2}\b`)

	// 19. Names (honorific, role word)
	reHonorificName = regexp.MustCompile(`((?:Mr|Mrs|Ms|Dr|Pan|Pani|Państwo)\.?\s+)` + capWord + `(?:\s+` + capWord + `)?`)
	reRoleName      = regexp.MustCompile(`((?:customer|client|klient|klienta|klientka|klientki|recipient|odbiorca|buyer|kupujący)\s+)` + capWord + `(?:\s+` + capWord + `){1,2}`)

	// 20. URL query values
	reURLQuery = regexp.MustCompile(`([?&])([^=&#\s"'<>]+=)([^&#\s"'<>]+)`)

	// 21. Calls that PHP traces print with a password among the arguments
	rePasswordCall = regexp.MustCompile(`(?:\b(?:PDO|mysqli|wpdb)->__construct|\bmysqli->(?:real_)?connect|\bPDO::connect|` +
		`\b(?:_getPDO|mysqli_connect|mysqli_real_connect|password_verify|password_hash))\(`)

	// Helper regexes for block/value parsing
	reExported    = regexp.MustCompile(`(?i)^(?:(?:\(object\)\s*)?array\s*\(|[\w\\]+::__set_state\()`)
	rePrintRBlock = regexp.MustCompile(`^(?:Array|[\w\\]+ (?:Object|Enum(?::\w+)?))\s*\(`)
	reValueOpen   = regexp.MustCompile(`(?i)^(?:(?:=>|[:=]|%3D)\s*(?:(?:(?:\(object\)\s*)?array\s*\(|[\w\\]+::__set_state\()|[\[{"'])|=>\s*\()`)
	reReasonWord  = regexp.MustCompile(`^(?:not|is|must|cannot|invalid|failed|already|too|was|should|missing|required|empty)\b`)
	reNextPersKey = regexp.MustCompile(`(?i)^[\w-]*?(?:` + anyPersonalPattern + `)\s*(?:=|%3D|:)`)
	rePlainTail   = regexp.MustCompile(`^[^\s\d]*\d\S*(?:\s+[^\s\d]*\d\S*)*`)
)

var (
	// Every name in the patterns above begins with one of these words: one without is never found.
	secretWords = newWords("pass", "pwd", "secret", "token", "api", "access", "auth", "session",
		"cookie", "sig", "private", "client", "key", "phpsessid", "frontend", "adminhtml", "form_key")
	personalWords = newWords("first", "last", "middle", "full", "sur", "customer", "contact", "imi", "nazwisko",
		"street", "address", "post", "zip", "city", "ulica", "miasto", "kod",
		"tel", "phone", "mobile", "fax", "order", "increment", "numer")

	secretFields   = newKeyed(reSecretFieldPrefix, secretWords, secretNamesPattern, secretSuffix)
	lateSecrets    = newKeyed(reLateSecretFieldPrefix, secretWords, secretNamesPattern, lateSecretSuffix)
	printRSecrets  = newKeyed(rePrintRSecret, secretWords, secretNamesPattern, printRSecretSuffix)
	personalFields = newKeyed(rePersonalFieldPrefix, personalWords, anyPersonalPattern, personalSuffix)
	printRPersonal = newKeyed(rePrintRPersonal, personalWords, anyPersonalPattern, printRPersonalSuffix)

	labelledPhones = newStartsAt(reLabelledPhone, 0, wordStarts(labelledPhoneHints))
	nationalPhones = newStartsAt(reNationalPhone, 24, nationalPhoneStarts)
	orderWords     = newStartsAt(reOrderWord, 0, wordStarts(orderHints))
	englishStreets = newStartsAt(reEnglishStreet, 0, houseNumberStarts)
	ukPostcodes    = newStartsAt(reUKPostcode, 0, ukPostcodeStarts)
	urlQueries     = newStartsAt(reURLQuery, 0, queryStarts)
)

// IsSecretKey returns true if key names a secret field (password, token, api_key, etc.).
func IsSecretKey(key string) bool {
	if !maybeSecretField(key) {
		return false
	}
	clean := key
	if strings.IndexByte(clean, '[') >= 0 {
		clean = reBracketIdx.ReplaceAllString(clean, "")
	}
	clean = strings.TrimRight(clean, "]")
	return reSecretKey.MatchString(clean)
}

// PersonalPlaceholder returns the placeholder for a field named as customer data
// (including billing[firstname], street[0]), or "" for any other field.
func PersonalPlaceholder(key string) string {
	if !maybePersonalField(key) {
		return ""
	}
	clean := key
	if strings.IndexByte(clean, '[') >= 0 {
		clean = reBracketIdx.ReplaceAllString(clean, "")
	}
	clean = strings.TrimRight(clean, "]")
	for _, pk := range rePersonalKey {
		loc := pk.re.FindStringIndex(clean)
		if loc == nil {
			continue
		}
		if validKeyStart(clean, loc[0]) {
			return pk.placeholder
		}
	}
	return ""
}

// validKeyStart mirrors _KEY_START: start of string, after _ or non-word char, or at a camelCase hump.
func validKeyStart(s string, idx int) bool {
	if idx == 0 {
		return true
	}
	prev := s[idx-1]
	if prev == '_' || !isWordByte(prev) {
		return true
	}
	// camelCase hump: lowercase ASCII before uppercase ASCII
	if prev >= 'a' && prev <= 'z' && idx < len(s) && s[idx] >= 'A' && s[idx] <= 'Z' {
		return true
	}
	return false
}

func isWordByte(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '_'
}

func isWordRuneBefore(s string, idx int) bool {
	if idx <= 0 {
		return false
	}
	r, _ := utf8.DecodeLastRuneInString(s[:idx])
	return unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_'
}

func isWordRuneAt(s string, idx int) bool {
	if idx >= len(s) {
		return false
	}
	r, _ := utf8.DecodeRuneInString(s[idx:])
	return unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_'
}

func hasDigit(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= '0' && s[i] <= '9' {
			return true
		}
	}
	return false
}

func applyBuiltinRules(text string) string {
	h, digitCount := scanHints(text)
	original := text

	// Fast exit for plain short identifiers (e.g. map keys "channel", "INFO", "main")
	if h&(hintDigit|hintAt|hintPercent|hintColon|hintEq|hintSpace|hintSlash|hintQuery|hintDot|hintDash|hintUnderscore) == 0 && len(text) < 15 &&
		strings.IndexByte(text, '\f') < 0 {
		return text
	}

	fieldSep := hasFieldSeparator(text, h)

	// 1. Cookie / Set-Cookie header
	if h&hintColon != 0 && containsFoldASCII(text, "cookie") {
		text = reCookieHeader.ReplaceAllString(text, "${1}"+Secret)
	}

	// 2. JWT
	if h&hintDot != 0 && strings.Contains(text, "eyJ") {
		text = reJWT.ReplaceAllString(text, Token)
	}

	// 3. Authorization bearer/basic/token
	if h&hintSpace != 0 && authHints.in(text) {
		text = reAuthHeader.ReplaceAllString(text, "${1}${2}"+Token)
	}

	// 4. user:pass@ in URL
	if h&(hintColon|hintSlash|hintAt) == (hintColon|hintSlash|hintAt) && strings.Contains(text, "://") {
		text = reURLCreds.ReplaceAllString(text, "://"+Secret+"@")
	}

	// 5. Secret-named fields (print_r and generic key=val / JSON / PHP array)
	secretsRead := fieldSep && maybeSecretField(text)
	if secretsRead {
		if h&hintEq != 0 && strings.Contains(text, "=>") && strings.Contains(text, "[") {
			text = maskPrintRSecrets(text)
		}
		text = maskSecretFields(text, &secretFields, false)
	}

	// 6. Keys with known prefixes (sk-, pk-, rk-, gh*_, xox*-, AKIA)
	if h&(hintDash|hintUnderscore|hintUpper) != 0 && maybeKnownKeyPrefix(text) {
		text = reKnownKeyPrefix.ReplaceAllString(text, Token)
	}

	// 7 & 8. Name before email + Email
	if h&hintAt != 0 || (h&hintPercent != 0 && strings.Contains(text, "%40")) {
		if h&hintAngle != 0 {
			text = maskNameBeforeEmail(text)
		}
		text = maskEmails(text)
	}

	// 9. Phones, extensions, 10. Cards, 11. Long tokens, 12. IPv4, 13. IPv6
	if h&hintDigit != 0 {
		if h&hintPlus != 0 {
			text = maskIntlPhones(text)
		}
		if digitCount >= 7 && maybeLabelledPhone(text) {
			text = maskLabelledPhones(text)
		}
		if digitCount >= 9 && maybeNationalPhone(text) {
			text = maskNationalPhones(text)
		}
		if strings.Contains(text, Phone) {
			text = stripPhoneExtensions(text)
		}
		if digitCount >= 13 {
			text = maskCardsFast(text)
		}
		if len(text) >= 32 {
			text = maskLongTokensFast(text)
		}
		if h&hintDot != 0 {
			text = maskIPv4Fast(text)
		}
	}
	if h&hintColon != 0 && maybeIPv6(text) {
		text = maskIPv6(text)
	}

	// 14. Personal-data-named fields (print_r and generic)
	if fieldSep && maybePersonalField(text) {
		if h&hintEq != 0 && strings.Contains(text, "=>") && strings.Contains(text, "[") {
			text = maskPrintRPersonal(text)
		}
		text = maskPersonalFields(text, false)
	}
	if strings.Contains(text, Phone) {
		text = stripPhoneExtensions(text)
	}

	// 15. Magento invalid-value message
	if h&hintSpace != 0 && strings.Contains(text, `Invalid value of "`) {
		text = maskInvalidValue(text)
	}

	// 16. Order numbers
	if h&hintDigit != 0 {
		if maybeOrderWord(text) {
			text = maskOrderNumbers(text)
		}
		if h&hintSlash != 0 && containsFoldASCII(text, "order") {
			text = reOrderURL.ReplaceAllString(text, "${1}"+Order)
		}
	}

	// 17. Street addresses (all require a space followed by a capitalised word or digit)
	if h&hintSpaceUpper != 0 || (h&(hintDot|hintUpper) == (hintDot|hintUpper) && strings.ContainsAny(text, "ulalosp")) {
		if maybePolishStreet(text, h) {
			text = maskPolishStreets(text)
		}
		if h&(hintDigit|hintSpaceUpper) == (hintDigit|hintSpaceUpper) && maybeEnglishStreet(text) {
			text = englishStreets.replaceAll(text, Address)
		}
	}

	// 18. Postcodes
	if h&hintDigit != 0 {
		if h&hintDash != 0 && maybePolishPostcode(text) {
			text = maskPolishPostcodes(text)
		}
		if h&(hintUpper|hintSpace) == (hintUpper|hintSpace) && maybeUKPostcode(text) {
			text = ukPostcodes.replaceAll(text, Address)
		}
	}

	// 19. Names (honorific, role word, listed first names — all require space + capitalised word)
	if h&hintSpaceUpper != 0 {
		if maybeHonorific(text) {
			text = maskHonorificNames(text)
		}
		if maybeRoleWord(text) {
			text = maskRoleNames(text)
		}
		text = maskListedNamesFast(text)
	}

	// 20. URL query values
	if h&(hintQuery|hintEq) == (hintQuery | hintEq) {
		text = maskURLQueries(text)
	}

	// 21. Password arguments, the whole list goes, with what other rules left of it.
	// Before the pass below, which could take the name of a call for a value.
	if maybePasswordCall(text) {
		text = maskPasswordCalls(text)
	}

	// Secret fields the first pass cannot read. After all other rules, so that no value is
	// cut before one of them has seen it whole.
	if fieldSep && mayMatchLateSecret(text) && maybeSecretField(text) {
		text = maskSecretFields(text, &lateSecrets, true)
	}

	// Fields of a form, billing[phone], that rule 14 takes for labels like "[phone]:".
	if fieldSep && reFormLabel.MatchString(text) && maybePersonalField(text) {
		text = maskPersonalFields(text, true)
	}

	// What the quick checks above are too narrow for. Here, so that no rule before reads a text
	// another way.
	odd := foldsBeyondASCII(text)
	if odd || strings.IndexByte(text, '\f') >= 0 {
		text = reAuthHeader.ReplaceAllString(text, "${1}${2}"+Token)
	}
	// (?i) takes these letters for ASCII ones, which the word search does not.
	if odd && fieldSep && !secretsRead {
		if strings.Contains(text, "=>") && strings.Contains(text, "[") {
			text = maskPrintRSecrets(text)
		}
		text = maskSecretFields(text, &secretFields, false)
	}

	// Credentials left after an authorization scheme that rule 5 took for the value.
	if containsFoldASCII(original, "authorization") && reAuthScheme.MatchString(original) {
		text = maskAuthLeft(text)
	}

	// These take what is glued to a value, which may be the name of a header: after that pass.
	if h&(hintQuery|hintEq) == (hintQuery|hintEq) && strings.IndexByte(text, '\'') >= 0 {
		text = reQueryTail.ReplaceAllString(text, "${1}"+Query)
	}
	if h&hintDigit != 0 && !maybeEnglishStreet(text) && houseNumberStarts(text, 0) >= 0 {
		text = reEnglishStreet.ReplaceAllStringFunc(text, func(match string) string {
			if strings.Contains(match, "\n") { // two lines, not a street
				return match
			}
			return Address
		})
	}
	// The rest of a value that begins with "[secret]".
	if fieldSep && mayBeGlued(text) {
		text = reGluedSecret.ReplaceAllStringFunc(text, maskGlued)
	}
	// Last: an address glued to the next word would take the name of a header with it.
	if h&hintNonASCII != 0 {
		text = maskUnicodeEmails(text)
	}

	return text
}

// containsFoldASCII checks if needle (lowercase ASCII) appears case-insensitively in s.
func containsFoldASCII(s, needle string) bool {
	n := len(needle)
	if n == 0 || len(s) < n {
		return false
	}
	first := needle[0]
	firstUp := first - 'a' + 'A'
	limit := len(s) - n
	for i := 0; i <= limit; i++ {
		if s[i] != first && s[i] != firstUp {
			continue
		}
		match := true
		for j := 1; j < n; j++ {
			c := s[i+j]
			if c >= 'A' && c <= 'Z' {
				c += 'a' - 'A'
			}
			if c != needle[j] {
				match = false
				break
			}
		}
		if match {
			return true
		}
	}
	return false
}

// --- Block & quoted string scanners ---

// scanQuotedString matches a closed quoted string starting at text[start], or returns -1.
// Also handles JSON-escaped quotes (\"...\" or \'...\').
func scanQuotedString(text string, start int) int {
	if start >= len(text) {
		return -1
	}
	if text[start] == '\\' && start+1 < len(text) && (text[start+1] == '"' || text[start+1] == '\'') {
		quote := text[start+1]
		for i := start + 2; i < len(text); i++ {
			if text[i] == '\\' && i+1 < len(text) {
				if text[i+1] == quote {
					return i + 2
				}
				i++ // skip escaped char
			} else if text[i] == quote {
				return i + 1
			}
		}
		return -1
	}
	if text[start] != '"' && text[start] != '\'' {
		return -1
	}
	quote := text[start]
	escaped := false
	for i := start + 1; i < len(text); i++ {
		c := text[i]
		if escaped {
			escaped = false
			continue
		}
		if c == '\\' {
			escaped = true
			continue
		}
		if c == quote {
			return i + 1
		}
	}
	return -1
}

// scanSecretString is scanQuotedString, but goes past a quote of the value itself in a string
// escaped twice: three backslashes before it, not one.
func scanSecretString(text string, start int) int {
	end := scanQuotedString(text, start)
	for end >= 0 && end < len(text) && text[start] == '\\' && isInnerQuote(text[:end]) {
		from := end - 2 // the quote and its backslash, read as an opening one
		if end = scanQuotedString(text, from); end < 0 {
			return len(text) // cut off behind that quote: all the rest is the value
		}
		start = from
	}
	return end
}

// isInnerQuote reports a quote at the end of s that a string escaped twice holds.
func isInnerQuote(s string) bool {
	quote := len(s) - 1
	return (quote-len(strings.TrimRight(s[:quote], `\`)))%4 == 3
}

// isQuoteStart checks if text[i] is the opening of a string literal (not an apostrophe in O'Brien).
func isQuoteStart(text string, i int) bool {
	if i == 0 {
		return true
	}
	prev := text[i-1]
	if prev == '_' || !isWordByte(prev) {
		return true
	}
	// Python string prefixes: b'...', u'...', r'...', f'...', rb'...', etc.
	lo := i - 3
	if lo < 0 {
		lo = 0
	}
	prefix := text[lo:i]
	// Check 1-2 char prefix preceded by non-word or start
	for _, plen := range []int{2, 1} {
		if len(prefix) >= plen {
			cand := prefix[len(prefix)-plen:]
			beforeIdx := i - plen - 1
			if beforeIdx >= 0 && isWordByte(text[beforeIdx]) {
				continue
			}
			allPrefix := true
			for k := 0; k < len(cand); k++ {
				switch cand[k] {
				case 'b', 'B', 'u', 'U', 'r', 'R', 'f', 'F':
				default:
					allPrefix = false
				}
			}
			if allPrefix {
				return true
			}
		}
	}
	return false
}

// blockEnd scans a balanced container starting at text[start] ('[', '{', or '(').
func blockEnd(text string, start int) int {
	var stack []byte
	var quote byte
	escaped := false
	for i := start; i < len(text); i++ {
		c := text[i]
		if quote != 0 {
			if escaped {
				escaped = false
			} else if c == '\\' {
				escaped = true
			} else if c == quote {
				quote = 0
			}
			continue
		}
		if (c == '\'' || c == '"') && isQuoteStart(text, i) {
			quote = c
			continue
		}
		switch c {
		case '[':
			stack = append(stack, ']')
		case '{':
			stack = append(stack, '}')
		case '(':
			stack = append(stack, ')')
		default:
			if len(stack) > 0 && c == stack[len(stack)-1] {
				stack = stack[:len(stack)-1]
				if len(stack) == 0 {
					return i + 1
				}
			}
		}
	}
	return len(text)
}

// secretBlockEnd handles print_r's unquoted "(" blocks by also matching indent-aligned ")".
func secretBlockEnd(text string, start int) int {
	end := blockEnd(text, start)
	lineStart := strings.LastIndexByte(text[:start], '\n') + 1
	indent := text[lineStart:start]
	if strings.TrimSpace(indent) != "" || start+2 > len(text) || text[start:start+2] != "(\n" {
		return end
	}
	// Search for "\n" + indent + ")" followed by optional spaces/tabs then "\n" or end
	needle := "\n" + indent + ")"
	pos := start
	for {
		idx := strings.Index(text[pos:], needle)
		if idx < 0 {
			return len(text)
		}
		closeEnd := pos + idx + len(needle)
		k := closeEnd
		for k < len(text) && (text[k] == ' ' || text[k] == '\t') {
			k++
		}
		if k == len(text) || text[k] == '\n' {
			if closeEnd > end {
				return closeEnd
			}
			return end
		}
		pos = closeEnd
	}
}

// closingLineEnd consumes the rest of the closing line after a secret container or line value,
// including any multiline value opened on that same line.
func closingLineEnd(text string, cursor int) int {
	for cursor < len(text) && text[cursor] != '\n' {
		if loc := reValueOpen.FindStringIndex(text[cursor:]); loc != nil {
			openIdx := cursor + loc[1] - 1
			if qEnd := scanQuotedString(text, openIdx); qEnd >= 0 {
				cursor = qEnd
			} else if text[openIdx] == '"' || text[openIdx] == '\'' {
				return len(text)
			} else {
				cursor = blockEnd(text, openIdx)
			}
		} else {
			cursor++
		}
	}
	return cursor
}

// --- Rule 5a: print_r secrets ---

func maskPrintRSecrets(text string) string {
	var b strings.Builder
	cursor := 0
	odd := foldsBeyondASCII(text)
	for cursor < len(text) {
		loc := printRSecrets.find(text, cursor, odd)
		if loc == nil {
			break
		}
		end := loc[1]
		rest := text[end:]

		// Skip empty line or already masked placeholder alone on the line
		if rest == "" || rest[0] == '\n' {
			b.WriteString(text[cursor:end])
			cursor = end
			continue
		}
		if ploc := rePlaceholderExact.FindStringIndex(rest); ploc != nil {
			after := rest[ploc[1]:]
			trimmed := strings.TrimLeft(after, " \t")
			if trimmed == "" || trimmed[0] == '\n' {
				b.WriteString(text[cursor:end])
				cursor = end
				continue
			}
		}

		b.WriteString(text[cursor:end])
		b.WriteString(Secret)

		if bloc := rePrintRBlock.FindStringIndex(rest); bloc != nil {
			openParen := end + bloc[1] - 1
			cursor = closingLineEnd(text, secretBlockEnd(text, openParen))
		} else {
			cursor = closingLineEnd(text, end)
		}
	}
	if cursor == 0 {
		return text
	}
	b.WriteString(text[cursor:])
	return b.String()
}

// --- Rule 5b: Generic secret fields ---

// mayMatchLateSecret reports what every match of lateSecrets holds: a line break, or a
// bracket before a quote. A marker alone has neither, and the search is not cheap.
func mayMatchLateSecret(text string) bool {
	for _, part := range []string{"\n", `]"`, `]'`, `]\"`, `]\'`} {
		if strings.Contains(text, part) {
			return true
		}
	}
	return false
}

// late is the pass for lateSecrets: none of its matches is a label like "[session]:", and
// a value on another line is taken only if quoted.
func maskSecretFields(text string, fields *keyed, late bool) string {
	var b strings.Builder
	cursor := 0
	odd := foldsBeyondASCII(text)
	for cursor < len(text) {
		loc := fields.find(text, cursor, odd)
		if loc == nil {
			break
		}
		start, end := loc[0], loc[1]

		// Check boundary before key name: (?<![\w-])
		keyStart := start
		if keyStart+1 < len(text) && text[keyStart] == '\\' && (text[keyStart+1] == '"' || text[keyStart+1] == '\'') {
			keyStart += 2
		} else if text[keyStart] == '"' || text[keyStart] == '\'' {
			keyStart++
		}
		if keyStart > 0 && (isWordByte(text[keyStart-1]) || text[keyStart-1] == '-') {
			// Advance past end to keep linear time on crafted long words
			b.WriteString(text[cursor:end])
			cursor = end
			continue
		}

		prefix := text[start:end]
		rest := text[end:]

		// The "[secret]" an earlier rule wrote is no key; "login[secret]" is one.
		if late && isPlaceholderKey(text, keyStart) {
			b.WriteString(text[cursor:end])
			cursor = end
			continue
		}

		// Do not match "[session]: user logged in" (bracketed label with colon)
		if !late && start > 0 && text[start-1] == '[' && strings.HasSuffix(strings.TrimSpace(prefix), ":") {
			b.WriteString(text[cursor:end])
			cursor = end
			continue
		}

		// Handle "=>" followed by another "key =>" (e.g. "token => lastname => ...")
		trimmedPrefix := strings.TrimRight(prefix, " \t\r\n")
		if strings.HasSuffix(trimmedPrefix, "=>") {
			// Check if rest starts with newline and whitespace + quote or exported, or same line
			if rest == "" || rest[0] == '\n' {
				b.WriteString(text[cursor:end])
				cursor = end
				continue
			}
			// If prefix had spaces/tabs after => (not newline), check if rest looks like "word =>"
			if !strings.Contains(prefix[strings.LastIndex(prefix, "=>"):], "\n") {
				if looksLikeNextArrowKey(rest) {
					b.WriteString(text[cursor:end])
					cursor = end
					continue
				}
			} else {
				// After newline following =>, only mask quoted string or exported array/object
				if rest[0] != '"' && rest[0] != '\'' && !reExported.MatchString(rest) {
					b.WriteString(text[cursor:end])
					cursor = end
					continue
				}
			}
		} else {
			// For =, %3D, : — don't consume across newlines if value is empty on this line
			if strings.Contains(prefix, "\n") && (!late || !startsQuoted(rest)) {
				b.WriteString(text[cursor:end])
				cursor = end
				continue
			}
			// For '=' not '=>' (reSecretFieldPrefix may match '=' of '=>')
			if strings.HasSuffix(trimmedPrefix, "=") && !strings.HasSuffix(trimmedPrefix, "=>") && strings.HasPrefix(rest, ">") {
				b.WriteString(text[cursor : start+1])
				cursor = start + 1
				continue
			}
		}

		// Skip if already a placeholder
		if rePlaceholderExact.MatchString(rest) {
			b.WriteString(text[cursor:end])
			cursor = end
			continue
		}

		// Determine value extent
		var valEnd int
		isBlock := false
		isLine := false

		if rest == "" {
			b.WriteString(text[cursor:end])
			cursor = end
			continue
		}

		// A quoted string with its own separator is the next key, not a value.
		if late && startsQuoted(rest) && isKey(text, end) {
			b.WriteString(text[cursor:end])
			cursor = end
			continue
		}

		if startsQuoted(rest) {
			if qEnd := scanSecretString(text, end); qEnd >= 0 {
				valEnd = qEnd
			} else {
				// Unclosed quote: mask to end of line (with closingLineEnd)
				valEnd = end + 1
				isLine = true
			}
		} else if rest[0] == '[' || rest[0] == '{' {
			valEnd = secretBlockEnd(text, end)
			isBlock = true
		} else if eloc := reExported.FindStringIndex(rest); eloc != nil {
			valEnd = secretBlockEnd(text, end+eloc[1]-1)
			isBlock = true
		} else {
			// Single word: [^\s&,;"'}\]]+
			k := 0
			for k < len(rest) && !isSecretWordStop(rest[k]) {
				k++
			}
			if k == 0 {
				b.WriteString(text[cursor:end])
				cursor = end
				continue
			}
			valEnd = end + k
		}

		b.WriteString(text[cursor:end])
		b.WriteString(Secret)
		if isBlock || isLine {
			cursor = closingLineEnd(text, valEnd)
		} else {
			cursor = valEnd
		}
	}
	if cursor == 0 {
		return text
	}
	b.WriteString(text[cursor:])
	return b.String()
}

// isPlaceholderKey reports that the key at text[i] is inside a placeholder of its own.
func isPlaceholderKey(text string, i int) bool {
	return i > 0 && text[i-1] == '[' && (i == 1 || (text[i-2] != ']' && !isWordByte(text[i-2]))) && rePlaceholderExact.MatchString(text[i-1:])
}

// isKey reports a quoted string at text[start] that a separator follows.
func isKey(text string, start int) bool {
	end := scanQuotedString(text, start)
	// A string escaped twice seems to end at a quote inside it.
	if end < 0 || strings.HasSuffix(text[:end], `\\\"`) {
		return false
	}
	after := strings.TrimLeft(text[end:], " \t\r\n")
	return strings.HasPrefix(after, ":") || strings.HasPrefix(after, "=")
}

// startsQuoted reports a quote or an escaped quote at the start of s.
func startsQuoted(s string) bool {
	if len(s) >= 2 && s[0] == '\\' {
		s = s[1:]
	}
	return s != "" && (s[0] == '"' || s[0] == '\'')
}

func isSecretWordStop(c byte) bool {
	switch c {
	case ' ', '\t', '\r', '\n', '&', ',', ';', '"', '\'', '}', ']':
		return true
	}
	return false
}

func looksLikeNextArrowKey(rest string) bool {
	k := 0
	for k < len(rest) && (isWordByte(rest[k]) || rest[k] == '-') {
		k++
	}
	if k == 0 {
		return false
	}
	if k < len(rest) && (rest[k] == '"' || rest[k] == '\'') {
		k++
	}
	for k < len(rest) && (rest[k] == ' ' || rest[k] == '\t') {
		k++
	}
	return k+1 < len(rest) && rest[k] == '=' && rest[k+1] == '>'
}

// maskAuthLeft replaces what follows the "[secret]" of an Authorization value.
func maskAuthLeft(text string) string {
	var b strings.Builder
	cursor := 0
	for _, loc := range reAuthLeft.FindAllStringIndex(text, -1) {
		start := loc[1]
		if start < cursor {
			continue
		}
		rest := text[start:]
		end := 0
		if reAuthList.MatchString(rest) {
			end = authListEnd(rest)
		} else {
			end = authCredential(rest)
		}
		if end == 0 {
			continue
		}
		b.WriteString(text[cursor:start])
		b.WriteString(Secret)
		cursor = start + end
	}
	if cursor == 0 {
		return text
	}
	b.WriteString(text[cursor:])
	return b.String()
}

// authCredential is the length of the one credential at the start of s, or 0.
func authCredential(s string) int {
	slashes := len(s) - len(strings.TrimLeft(s, `\`))
	if slashes == len(s) || s[slashes] != '"' && s[slashes] != '\'' {
		if one := reAuthOne.FindString(s); rePlaceholderExact.FindString(one) != one {
			return len(one)
		}
		return 0
	}
	// The closing quote has the backslashes of the opening one.
	value, run := slashes+1, 0
	for i := value; i < len(s) && s[i] != '\n'; i++ {
		if s[i] == '\\' {
			run++
			continue
		}
		if s[i] == s[slashes] && run != slashes && run%(2*slashes+2) == slashes {
			return lineEnd(s) // the value ends with a backslash, or holds this quote
		}
		if s[i] == s[slashes] && run == slashes {
			if i == value+slashes {
				return 0 // empty
			}
			return i + 1
		}
		run = 0
	}
	// Never closed: the first word is the credential.
	if one := reAuthOne.FindString(s[value:]); strings.Trim(one, "}]") != "" {
		return value + len(one)
	}
	return 0
}

// authListEnd is the length of the parameters at the start of s: the rest of the line, or
// up to the quote that closes a string around the header. A quote behind "=" opens a value,
// which ends at the same quote with as many backslashes before it.
func authListEnd(s string) int {
	var last byte // the last byte that is no space or backslash
	slashes := 0
	for i := 0; i < len(s); i++ {
		switch c := s[i]; c {
		case '\r', '\n':
			return i
		case '\\':
			if i+1 < len(s) && (s[i+1] == 'n' || s[i+1] == 'r') {
				return i
			}
			slashes++
			continue
		case ' ', '\t':
		case '"', '\'':
			if last == '=' {
				closing := closingQuote(s, i+1, c, slashes)
				if closing < 0 {
					return len(s[:i]) + lineEnd(s[i:])
				}
				i = closing
			} else if i+1 == len(s) || strings.IndexByte(",}] \t\r\n", s[i+1]) >= 0 {
				return i - slashes
			}
			last = c
		default:
			last = c
		}
		slashes = 0
	}
	return len(s)
}

// closingQuote finds quote from i on with slashes backslashes before it, or returns -1.
func closingQuote(s string, i int, quote byte, slashes int) int {
	run := 0
	for ; i < len(s) && s[i] != '\n'; i++ {
		if s[i] == quote && run == slashes {
			return i
		}
		if s[i] == '\\' {
			run++
		} else {
			run = 0
		}
	}
	return -1
}

func lineEnd(s string) int {
	if i := strings.IndexAny(s, "\r\n"); i >= 0 {
		return i
	}
	return len(s)
}

// --- Rule 7 & 8: Name before email & Emails ---

func maskNameBeforeEmail(text string) string {
	locs := reNameBeforeEmail.FindAllStringIndex(text, -1)
	if len(locs) == 0 {
		return text
	}
	var b strings.Builder
	cursor := 0
	for _, loc := range locs {
		if isWordRuneBefore(text, loc[0]) {
			continue
		}
		// Keep from '<' onward
		lt := strings.IndexByte(text[loc[0]:loc[1]], '<')
		if lt < 0 {
			continue
		}
		nameEnd := loc[0] + lt
		for nameEnd > loc[0] && (text[nameEnd-1] == ' ' || text[nameEnd-1] == '\t') {
			nameEnd--
		}
		b.WriteString(text[cursor:loc[0]])
		b.WriteString(Name)
		cursor = nameEnd
	}
	if cursor == 0 {
		return text
	}
	b.WriteString(text[cursor:])
	return b.String()
}

func maskEmails(text string) string {
	locs := reEmail.FindAllStringIndex(text, -1)
	if len(locs) == 0 {
		return text
	}
	var b strings.Builder
	cursor := 0
	for _, loc := range locs {
		if loc[0] > 0 {
			prev := text[loc[0]-1]
			if isWordByte(prev) || prev == '.' || prev == '+' || prev == '-' {
				continue
			}
		}
		b.WriteString(text[cursor:loc[0]])
		b.WriteString(Email)
		cursor = loc[1]
	}
	if cursor == 0 {
		return text
	}
	b.WriteString(text[cursor:])
	return b.String()
}

// mayBeGlued reports a "[secret]" with something behind it that reGluedSecret would take and
// maskGlued not keep. The search is not cheap.
func mayBeGlued(text string) bool {
	for {
		i := strings.Index(text, Secret)
		if i < 0 {
			return false
		}
		text = text[i+len(Secret):]
		if text != "" && !isSpaceByte(text[0]) && strings.IndexByte("&,;\"'}<>\\|)]", text[0]) < 0 {
			return true
		}
	}
}

// maskGlued drops what follows "[secret]" at once, unless it is punctuation alone or begins
// with a byte that separates fields or closes around a value.
func maskGlued(match string) string {
	m := reGluedSecret.FindStringSubmatch(match)
	if strings.IndexByte("|)]", m[2][0]) >= 0 {
		return match
	}
	rest := strings.TrimRight(m[2], "]).:!?|")
	return m[1] + m[2][len(rest):]
}

// maskUnicodeEmails masks the addresses rule 8 passes over or cuts, for their other letters.
func maskUnicodeEmails(text string) string {
	if strings.Contains(text, Email) {
		text = reEmailEnd.ReplaceAllStringFunc(text, func(match string) string {
			// Rule 8 stops before a letter that is not ASCII.
			if isASCII(match) {
				return match
			}
			return Email
		})
		text = reEmailStart.ReplaceAllStringFunc(text, func(match string) string {
			// The letter before the marker is not ASCII where rule 8 began inside a word.
			if r, _ := utf8.DecodeLastRuneInString(strings.TrimSuffix(match, Email)); r < utf8.RuneSelf {
				return match
			}
			return Email
		})
	}
	if strings.Contains(text, "@") || strings.Contains(text, "%40") {
		text = reUnicodeEmail.ReplaceAllString(text, Email)
	}
	return text
}

func isASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= utf8.RuneSelf {
			return false
		}
	}
	return true
}

// --- Rule 9: Phones & Extensions ---

func phoneDigitCountOK(s string) bool {
	digits := 0
	for i := 0; i < len(s); i++ {
		if s[i] >= '0' && s[i] <= '9' {
			digits++
		}
	}
	return digits >= 7 && digits <= 15
}

func maskIntlPhones(text string) string {
	locs := reIntlPhone.FindAllStringIndex(text, -1)
	if len(locs) == 0 {
		return text
	}
	var b strings.Builder
	cursor := 0
	for _, loc := range locs {
		if loc[0] > 0 && (isWordByte(text[loc[0]-1]) || text[loc[0]-1] == '+') {
			continue
		}
		if loc[1] < len(text) && text[loc[1]] >= '0' && text[loc[1]] <= '9' {
			continue
		}
		if !phoneDigitCountOK(text[loc[0]:loc[1]]) {
			continue
		}
		b.WriteString(text[cursor:loc[0]])
		b.WriteString(Phone)
		cursor = loc[1]
	}
	if cursor == 0 {
		return text
	}
	b.WriteString(text[cursor:])
	return b.String()
}

func maskLabelledPhones(text string) string {
	locs := labelledPhones.findAll(text)
	if len(locs) == 0 {
		return text
	}
	var b strings.Builder
	cursor := 0
	for _, loc := range locs {
		if loc[1] < len(text) && text[loc[1]] >= '0' && text[loc[1]] <= '9' {
			continue
		}
		if !phoneDigitCountOK(text[loc[4]:loc[5]]) {
			continue
		}
		b.WriteString(text[cursor:loc[2]])
		b.WriteString(text[loc[2]:loc[3]])
		b.WriteString(Phone)
		cursor = loc[1]
	}
	if cursor == 0 {
		return text
	}
	b.WriteString(text[cursor:])
	return b.String()
}

func numBoundaryOK(text string, start, end int) bool {
	// _NUM_BEFORE = (?<![\w.+/:-])(?<!\d[ -])
	if start > 0 {
		prev := text[start-1]
		if isWordByte(prev) || prev == '.' || prev == '+' || prev == '/' || prev == ':' || prev == '-' {
			return false
		}
		if start >= 2 && (prev == ' ' || prev == '-') && text[start-2] >= '0' && text[start-2] <= '9' {
			return false
		}
	}
	// _NUM_AFTER = (?![\w-]|[ -]\d|[.,:/]\d)
	if end < len(text) {
		next := text[end]
		if isWordByte(next) || next == '-' {
			return false
		}
		if end+1 < len(text) && text[end+1] >= '0' && text[end+1] <= '9' {
			if next == ' ' || next == '-' || next == '.' || next == ',' || next == ':' || next == '/' {
				return false
			}
		}
	}
	return true
}

func maskNationalPhones(text string) string {
	locs := nationalPhones.findAll(text)
	if len(locs) == 0 {
		return text
	}
	var b strings.Builder
	cursor := 0
	for _, loc := range locs {
		if !numBoundaryOK(text, loc[0], loc[1]) {
			continue
		}
		b.WriteString(text[cursor:loc[0]])
		b.WriteString(Phone)
		cursor = loc[1]
	}
	if cursor == 0 {
		return text
	}
	b.WriteString(text[cursor:])
	return b.String()
}

func stripPhoneExtensions(text string) string {
	return reExtension.ReplaceAllString(text, Phone)
}

// --- Rule 13: IPv6 ---

func maskIPv6(text string) string {
	locs := findIPv6(text)
	if len(locs) == 0 {
		return text
	}
	var b strings.Builder
	cursor := 0
	for _, loc := range locs {
		if loc[0] > 0 {
			prev := text[loc[0]-1]
			if isWordByte(prev) || prev == ':' || prev == '\\' {
				continue
			}
		}
		matchEnd := loc[1]
		if matchEnd < len(text) && (isWordByte(text[matchEnd]) || text[matchEnd] == ':') {
			if text[matchEnd] != ':' { // the match took a part of the port
				matchEnd = strings.LastIndexByte(text[:matchEnd], ':')
			}
			if !reIPv6Port.MatchString(text[matchEnd:]) {
				continue
			}
		}
		word := text[loc[0]:matchEnd]
		addr, err := netip.ParseAddr(word)
		if (err != nil || !addr.Is6()) && strings.HasSuffix(word, ":") && !strings.HasSuffix(word, "::") {
			// Retry without a single trailing ':' (e.g. "2001:db8::1: Connection refused")
			word = word[:len(word)-1]
			matchEnd--
			addr, err = netip.ParseAddr(word)
		}
		if err != nil || !addr.Is6() {
			continue
		}
		if !hasDigit(word) {
			nonEmpty := 0
			for _, g := range strings.Split(word, ":") {
				if g != "" {
					nonEmpty++
				}
			}
			if nonEmpty < 3 {
				continue
			}
		}
		b.WriteString(text[cursor:loc[0]])
		b.WriteString(IP)
		cursor = matchEnd
	}
	if cursor == 0 {
		return text
	}
	b.WriteString(text[cursor:])
	return b.String()
}

// --- Rule 14: Personal-data-named fields ---

func maskPrintRPersonal(text string) string {
	var b strings.Builder
	cursor := 0
	odd := foldsBeyondASCII(text)
	for cursor < len(text) {
		loc := printRPersonal.find(text, cursor, odd)
		if loc == nil {
			break
		}
		end := loc[1]
		key := text[loc[2]:loc[3]]
		ph := PersonalPlaceholder(key)
		if ph == "" {
			b.WriteString(text[cursor:end])
			cursor = end
			continue
		}
		rest := text[end:]
		if rest == "" || rest[0] == '\n' || rePlaceholderExact.MatchString(rest) {
			b.WriteString(text[cursor:end])
			cursor = end
			continue
		}

		b.WriteString(text[cursor:end])
		if strings.HasPrefix(rest, "Array") {
			afterArr := strings.TrimLeft(rest[len("Array"):], " \t\r\n")
			if strings.HasPrefix(afterArr, "(") {
				openParen := end + len(rest) - len(afterArr)
				b.WriteString(ph)
				cursor = blockEnd(text, openParen)
				continue
			}
		}
		// Consume to end of line
		nl := strings.IndexByte(rest, '\n')
		if nl < 0 {
			b.WriteString(ph)
			cursor = len(text)
		} else {
			b.WriteString(ph)
			cursor = end + nl
		}
	}
	if cursor == 0 {
		return text
	}
	b.WriteString(text[cursor:])
	return b.String()
}

// late takes only the bracketed keys of forms, which the first pass leaves as labels.
func maskPersonalFields(text string, late bool) string {
	var b strings.Builder
	cursor := 0
	odd := foldsBeyondASCII(text)
	for cursor < len(text) {
		loc := personalFields.find(text, cursor, odd)
		if loc == nil {
			break
		}
		start, end := loc[0], loc[1]
		key := text[loc[4]:loc[5]]
		ph := PersonalPlaceholder(key)
		if ph == "" {
			b.WriteString(text[cursor:end])
			cursor = end
			continue
		}

		// Boundary checks before key: (?<![\w\\-])(?<!::) and not placeholder "[address]:", "[phone]:", "[order]:"
		keyStart := start
		escapedQuote := false
		if keyStart+1 < len(text) && text[keyStart] == '\\' && (text[keyStart+1] == '"' || text[keyStart+1] == '\'') {
			keyStart += 2
			escapedQuote = true
		} else if text[keyStart] == '"' || text[keyStart] == '\'' {
			keyStart++
		}
		if late && !isFormKey(text, keyStart, key) {
			b.WriteString(text[cursor:end])
			cursor = end
			continue
		}
		if !escapedQuote && keyStart > 0 {
			prev := text[keyStart-1]
			if isWordByte(prev) || prev == '\\' || prev == '-' {
				b.WriteString(text[cursor:end])
				cursor = end
				continue
			}
			if keyStart >= 2 && text[keyStart-2:keyStart] == "::" {
				b.WriteString(text[cursor:end])
				cursor = end
				continue
			}
			if !late && prev == '[' && isLabelKey(text, keyStart, key) {
				b.WriteString(text[cursor:end])
				cursor = end
				continue
			}
		}

		// A form value the query rule has masked is followed by the rest of a request line.
		if late && strings.HasPrefix(text[end:], Query+" HTTP/") {
			b.WriteString(text[cursor:end])
			cursor = end
			continue
		}

		// Do not match "::" (e.g. Address::validate)
		prefix := text[start:end]
		trimmed := strings.TrimRight(prefix, " \t\r\n")
		rest := text[end:]
		if strings.HasSuffix(trimmed, ":") && strings.HasPrefix(rest, ":") {
			b.WriteString(text[cursor:end])
			cursor = end
			continue
		}

		if rest == "" {
			b.WriteString(text[cursor:end])
			cursor = end
			continue
		}

		// Determine value extent
		valEnd, tail := scanPersonalValue(text, end, ph)
		if valEnd < 0 {
			b.WriteString(text[cursor:end])
			cursor = end
			continue
		}

		b.WriteString(text[cursor:end])
		b.WriteString(ph)
		b.WriteString(tail)
		cursor = valEnd
	}
	if cursor == 0 {
		return text
	}
	b.WriteString(text[cursor:])
	return b.String()
}

// isLabelKey reports "address]", "phone]" or "order]" at text[i], as in a placeholder.
func isLabelKey(text string, i int, key string) bool {
	low := strings.ToLower(key)
	return (low == "address" || low == "phone" || low == "order") && i+len(key) < len(text) && text[i+len(key)] == ']'
}

// isFormKey reports a label key at text[i] that is a form field, as in "billing[phone]=".
func isFormKey(text string, i int, key string) bool {
	return i >= 2 && text[i-1] == '[' && (isWordByte(text[i-2]) || text[i-2] == ']') &&
		isLabelKey(text, i, key) && isFormSeparator(text[i+len(key)+1:])
}

// isFormSeparator reports what follows the key of a form field. "[phone]:" and "[phone] "
// are how text goes on after a placeholder, and "==" is code.
func isFormSeparator(s string) bool {
	s = s[len(reFormIndexes.FindString(s)):]
	if t := strings.TrimLeft(s, " \t"); strings.HasPrefix(t, "=") {
		return !strings.HasPrefix(t, "==")
	}
	return s != "" && strings.IndexByte(`"'\`, s[0]) >= 0 || len(s) >= 3 && strings.EqualFold(s[:3], "%3d")
}

// scanPersonalValue scans the value of a personal-data-named field starting at text[start].
// Returns (endIndex, trailingTextToKeep) or (-1, "") if nothing should be masked.
func scanPersonalValue(text string, start int, ph string) (int, string) {
	rest := text[start:]
	if rest == "" || rest[0] == '\n' {
		return -1, ""
	}

	// If already a placeholder: only consume if followed by more unquoted words (e.g. "phone: [phone] Kowalski")
	if ploc := rePlaceholderExact.FindStringIndex(rest); ploc != nil {
		after := rest[ploc[1]:]
		moreEnd := scanUnquotedTail(after)
		if moreEnd == 0 {
			return -1, ""
		}
		valEnd := start + ploc[1] + moreEnd
		return valEnd, personalPlainTail(text[start:valEnd], ph)
	}

	// Quoted string (including JSON-escaped quotes)
	if rest[0] == '"' || rest[0] == '\'' || (len(rest) >= 2 && rest[0] == '\\' && (rest[1] == '"' || rest[1] == '\'')) {
		if qEnd := scanQuotedString(text, start); qEnd >= 0 {
			return qEnd, ""
		}
		// Unclosed quote: masks to end of text
		return len(text), ""
	}

	// Container block: [, {, or array(
	if rest[0] == '[' || rest[0] == '{' {
		return blockEnd(text, start), ""
	}
	if len(rest) >= 5 && strings.EqualFold(rest[:5], "array") {
		afterArr := strings.TrimLeft(rest[5:], " \t")
		if strings.HasPrefix(afterArr, "(") {
			openParen := start + len(rest) - len(afterArr)
			return blockEnd(text, openParen), ""
		}
	}

	// Unquoted words, stopping at reason word, separator, or next key=value
	if reReasonWord.MatchString(rest) {
		return -1, ""
	}
	firstEnd := scanOneUnquotedWord(rest, false)
	if firstEnd == 0 {
		return -1, ""
	}
	tailLen := scanUnquotedTail(rest[firstEnd:])
	valEnd := start + firstEnd + tailLen
	return valEnd, personalPlainTail(text[start:valEnd], ph)
}

func scanOneUnquotedWord(s string, stopAtColon bool) int {
	i := 0
	for i < len(s) {
		c := s[i]
		if c == ' ' || c == '\t' || c == '\r' || c == '\n' ||
			c == '&' || c == ',' || c == ';' || c == '|' || c == '"' || c == '}' || c == ']' || c == '<' {
			break
		}
		if stopAtColon && (c == '=' || c == ':') {
			break
		}
		if c == '\'' {
			// Apostrophe inside a word (O'Brien) stays in the word
			if i+1 < len(s) && isWordRuneAt(s, i+1) {
				i++
				continue
			}
			break
		}
		i++
	}
	return i
}

func scanUnquotedTail(s string) int {
	pos := 0
	for pos < len(s) {
		ws := pos
		for ws < len(s) && (s[ws] == ' ' || s[ws] == '\t') {
			ws++
		}
		if ws == pos || ws >= len(s) {
			break
		}
		rem := s[ws:]
		if reReasonWord.MatchString(rem) || reNextPersKey.MatchString(rem) {
			break
		}
		wLen := scanOneUnquotedWord(rem, true)
		if wLen == 0 {
			break
		}
		// If followed by '=' (next key=value like "sku=24-MB01"), stop before this word
		if ws+wLen < len(s) && s[ws+wLen] == '=' {
			break
		}
		pos = ws + wLen
	}
	return pos
}

// personalPlainTail mirrors _personal_value: for unquoted phone/order values,
// stop before a lowercase word without a digit (e.g. "order_id=345 payment failed").
func personalPlainTail(value, ph string) string {
	if (ph != Phone && ph != Order) || strings.ContainsAny(value, `"'[]{}()`) {
		return ""
	}
	loc := rePlainTail.FindStringIndex(value)
	if loc == nil {
		return ""
	}
	after := value[loc[1]:]
	ws := 0
	for ws < len(after) && (after[ws] == ' ' || after[ws] == '\t') {
		ws++
	}
	if ws == 0 || ws >= len(after) {
		return ""
	}
	r, _ := utf8.DecodeRuneInString(after[ws:])
	if unicode.IsLower(r) {
		return after
	}
	return ""
}

// --- Rule 15: Magento invalid-value message ---

func maskInvalidValue(text string) string {
	locs := reInvalidValue.FindAllStringSubmatchIndex(text, -1)
	if len(locs) == 0 {
		return text
	}
	var b strings.Builder
	cursor := 0
	for _, loc := range locs {
		field := ""
		if loc[8] >= 0 && loc[9] >= 0 {
			field = text[loc[8]:loc[9]]
		}
		ph := Name
		if field != "" {
			ph = PersonalPlaceholder(strings.ReplaceAll(field, " ", "_"))
		}
		if ph == "" {
			continue
		}
		b.WriteString(text[cursor:loc[2]])
		b.WriteString(text[loc[2]:loc[3]])
		b.WriteString(ph)
		if loc[6] >= 0 && loc[7] >= 0 {
			b.WriteString(text[loc[6]:loc[7]])
		}
		cursor = loc[1]
	}
	if cursor == 0 {
		return text
	}
	b.WriteString(text[cursor:])
	return b.String()
}

// --- Rule 16: Order numbers ---

func maskOrderNumbers(text string) string {
	locs := orderWords.findAll(text)
	if len(locs) == 0 {
		return text
	}
	var b strings.Builder
	cursor := 0
	for _, loc := range locs {
		prefix := text[loc[2]:loc[3]]
		num := text[loc[4]:loc[5]]
		// Bare number after word (no separator/no/nr/id/#): require >= 3 digits or store prefix like 2-000000125
		if !strings.ContainsAny(prefix, ":#=") && !hasOrderQualifier(prefix) {
			if len(num) < 3 && !strings.Contains(num, "-") {
				continue
			}
			if strings.Contains(num, "-") {
				dash := strings.IndexByte(num, '-')
				if dash < 1 || dash > 3 || dash+1 >= len(num) {
					continue
				}
			}
		}
		b.WriteString(text[cursor:loc[2]])
		b.WriteString(prefix)
		b.WriteString(Order)
		cursor = loc[1]
	}
	if cursor == 0 {
		return text
	}
	b.WriteString(text[cursor:])
	return b.String()
}

func hasOrderQualifier(prefix string) bool {
	low := strings.ToLower(prefix)
	for _, q := range []string{" no", " nr", " number", " numer", " id", "zam.", "increment"} {
		if strings.Contains(low, q) {
			return true
		}
	}
	return false
}

// --- Rule 17: Polish streets ---

func maskPolishStreets(text string) string {
	locs := rePolishStreet.FindAllStringIndex(text, -1)
	if len(locs) == 0 {
		return text
	}
	var b strings.Builder
	cursor := 0
	for _, loc := range locs {
		if loc[0] > 0 && (isWordByte(text[loc[0]-1]) || text[loc[0]-1] == '.') {
			continue
		}
		b.WriteString(text[cursor:loc[0]])
		b.WriteString(Address)
		cursor = loc[1]
	}
	if cursor == 0 {
		return text
	}
	b.WriteString(text[cursor:])
	return b.String()
}

// --- Rule 18: Polish postcodes ---

func maskPolishPostcodes(text string) string {
	locs := rePolishPostcode.FindAllStringIndex(text, -1)
	if len(locs) == 0 {
		return text
	}
	var b strings.Builder
	cursor := 0
	blankTail := len(strings.TrimRightFunc(text, unicode.IsSpace))
	for _, loc := range locs {
		matched := text[loc[0]:loc[1]]
		hasTown := len(matched) > 6
		afterAddr := loc[0] >= len(Address+", ") && text[loc[0]-len(Address+", "):loc[0]] == Address+", "
		atEnd := loc[1] >= blankTail

		if !hasTown && !afterAddr && !atEnd {
			continue
		}
		if !afterAddr && loc[0] > 0 {
			prev := text[loc[0]-1]
			if isWordByte(prev) || prev == '.' || prev == ':' || prev == '/' || prev == '-' {
				continue
			}
		}
		if afterAddr && !hasTown && loc[1] < len(text) && isWordByte(text[loc[1]]) {
			continue
		}
		b.WriteString(text[cursor:loc[0]])
		b.WriteString(Address)
		cursor = loc[1]
	}
	if cursor == 0 {
		return text
	}
	b.WriteString(text[cursor:])
	return b.String()
}

// --- Rule 19: Names ---

func maskHonorificNames(text string) string {
	locs := reHonorificName.FindAllStringSubmatchIndex(text, -1)
	if len(locs) == 0 {
		return text
	}
	var b strings.Builder
	cursor := 0
	for _, loc := range locs {
		if isWordRuneBefore(text, loc[0]) {
			continue
		}
		b.WriteString(text[cursor:loc[2]])
		b.WriteString(text[loc[2]:loc[3]])
		b.WriteString(Name)
		cursor = loc[1]
	}
	if cursor == 0 {
		return text
	}
	b.WriteString(text[cursor:])
	return b.String()
}

func maskRoleNames(text string) string {
	locs := reRoleName.FindAllStringSubmatchIndex(text, -1)
	if len(locs) == 0 {
		return text
	}
	var b strings.Builder
	cursor := 0
	for _, loc := range locs {
		if isWordRuneBefore(text, loc[0]) {
			continue
		}
		b.WriteString(text[cursor:loc[2]])
		b.WriteString(text[loc[2]:loc[3]])
		b.WriteString(Name)
		cursor = loc[1]
	}
	if cursor == 0 {
		return text
	}
	b.WriteString(text[cursor:])
	return b.String()
}

// --- Rule 20: URL query values ---

func maskURLQueries(text string) string {
	locs := urlQueries.findAll(text)
	if len(locs) == 0 {
		return text
	}
	var b strings.Builder
	cursor := 0
	for _, loc := range locs {
		if val := text[loc[6]:loc[7]]; rePlaceholderExact.FindString(val) == val {
			continue
		}
		b.WriteString(text[cursor:loc[6]])
		b.WriteString(Query)
		cursor = loc[1]
	}
	if cursor == 0 {
		return text
	}
	b.WriteString(text[cursor:])
	return b.String()
}

// --- Rule 21: Password arguments of PHP calls ---

func maybePasswordCall(text string) bool {
	return strings.Contains(text, "__construct(") || strings.Contains(text, "mysqli") ||
		strings.Contains(text, "password_") || strings.Contains(text, "_getPDO(") ||
		strings.Contains(text, "PDO::connect(")
}

// maskPasswordCalls replaces the argument list of a call up to the ")" that closes it, or
// the rest of the frame of a call that was cut off. Quotes are not followed: a trace does
// not escape those inside an argument.
func maskPasswordCalls(text string) string {
	var b strings.Builder
	cursor := 0
	for _, loc := range rePasswordCall.FindAllStringIndex(text, -1) {
		open := loc[1]
		if open < cursor || open >= len(text) || text[open] == ')' {
			continue
		}
		end := passwordArgsEnd(text[open:])
		if end == 0 {
			continue
		}
		b.WriteString(text[cursor:open])
		b.WriteString(Secret)
		cursor = open + end
		// The list took in the name of a later field. Where its value ends, and what else holds
		// it, cannot be told any more, so nothing of the message stays.
		if reLateSecretFieldPrefix.MatchString(text[open:cursor]) {
			return Secret
		}
	}
	if cursor == 0 {
		return text
	}
	b.WriteString(text[cursor:])
	return b.String()
}

// reFrameEnd is what ends a frame: a line, also one escaped as "\n#", and on one line the
// next frame or the end of a JSON string.
var reFrameEnd = regexp.MustCompile(`\n|\\n#|\) #\d+ |\)"[,}\]]`)

// passwordArgsEnd is the length of the arguments at the start of s.
func passwordArgsEnd(s string) int {
	if loc := reFrameEnd.FindStringIndex(s); loc != nil {
		if s[loc[0]] == ')' {
			return loc[0]
		}
		s = s[:loc[0]]
	}
	// A ")" with more argument text behind it is part of a password that was cut off.
	i := strings.LastIndexByte(s, ')')
	if i >= 0 && (i+1 == len(s) || strings.IndexByte(" \t\r\"\\;.:<", s[i+1]) >= 0) {
		return i
	}
	return len(strings.TrimRight(s, "\r"))
}
