package main

import (
	"errors"
	"fmt"
	"os"

	"github.com/good-yellow-bee/blazelog/internal/security"
)

const (
	minKeyLength       = security.MinKeyLength
	minPasswordLength  = 16
	minBootstrapLength = 12

	makeKeyHint      = security.MakeKeyHint
	makePasswordHint = "make one with: openssl rand -base64 24"
)

// checkSecrets reports every secret that is missing or unusable. Values never appear in the message.
func checkSecrets(cfg *Config) error {
	var errs []error
	key := func(name string) {
		value := os.Getenv(name)
		if problem := secretProblem(value, minKeyLength); problem != "" {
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
			errs = append(errs, fmt.Errorf("%s %s; %s, or remove it if the admin account exists "+
				"(and change that account's password if it is this value: blazelog user passwd --username admin)", bootstrap, problem, makePasswordHint))
		}
	}

	return errors.Join(errs...)
}

// secretProblem says what is wrong with a secret, or returns "" for a usable one.
func secretProblem(value string, minLength int) string {
	return security.SecretProblem(value, minLength)
}

func webUIEnabled() bool {
	return os.Getenv("BLAZELOG_WEB_UI_ENABLED") != "false"
}
