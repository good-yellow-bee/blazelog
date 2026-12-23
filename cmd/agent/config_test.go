package main

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/good-yellow-bee/blazelog/internal/agent"
	"github.com/good-yellow-bee/blazelog/internal/privacy"
)

func TestLoadConfig(t *testing.T) {
	tmpDir := t.TempDir()
	configFile := filepath.Join(tmpDir, "agent.yaml")

	configContent := `
server:
  address: "localhost:9443"
  tls:
    enabled: false

agent:
  name: "test-agent"
  batch_size: 50
  flush_interval: 2s

sources:
  - name: "nginx"
    type: "nginx"
    path: "/var/log/nginx/access.log"
    follow: true

labels:
  env: "test"
`

	if err := os.WriteFile(configFile, []byte(configContent), 0644); err != nil {
		t.Fatalf("write config: %v", err)
	}

	cfg, err := LoadConfig(configFile)
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}

	if cfg.Server.Address != "localhost:9443" {
		t.Errorf("Server.Address = %v, want 'localhost:9443'", cfg.Server.Address)
	}
	if cfg.Agent.Name != "test-agent" {
		t.Errorf("Agent.Name = %v, want 'test-agent'", cfg.Agent.Name)
	}
	if cfg.Agent.BatchSize != 50 {
		t.Errorf("Agent.BatchSize = %d, want 50", cfg.Agent.BatchSize)
	}
	if cfg.Agent.FlushInterval != 2*time.Second {
		t.Errorf("Agent.FlushInterval = %v, want 2s", cfg.Agent.FlushInterval)
	}
	if len(cfg.Sources) != 1 {
		t.Fatalf("len(Sources) = %d, want 1", len(cfg.Sources))
	}
	if cfg.Sources[0].Name != "nginx" {
		t.Errorf("Sources[0].Name = %v, want 'nginx'", cfg.Sources[0].Name)
	}
	if cfg.Labels["env"] != "test" {
		t.Errorf("Labels[env] = %v, want 'test'", cfg.Labels["env"])
	}
}

