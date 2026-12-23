package main

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestLoadConfig(t *testing.T) {
	tmpDir := t.TempDir()
	configFile := filepath.Join(tmpDir, "agent.yaml")

	configContent := `
server:
  address: "localhost:9443"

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

func TestLoadConfigStartAt(t *testing.T) {
	for value, ok := range map[string]bool{"beginning": true, "end": true, "start": false} {
		configFile := filepath.Join(t.TempDir(), "agent.yaml")
		content := `
server: {address: "localhost:9443"}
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
server: {address: "localhost:9443"}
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
			config:  "server:\n  address: localhost:9443",
			wantErr: "at least one source is required",
		},
		{
			name:    "source missing name",
			config:  "server:\n  address: localhost:9443\nsources:\n  - type: nginx\n    path: /tmp/test.log",
			wantErr: "sources[0].name is required",
		},
		{
			name:    "source missing path",
			config:  "server:\n  address: localhost:9443\nsources:\n  - name: test\n    type: nginx",
			wantErr: "sources[0].path is required",
		},
		{
			name:    "source missing type",
			config:  "server:\n  address: localhost:9443\nsources:\n  - name: test\n    path: /tmp/test.log",
			wantErr: "sources[0].type is required",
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
