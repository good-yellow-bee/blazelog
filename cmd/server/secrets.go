package main

import (
	"errors"
	"fmt"
	"os"
	"regexp"
	"strings"
	"unicode"
)

const (
	minKeyLength        = 32
	minPasswordLength   = 16
	minBootstrapLength  = 12 // same rule as for every user password
	minKeyDistinctChars = 8

	makeKeyHint      = "make one with: openssl rand -base64 32"
	makePasswordHint = "make one with: openssl rand -base64 24"
)

// placeholderMarkers are parts of sample values, compared without case and punctuation.
var placeholderMarkers = []string{
	"changeme", "changethis", "replaceme", "replacewith", "placeholder", "example",
	"yourmaster", "yourdb", "yourjwt", "yourcsrf", "yoursecret", "yourpassword", "yourkey",
	"generatedkey", "devpassword", "strongpassword", "12345678",
}

// unexpandedPattern finds shell text that was stored instead of its result.
var unexpandedPattern = regexp.MustCompile("\\$\\(|\\$\\{|`|openssl rand|^\\$+[A-Za-z_][A-Za-z0-9_]*$")

// checkSecrets reports every secret that is missing or unusable. Values never appear in the message.
func checkSecrets(cfg *Config) error {
	var errs []error
	key := func(name string) {
		value := os.Getenv(name)
		problem := secretProblem(value, minKeyLength)
		if problem == "" && distinctChars(value) < minKeyDistinctChars {
			problem = "is not random (it repeats a few characters)"
		}
		if problem != "" {
			errs = append(errs, fmt.Errorf("%s %s; %s", name, problem, makeKeyHint))
		}
	}

	key("BLAZELOG_MASTER_KEY")
	key("BLAZELOG_DB_KEY")
	key(cfg.Auth.JWTSecretEnv)
	if webUIEnabled() {
		key(cfg.Auth.CSRFSecretEnv)
	}

	if ch := cfg.ClickHouse; ch.Enabled && (ch.PasswordEnv != "" || ch.Password != "") {
		name, value := "clickhouse.password", ch.Password
		if ch.PasswordEnv != "" {
			name, value = ch.PasswordEnv, os.Getenv(ch.PasswordEnv)
		}
		if problem := secretProblem(value, minPasswordLength); problem != "" {
			errs = append(errs, fmt.Errorf("%s %s; %s", name, problem, makePasswordHint))
		}
	}

	// Needed only until the first user exists, so a missing value is reported when that user is created.
	const bootstrap = "BLAZELOG_BOOTSTRAP_ADMIN_PASSWORD"
	if value := os.Getenv(bootstrap); value != "" {
		if problem := secretProblem(value, minBootstrapLength); problem != "" {
			errs = append(errs, fmt.Errorf("%s %s; %s (if the admin account was created with this value, "+
				"change its password with: blazectl user passwd --username admin)", bootstrap, problem, makePasswordHint))
		}
	}

	return errors.Join(errs...)
}

// secretProblem says what is wrong with a secret, or returns "" for a usable one.
func secretProblem(value string, minLength int) string {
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

func webUIEnabled() bool {
	return os.Getenv("BLAZELOG_WEB_UI_ENABLED") != "false"
}
