package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestConfigValidate_AllowsExplicitInsecureMode(t *testing.T) {
	cfg := DefaultConfig()
	cfg.Server.AllowInsecure = true
	cfg.Server.TLS.Enabled = false
	cfg.Server.HTTPTLS.Enabled = false

	if err := cfg.Validate(); err != nil {
		t.Fatalf("validate config: %v", err)
	}
}

func TestConfigValidate_RejectsImplicitInsecureMode(t *testing.T) {
	cfg := DefaultConfig()
	cfg.Server.AllowInsecure = false
	cfg.Server.TLS.Enabled = false
	cfg.Server.HTTPTLS.Enabled = false

	if err := cfg.Validate(); err == nil {
		t.Fatal("expected validation error when TLS is disabled without allow_insecure")
	}
}

func TestConfigValidate_RejectsInvalidAPIDurations(t *testing.T) {
	cfg := DefaultConfig()
	cfg.Server.AllowInsecure = true
	cfg.API.MaxQueryRange = "not-a-duration"

	if err := cfg.Validate(); err == nil {
		t.Fatal("expected validation error for invalid api.max_query_range")
	}
}

func TestDefaultConfig_MaxQueryRangeIsSevenDays(t *testing.T) {
	got, err := time.ParseDuration(DefaultConfig().API.MaxQueryRange)
	if err != nil || got != 7*24*time.Hour {
		t.Fatalf("default api.max_query_range = %v (%v), want 168h", got, err)
	}
}

func TestWarnIgnoredSettings(t *testing.T) {
	cfg := loadConfig(t, `
server:
  allow_insecure: true
  grpc_listen: "127.0.0.1:1"
metrics:
  enabled: false
  port: 9090
auth:
  trusted_origins: ["logs.example.com"]
clickhouse:
  password: "a"
  password_env: "B"
  retention_by_level: {error: 90}
ssh_connections:
  - {name: a, host: b, user: c, key_file: d, sources: [{path: e, type: nginx}]}
ssh:
  host_key_policy: tofu
`)

	var got []string
	cfg.WarnIgnoredSettings(func(format string, args ...any) { got = append(got, fmt.Sprintf(format, args...)) })

	want := []string{
		"server.grpc_listen (line 4)", "metrics.port (line 7)", "clickhouse.retention_by_level (line 13)", "ssh (line 16)",
		"ssh_connections", "auth.trusted_origins", "clickhouse.password is ignored",
	}
	if len(got) != len(want) {
		t.Fatalf("warnings = %q, want %d", got, len(want))
	}
	for i := range want {
		if !strings.Contains(got[i], want[i]) {
			t.Errorf("warning %d = %q, want containing %q", i, got[i], want[i])
		}
	}
}

func TestShippedConfigsLoadWithoutWarnings(t *testing.T) {
	for _, path := range []string{"../../configs/server.yaml", "../../configs/server-local.yaml", "../../deployments/docker/config/server.yaml"} {
		cfg, err := LoadConfig(path)
		if err != nil {
			t.Errorf("%s: %v", path, err)
			continue
		}
		cfg.WarnIgnoredSettings(func(format string, args ...any) { t.Errorf("%s: "+format, append([]any{path}, args...)...) })
		if insecure := strings.HasSuffix(path, "-local.yaml"); cfg.Server.AllowInsecure != insecure {
			t.Errorf("%s: allow_insecure = %v", path, cfg.Server.AllowInsecure)
		}
	}
}

func TestSecureCookiesFollowHTTPS(t *testing.T) {
	cfg := DefaultConfig()
	if cfg.secureCookies() {
		t.Error("secure cookies without HTTPS")
	}
	cfg.Server.HTTPTLS.Enabled = true
	if !cfg.secureCookies() {
		t.Error("no secure cookies with HTTPS")
	}
}

func loadConfig(t *testing.T, content string) *Config {
	t.Helper()
	path := filepath.Join(t.TempDir(), "server.yaml")
	if err := os.WriteFile(path, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

func TestValidateRefusesLockoutWithoutEffect(t *testing.T) {
	for name, set := range map[string]func(*Config){
		"threshold": func(c *Config) { c.Auth.LockoutThreshold = -1 },
		"negative":  func(c *Config) { c.Auth.LockoutDuration = "-1m" },
		"zero":      func(c *Config) { c.Auth.LockoutDuration = "0s" },
	} {
		cfg := DefaultConfig()
		cfg.Server.AllowInsecure = true
		if err := cfg.Validate(); err != nil {
			t.Fatalf("defaults: %v", err)
		}
		set(cfg)
		if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "auth.lockout_") {
			t.Errorf("%s: Validate() = %v", name, err)
		}
	}
}
