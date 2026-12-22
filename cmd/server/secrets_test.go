package main

import (
	"crypto/sha256"
	"encoding/base64"
	"strings"
	"testing"
)

var (
	goodKey      = testSecret(32)
	goodPassword = testSecret(24)
)

func testSecret(size int) string {
	sum := sha256.Sum256([]byte("test"))
	return base64.StdEncoding.EncodeToString(sum[:size])
}

// setGoodSecrets sets every secret to a usable value.
func setGoodSecrets(t *testing.T) {
	t.Helper()
	for _, name := range []string{"BLAZELOG_MASTER_KEY", "BLAZELOG_DB_KEY", "BLAZELOG_JWT_SECRET", "BLAZELOG_CSRF_SECRET"} {
		t.Setenv(name, goodKey)
	}
	t.Setenv("BLAZELOG_BOOTSTRAP_ADMIN_PASSWORD", goodPassword)
	t.Setenv("CLICKHOUSE_PASSWORD", goodPassword)
	t.Setenv("BLAZELOG_WEB_UI_ENABLED", "")
}

func secretsConfig() *Config {
	cfg := DefaultConfig()
	cfg.ClickHouse.Enabled = true
	cfg.ClickHouse.PasswordEnv = "CLICKHOUSE_PASSWORD"
	return cfg
}

func TestCheckSecrets_AcceptsGoodValues(t *testing.T) {
	setGoodSecrets(t)
	if err := checkSecrets(secretsConfig()); err != nil {
		t.Fatal(err)
	}

	for _, value := range []string{"fedcba9876543210fedcba9876543210", "aB3$xY7&kL9(mN2)pQ5*rS8+tU1-vW4=z"} {
		t.Setenv("BLAZELOG_MASTER_KEY", value)
		if err := checkSecrets(secretsConfig()); err != nil {
			t.Errorf("%q refused: %v", value, err)
		}
	}
}

func TestCheckSecrets_RefusesBadValues(t *testing.T) {
	names := []string{
		"BLAZELOG_MASTER_KEY", "BLAZELOG_DB_KEY", "BLAZELOG_JWT_SECRET", "BLAZELOG_CSRF_SECRET",
		"BLAZELOG_BOOTSTRAP_ADMIN_PASSWORD", "CLICKHOUSE_PASSWORD",
	}
	tests := []struct{ name, value, want string }{
		{"missing", "", "is not set"},
		{"blank", "   ", "is not set"},
		{"short", "x9K2m", "is too short"},
		{"shell command", "$(openssl rand -base64 32)", "holds a shell command"},
		{"escaped shell command", "$$(openssl rand -base64 32)", "holds a shell command"},
		{"variable with braces", "${SOME_SECRET_FROM_ANOTHER_PLACE_X}", "holds a shell command"},
		{"variable name", "$SOME_SECRET_FROM_ANOTHER_PLACE_XY", "holds a shell command"},
		{"repeated word", strings.Repeat("password", 5), "is not random"},
		{"placeholder", "<your-secret-value-goes-here-please>", "is a sample value"},
		{"sample", "ChangeMeNow123!", "is a sample value"},
		{"long sample", "please-change-me-to-a-long-random-value", "is a sample value"},
	}
	for _, name := range names {
		for _, tt := range tests {
			if name == "BLAZELOG_BOOTSTRAP_ADMIN_PASSWORD" && tt.value == "" {
				continue // reported only when the first user is created
			}
			t.Run(name+"/"+tt.name, func(t *testing.T) {
				setGoodSecrets(t)
				t.Setenv(name, tt.value)
				err := checkSecrets(secretsConfig())
				if err == nil {
					t.Fatal("accepted")
				}
				for _, want := range []string{name + " " + tt.want, "openssl rand -base64"} {
					if !strings.Contains(err.Error(), want) {
						t.Errorf("error = %v, want containing %q", err, want)
					}
				}
			})
		}
	}
}

func TestCheckSecrets_RefusesRepeatedCharacters(t *testing.T) {
	setGoodSecrets(t)
	t.Setenv("BLAZELOG_JWT_SECRET", strings.Repeat("ab", 20))
	if err := checkSecrets(secretsConfig()); err == nil || !strings.Contains(err.Error(), "BLAZELOG_JWT_SECRET is not random") {
		t.Fatalf("error = %v", err)
	}
}

func TestCheckSecrets_ReportsAllProblemsWithoutValues(t *testing.T) {
	setGoodSecrets(t)
	t.Setenv("BLAZELOG_MASTER_KEY", "tiny-one")
	t.Setenv("BLAZELOG_JWT_SECRET", "tiny-two")
	err := checkSecrets(secretsConfig())
	if err == nil {
		t.Fatal("accepted")
	}
	for _, name := range []string{"BLAZELOG_MASTER_KEY", "BLAZELOG_JWT_SECRET"} {
		if !strings.Contains(err.Error(), name) {
			t.Errorf("error does not name %s: %v", name, err)
		}
	}
	if strings.Contains(err.Error(), "tiny") {
		t.Errorf("error shows a value: %v", err)
	}
}

func TestCheckSecrets_OnlyChecksWhatIsUsed(t *testing.T) {
	t.Run("own variable name", func(t *testing.T) {
		setGoodSecrets(t)
		cfg := secretsConfig()
		cfg.Auth.JWTSecretEnv = "MY_JWT"
		t.Setenv("MY_JWT", "short")
		if err := checkSecrets(cfg); err == nil || !strings.Contains(err.Error(), "MY_JWT is too short") {
			t.Fatalf("error = %v", err)
		}
	})
	t.Run("web UI off", func(t *testing.T) {
		setGoodSecrets(t)
		t.Setenv("BLAZELOG_CSRF_SECRET", "")
		t.Setenv("BLAZELOG_WEB_UI_ENABLED", "false")
		if err := checkSecrets(secretsConfig()); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("ClickHouse off", func(t *testing.T) {
		setGoodSecrets(t)
		t.Setenv("CLICKHOUSE_PASSWORD", "")
		cfg := secretsConfig()
		cfg.ClickHouse.Enabled = false
		if err := checkSecrets(cfg); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("password in the config file", func(t *testing.T) {
		setGoodSecrets(t)
		cfg := secretsConfig()
		cfg.ClickHouse.PasswordEnv = ""
		cfg.ClickHouse.Password = "devpassword"
		if err := checkSecrets(cfg); err == nil || !strings.Contains(err.Error(), "clickhouse.password is a sample value") {
			t.Fatalf("error = %v", err)
		}
	})
}