func TestAgentConfig(t *testing.T) {
	configFile := filepath.Join(t.TempDir(), "agent.yaml")
	content := `
server:
  address: "server:9443"
  tls: {ca_file: "ca.crt"}
agent: {id: "a", name: "n", project_id: "shop-a", key_file: "key", batch_size: 50, flush_interval: 2s}
reliability: {buffer_dir: "buf", buffer_max_size: "2KB", heartbeat_interval: 3s, reconnect_initial: 4s, reconnect_max: 5s}
sources:
  - {name: "one", type: "nginx", path: "one.log"}
  - {name: "two", type: "nginx", path: "two.log", project_id: "shop-b", start_at: "beginning", timezone: "Europe/Warsaw", masking: true}
masking: {enabled: false}
labels: {env: "test"}
`
	if err := os.WriteFile(configFile, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("BLAZELOG_AGENT_KEY", "from the environment")
	cfg, err := LoadConfig(configFile)
	if err != nil {
		t.Fatal(err)
	}
	got, err := cfg.agentConfig()
	if err != nil {
		t.Fatal(err)
	}
	warsaw, err := time.LoadLocation("Europe/Warsaw")
	if err != nil {
		t.Fatal(err)
	}
	on, off := true, false
	want := &agent.Config{
		ID:            "a",
		Name:          "n",
		ProjectID:     "shop-a",
		Key:           agent.Key{File: "key", Value: "from the environment"},
		ServerAddress: "server:9443",
		BatchSize:     50,
		FlushInterval: 2 * time.Second,
		Sources: []agent.SourceConfig{
			{Name: "one", Type: "nginx", Path: "one.log", Follow: true, Location: time.UTC, Masking: &off, Masker: privacy.Default()},
			{Name: "two", Type: "nginx", Path: "two.log", Follow: true, ProjectID: "shop-b", StartAt: "beginning", Location: warsaw, Masking: &on, Masker: privacy.Default()},
		},
		Labels:            map[string]string{"env": "test"},
		TLS:               &agent.TLSConfig{CAFile: "ca.crt"},
		BufferDir:         "buf",
		BufferMaxSize:     2048,
		HeartbeatInterval: 3 * time.Second,
		ReconnectInitial:  4 * time.Second,
		ReconnectMax:      5 * time.Second,
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got  %+v\nwant %+v", got, want)
	}
}

func TestLoadConfigStartAt(t *testing.T) {
	for value, ok := range map[string]bool{"beginning": true, "end": true, "start": false} {
		configFile := filepath.Join(t.TempDir(), "agent.yaml")
		content := `
server: {address: "localhost:9443", tls: {enabled: false}}
sources:
  - {name: "shop", type: "magento", path: "/var/log/*.log", start_at: "` + value + `"}
`
		if err := os.WriteFile(configFile, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		cfg, err := LoadConfig(configFile)
		if (err == nil) != ok {
			t.Errorf("start_at %q: error %v", value, err)
		}
		if ok && cfg.Sources[0].StartAt != value {
			t.Errorf("StartAt = %q, want %q", cfg.Sources[0].StartAt, value)
		}
	}
}

func TestLoadConfigTimezone(t *testing.T) {
	for value, ok := range map[string]bool{"": true, "Europe/Warsaw": true, "Local": true, "Europe/Warszawa": false} {
		configFile := filepath.Join(t.TempDir(), "agent.yaml")
		content := `
server: {address: "localhost:9443", tls: {enabled: false}}
sources:
  - {name: "shop", type: "nginx-error", path: "/var/log/x.log", timezone: "` + value + `"}
`
		if err := os.WriteFile(configFile, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := LoadConfig(configFile); (err == nil) != ok {
			t.Errorf("timezone %q: error %v", value, err)
		}
	}
}

func TestLoadConfigDefaults(t *testing.T) {
	tmpDir := t.TempDir()
	configFile := filepath.Join(tmpDir, "agent.yaml")

	// Minimal config without defaults
	configContent := `
server:
  address: "localhost:9443"
  tls:
    enabled: false

sources:
  - name: "test"
    type: "nginx"
    path: "/var/log/test.log"
`

	if err := os.WriteFile(configFile, []byte(configContent), 0644); err != nil {
		t.Fatalf("write config: %v", err)
	}

	cfg, err := LoadConfig(configFile)
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}

	// Check defaults were applied
	if cfg.Agent.BatchSize != 100 {
		t.Errorf("Agent.BatchSize = %d, want 100 (default)", cfg.Agent.BatchSize)
	}
	if cfg.Agent.FlushInterval != time.Second {
		t.Errorf("Agent.FlushInterval = %v, want 1s (default)", cfg.Agent.FlushInterval)
	}
}

func TestLoadConfigValidation(t *testing.T) {
	tests := []struct {
		name    string
		config  string
		wantErr string
	}{
		{
			name:    "missing server address",
			config:  "sources:\n  - name: test\n    type: nginx\n    path: /tmp/test.log",
			wantErr: "server.address is required",
		},
		{
			name:    "no sources",
			config:  "server:\n  address: localhost:9443\n  tls: {enabled: false}",
			wantErr: "at least one source is required",
		},
		{
			name:    "source missing name",
			config:  "server:\n  address: localhost:9443\n  tls: {enabled: false}\nsources:\n  - type: nginx\n    path: /tmp/test.log",
			wantErr: "sources[0].name is required",
		},
		{
			name:    "source missing path",
			config:  "server:\n  address: localhost:9443\n  tls: {enabled: false}\nsources:\n  - name: test\n    type: nginx",
			wantErr: "sources[0].path is required",
		},
		{
			name:    "source missing type",
			config:  "server:\n  address: localhost:9443\n  tls: {enabled: false}\nsources:\n  - name: test\n    path: /tmp/test.log",
			wantErr: "sources[0].type is required",
		},
		{
			name:    "certificate without its key",
			config:  "server:\n  address: localhost:9443\n  tls: {ca_file: ca.crt, cert_file: agent.crt}\nsources:\n  - {name: a, type: nginx, path: a.log}",
			wantErr: "belong together",
		},
		{
			name:    "one source name for two projects",
			config:  "server:\n  address: localhost:9443\n  tls: {enabled: false}\nsources:\n  - {name: a, type: nginx, path: a.log, project_id: one}\n  - {name: a, type: nginx, path: b.log, project_id: two}",
			wantErr: "used twice with different project_id",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tmpDir := t.TempDir()
			configFile := filepath.Join(tmpDir, "agent.yaml")

			if err := os.WriteFile(configFile, []byte(tt.config), 0644); err != nil {
				t.Fatalf("write config: %v", err)
			}

			_, err := LoadConfig(configFile)
			if err == nil {
				t.Fatalf("expected error containing %q", tt.wantErr)
			}
			if !contains(err.Error(), tt.wantErr) {
				t.Errorf("error = %v, want containing %q", err, tt.wantErr)
			}
		})
	}
}

func TestLoadConfigEncryptsByDefault(t *testing.T) {
	_, err := loadConfig(t, "server:\n  address: localhost:9443\nsources:\n  - {name: a, type: nginx, path: /tmp/a.log}")
	if err == nil || !strings.Contains(err.Error(), "server.tls.ca_file is required") {
		t.Fatalf("error = %v, want a missing CA", err)
	}
}

func TestWarnIgnoredSettings(t *testing.T) {
	cfg, err := loadConfig(t, `
server:
  address: localhost:9443
  tls: {enabled: false, ca: /tmp/ca.crt}
sources:
  - {name: a, type: nginx, path: /tmp/a.log, folow: true}
  - {name: b, type: nginx, path: /tmp/b.log, follow: false}
  - {name: c, type: nginx, path: /tmp/c.log, follow: true}
`)
	if err != nil {
		t.Fatal(err)
	}

	var got []string
	cfg.WarnIgnoredSettings(func(format string, args ...any) { got = append(got, fmt.Sprintf(format, args...)) })

	want := []string{"server.tls.ca (line 4)", "sources[0].folow (line 6)", `source "b"`, "TLS is disabled"}
	if len(got) != len(want) {
		t.Fatalf("warnings = %q, want %d", got, len(want))
	}
	for i := range want {
		if !strings.Contains(got[i], want[i]) {
			t.Errorf("warning %d = %q, want containing %q", i, got[i], want[i])
		}
	}
}

func TestParseBufferSize(t *testing.T) {
	for value, want := range map[string]int64{"512": 512, "10B": 10, "2KB": 2048, "500MB": 500 << 20, "1 gb": 1 << 30} {
		if got, err := parseBufferSize(value); err != nil || got != want {
			t.Errorf("parseBufferSize(%q) = %d, %v, want %d", value, got, err, want)
		}
	}
	for _, value := range []string{"", "MB", "lots", "-1MB", "0"} {
		if got, err := parseBufferSize(value); err == nil {
			t.Errorf("parseBufferSize(%q) = %d, want an error", value, got)
		}
	}
}

func loadConfig(t *testing.T, content string) (*Config, error) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "agent.yaml")
	if err := os.WriteFile(path, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
	return LoadConfig(path)
}

