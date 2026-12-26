package main

import (
	"strings"
	"testing"
)

func TestConfigValidate_RejectsNegativeValues(t *testing.T) {
	tests := map[string]func(*Config){
		"auth.access_token_ttl":      func(c *Config) { c.Auth.AccessTokenTTL = "-1s" },
		"auth.refresh_token_ttl":     func(c *Config) { c.Auth.RefreshTokenTTL = "-1s" },
		"auth.rate_limit_per_ip":     func(c *Config) { c.Auth.RateLimitPerIP = -1 },
		"auth.rate_limit_per_user":   func(c *Config) { c.Auth.RateLimitPerUser = -1 },
		"clickhouse.flush_interval":  func(c *Config) { c.ClickHouse.FlushInterval = "-1s" },
		"clickhouse.batch_size":      func(c *Config) { c.ClickHouse.BatchSize = -1 },
		"clickhouse.max_buffer_size": func(c *Config) { c.ClickHouse.MaxBufferSize = -1 },
		"clickhouse.max_open_conns":  func(c *Config) { c.ClickHouse.MaxOpenConns = -1 },
	}
	for field, set := range tests {
		t.Run(field, func(t *testing.T) {
			cfg := DefaultConfig()
			cfg.Server.AllowInsecure = true
			cfg.ClickHouse.Enabled = true
			set(cfg)
			if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), field) {
				t.Errorf("error = %v, want one naming %s", err, field)
			}
		})
	}
}

func TestConfigValidate_IgnoresClickHouseValuesWhenItIsOff(t *testing.T) {
	cfg := DefaultConfig()
	cfg.Server.AllowInsecure = true
	cfg.ClickHouse.Enabled = false
	cfg.ClickHouse.FlushInterval, cfg.ClickHouse.BatchSize = "5", -1
	if err := cfg.Validate(); err != nil {
		t.Errorf("validate: %v", err)
	}
}
