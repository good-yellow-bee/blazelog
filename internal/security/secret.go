package security

import (
	"fmt"
	"regexp"
	"strings"
	"unicode"
)

const (
	// MinKeyLength is the minimum accepted length for encryption and signing keys.
	MinKeyLength = 32
	// MinDistinctChars is the minimum number of distinct characters in a random secret.
	MinDistinctChars = 8
	// MakeKeyHint is the operator hint for generating a random 32-byte key.
	MakeKeyHint = "make one with: openssl rand -base64 32"
)

// placeholderMarkers are parts of sample values, compared without case and punctuation.
var placeholderMarkers = []string{
	"changeme", "changethis", "replaceme", "replacewith", "placeholder", "example",
	"yourmaster", "yourdb", "yourjwt", "yourcsrf", "yoursecret", "yourpassword", "yourkey",
	"generatedkey", "pleasechange", "supersecret", "secretkey", "devpassword", "strongpassword", "12345678",
}

// unexpandedPattern finds shell text that was stored instead of its result.
var unexpandedPattern = regexp.MustCompile("\\$\\(|\\$\\{|`|openssl rand|^\\$+[A-Za-z_][A-Za-z0-9_]*$")

// SecretProblem returns a human-readable problem description if value is missing,
// a placeholder, an unexpanded shell expression, too short, or low-entropy;
// otherwise it returns an empty string. Values never appear in the returned message.
func SecretProblem(value string, minLength int) string {
	trimmed := strings.TrimSpace(value)
	switch {
	case trimmed == "":
		return "is not set"
	case unexpandedPattern.MatchString(trimmed):
		return "holds a shell command or variable name instead of its result"
	case isPlaceholder(trimmed):
		return "is a sample value"
	case len(trimmed) < minLength:
		return fmt.Sprintf("is too short (%d characters, at least %d needed)", len(trimmed), minLength)
	case distinctChars(trimmed) < MinDistinctChars:
		return "is not random (it repeats a few characters)"
	}
	return ""
}

func isPlaceholder(value string) bool {
	if strings.HasPrefix(value, "<") && strings.HasSuffix(value, ">") {
		return true
	}
	plain := strings.Map(func(r rune) rune {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			return unicode.ToLower(r)
		}
		return -1
	}, value)
	for _, marker := range placeholderMarkers {
		if strings.Contains(plain, marker) {
			return true
		}
	}
	return false
}

func distinctChars(value string) int {
	seen := make(map[rune]struct{})
	for _, r := range value {
		seen[r] = struct{}{}
	}
	return len(seen)
}