func TestLoadConfigFileNotFound(t *testing.T) {
	_, err := LoadConfig("/nonexistent/config.yaml")
	if err == nil {
		t.Fatal("expected error for nonexistent file")
	}
}

func TestLoadConfigMasking(t *testing.T) {
	tmpDir := t.TempDir()
	cfgPath := filepath.Join(tmpDir, "agent.yaml")
	validYAML := `
server:
  address: "localhost:9443"
  tls: {enabled: false}
masking:
  patterns:
    - name: "tax-id"
      pattern: '\bNIP-\d{10}\b'
      replacement: "[nip]"
sources:
  - name: "masked-default"
    type: "magento"
    path: "/tmp/a.log"
  - name: "unmasked"
    type: "magento"
    path: "/tmp/b.log"
    masking: false
`
	if err := os.WriteFile(cfgPath, []byte(validYAML), 0644); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadConfig(cfgPath)
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	if cfg.Sources[0].Masking != nil {
		t.Errorf("expected nil (default on) for source 0, got %v", *cfg.Sources[0].Masking)
	}
	if cfg.Sources[1].Masking == nil || *cfg.Sources[1].Masking {
		t.Errorf("expected explicit false for source 1")
	}
	if len(cfg.Masking.Patterns) != 1 || cfg.Masking.Patterns[0].Replacement != "[nip]" {
		t.Errorf("unexpected patterns: %+v", cfg.Masking.Patterns)
	}

	invalidYAML := `
server:
  address: "localhost:9443"
  tls: {enabled: false}
masking:
  patterns:
    - name: "broken"
      pattern: "[unclosed"
sources:
  - name: "s"
    type: "magento"
    path: "/tmp/a.log"
`
	badPath := filepath.Join(tmpDir, "bad.yaml")
	if err := os.WriteFile(badPath, []byte(invalidYAML), 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadConfig(badPath); err == nil {
		t.Fatal("expected error for invalid masking pattern")
	}
}

func contains(s, substr string) bool {
	return len(s) >= len(substr) && (s == substr || len(s) > 0 && containsSubstring(s, substr))
}

func containsSubstring(s, substr string) bool {
	for i := 0; i <= len(s)-len(substr); i++ {
		if s[i:i+len(substr)] == substr {
			return true
		}
	}
	return false
}

func TestShippedConfigsLoadWithoutUnknownKeys(t *testing.T) {
	for _, path := range []string{"../../configs/agent.yaml", "../../configs/agent-local.yaml", "../../deployments/docker/config/agent.yaml"} {
		cfg, err := LoadConfig(path)
		if err != nil {
			t.Errorf("%s: %v", path, err)
			continue
		}
		if len(cfg.unknownKeys)+len(cfg.notFollowed) > 0 {
			t.Errorf("%s: ignored settings %q %q", path, cfg.unknownKeys, cfg.notFollowed)
		}
		if local := strings.HasSuffix(path, "-local.yaml"); cfg.Server.TLS.Enabled == local {
			t.Errorf("%s: server.tls.enabled = %v", path, cfg.Server.TLS.Enabled)
		}
	}
}

func TestLoadConfigErrorNamesUnknownKeys(t *testing.T) {
	_, err := loadConfig(t, "server:\n  address: localhost:9443\n  tls: {certfile: a.crt}\nsources:\n  - {name: a, type: nginx, path: /tmp/a.log}")
	if err == nil || !strings.Contains(err.Error(), "server.tls.certfile (line 3)") {
		t.Fatalf("error = %v, want the misspelled key", err)
	}
}
