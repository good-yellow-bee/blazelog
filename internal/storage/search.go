package storage

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"
)

// ErrSearchText is returned for a search text that cannot be searched for.
var ErrSearchText = errors.New("cannot search for this text")

const (
	maxSearchLen = 10000
	// maxIndexTokens limits the index lookups added for a part that is also
	// matched as written.
	maxIndexTokens = 32
)

// separator matches what ends a word for hasToken: ASCII other than letters and digits.
const separator = `[\x00-\x2F\x3A-\x40\x5B-\x60\x7B-\x7F]`

// isSpace is ASCII white space only: hasToken takes other spaces as part of a word.
func isSpace(r rune) bool {
	return strings.ContainsRune(" \t\n\v\f\r", r)
}

func isSeparator(r rune) bool {
	return r < utf8.RuneSelf && (r < '0' || r > '9') && (r < 'A' || r > 'Z') && (r < 'a' || r > 'z')
}

// CheckSearchText tells whether a text can be searched for, for callers that
// have to answer before they query.
func CheckSearchText(text string, mode SearchMode) error {
	if text == "" {
		return nil
	}
	return addSearch(&clause{}, text, mode)
}

// addSearch adds the conditions for the filter's search text. Token mode wants
// every word of the text, phrase mode the text in its order; both match whole
// words only and ignore capitals. Substring mode matches anywhere, as written.
func addSearch(where *clause, text string, mode SearchMode) error {
	if len(text) > maxSearchLen {
		return fmt.Errorf("%w: it is longer than %d bytes", ErrSearchText, maxSearchLen)
	}
	if mode == SearchModeSubstring {
		where.add("position(message, ?) > 0", text)
		return nil
	}
	if !utf8.ValidString(text) {
		return fmt.Errorf("%w: it is not valid UTF-8", ErrSearchText)
	}

	parts := []string{strings.TrimFunc(text, isSpace)}
	if mode != SearchModePhrase {
		parts = strings.FieldsFunc(text, isSpace)
	}
	if len(parts) == 0 || parts[0] == "" {
		// Only white space: look for it as it is.
		where.add("position(message, ?) > 0", text)
		return nil
	}

	var tokens []string
	addToken := func(word string) {
		if !slices.Contains(tokens, word) {
			tokens = append(tokens, word)
		}
	}
	for _, part := range parts {
		words := strings.FieldsFunc(part, isSeparator)
		if len(words) == 1 && words[0] == part {
			addToken(part) // hasToken alone says it all
			continue
		}
		where.add("position(lowerUTF8(message), lowerUTF8(?)) > 0", part)
		if pattern := wholeWords(part); pattern != "" {
			where.add("match(message, ?)", "(?i)"+pattern)
		}
		// The index finds rows by whole words.
		for _, word := range words {
			if len(tokens) < maxIndexTokens {
				addToken(word)
			}
		}
	}
	for _, token := range tokens {
		// The expression of idx_message_lower, or the index is not used.
		where.add("hasToken(lowerUTF8(message), lowerUTF8(?))", token)
	}
	return nil
}

// wholeWords returns a pattern that finds the text where it does not cut a word,
// or "" if it cannot: its ends are not letters or digits.
func wholeWords(text string) string {
	first, _ := utf8.DecodeRuneInString(text)
	last, _ := utf8.DecodeLastRuneInString(text)
	if isSeparator(first) && isSeparator(last) {
		return ""
	}
	pattern := regexp.QuoteMeta(text)
	if !isSeparator(first) {
		pattern = `(?:^|` + separator + `)` + pattern
	}
	if !isSeparator(last) {
		pattern += `(?:` + separator + `|$)`
	}
	return pattern
}
