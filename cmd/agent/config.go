// Package main provides the BlazeLog agent CLI.
package main

import (
	"fmt"
	"os"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/good-yellow-bee/blazelog/internal/agent"
	"github.com/good-yellow-bee/blazelog/internal/parser"
	"github.com/good-yellow-bee/blazelog/internal/privacy"
	"github.com/good-yellow-bee/blazelog/pkg/config"
	"gopkg.in/yaml.v3"
)

// Config represents the agent configuration.
type Config struct {
	Server      ServerConfig                `yaml:"server"`
	Agent       AgentConfig                 `yaml:"agent"`
	Reliability ReliabilityConfig           `yaml:"reliability"`
	Masking     MaskingConfig               `yaml:"masking"`
	Parsers     []parser.CustomParserConfig `yaml:"parsers"`
	Sources     []SourceConfig              `yaml:"sources"`
	Labels      map[string]string           `yaml:"labels"`

	unknownKeys []string // keys of the config file that no field reads
	notFollowed []string // sources with follow: false, which has no effect
}

// MaskingConfig configures personal data masking in the agent.
type MaskingConfig struct {
	Enabled  *bool                  `yaml:"enabled"`  // default: true
	Patterns []MaskingPatternConfig `yaml:"patterns"` // custom owner patterns applied after built-in rules
}

// MaskingPatternConfig defines one custom masking regex pattern.
type MaskingPatternConfig struct {
	Name        string `yaml:"name"`
	Pattern     string `yaml:"pattern"`
	Replacement string `yaml:"replacement"` // default: [secret]
}

// ServerConfig contains server connection settings.
type ServerConfig struct {
	Address string    `yaml:"address"` // host:port
	TLS     TLSConfig `yaml:"tls"`     // TLS configuration
}

// TLSConfig contains TLS settings for the agent.
type TLSConfig struct {
	Enabled            bool   `yaml:"enabled"`              // on unless set to false (local trials only)
	CertFile           string `yaml:"cert_file"`            // Agent certificate file, if the server asks for one
	KeyFile            string `yaml:"key_file"`             // Agent private key file
	CAFile             string `yaml:"ca_file"`              // CA certificate for verifying server cert
	InsecureSkipVerify bool   `yaml:"insecure_skip_verify"` // Skip server cert verification (dev only)
}

// AgentConfig contains agent settings.
type AgentConfig struct {
	ID            string        `yaml:"id"`             // optional; if empty, one is generated and kept in the buffer directory
	Name          string        `yaml:"name"`           // human-readable name
	KeyFile       string        `yaml:"key_file"`       // file with the agent's key; without it BLAZELOG_AGENT_KEY is used
	ProjectID     string        `yaml:"project_id"`     // project of the sources that name none
	BatchSize     int           `yaml:"batch_size"`     // entries per batch (default: 100)
	FlushInterval time.Duration `yaml:"flush_interval"` // batch flush interval (default: 1s)
}

// ReliabilityConfig contains reliability settings.
type ReliabilityConfig struct {
	BufferDir         string        `yaml:"buffer_dir"`         // buffer directory (default: ~/.blazelog/buffer)
	BufferMaxSize     string        `yaml:"buffer_max_size"`    // max buffer size (default: 100MB)
	HeartbeatInterval time.Duration `yaml:"heartbeat_interval"` // heartbeat interval (default: 15s)
	ReconnectInitial  time.Duration `yaml:"reconnect_initial"`  // initial reconnect delay (default: 1s)
	ReconnectMax      time.Duration `yaml:"reconnect_max"`      // max reconnect delay (default: 30s)
}

// SourceConfig defines a log source to collect.
type SourceConfig struct {
	Name   string `yaml:"name"`   // source identifier
	Type   string `yaml:"type"`   // a built-in type (see docs/CONFIGURATION.md) or a name from parsers
	Path   string `yaml:"path"`   // file path or glob pattern
	Follow bool   `yaml:"follow"` // always on, false has no effect

	// ProjectID is the project of this source, needed when the agent has several.
	ProjectID string `yaml:"project_id"`

	// StartAt is where the first start of the source begins: "end" (default) or "beginning".
	StartAt string `yaml:"start_at"`

	// Masking controls personal data masking for this source (nil = inherit agent default, which is true).
	Masking *bool `yaml:"masking"`

	// Timezone is the zone of timestamps that do not name one, such as "Europe/Warsaw" (default: UTC).
	Timezone string `yaml:"timezone"`
}

// LoadConfig loads configuration from a YAML file.
func LoadConfig(path string) (*Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read config file: %w", err)
	}

	cfg := Config{Server: ServerConfig{TLS: TLSConfig{Enabled: true}}}
	if err := yaml.Unmarshal(data, &cfg); err != nil {
		return nil, fmt.Errorf("parse config: %w", err)
	}

	cfg.unknownKeys, err = config.UnknownKeys(data, &cfg)
	if err != nil {
		return nil, fmt.Errorf("parse config: %w", err)
	}

	var follow struct {
		Sources []struct {
			Name   string `yaml:"name"`
			Follow *bool  `yaml:"follow"`
		} `yaml:"sources"`
	}
	if err := yaml.Unmarshal(data, &follow); err != nil {
		return nil, fmt.Errorf("parse config: %w", err)
	}
	for _, src := range follow.Sources {
		if src.Follow != nil && !*src.Follow {
			cfg.notFollowed = append(cfg.notFollowed, src.Name)
		}
	}

	cfg.setDefaults()

	if err := cfg.Validate(); err != nil {
		return nil, fmt.Errorf("validate config: %w%s", err, config.UnknownKeysHint(cfg.unknownKeys))
	}

	return &cfg, nil
}

// setDefaults sets default values for missing config fields.
func (c *Config) setDefaults() {
	if c.Agent.Name == "" {
		hostname, _ := os.Hostname()
		c.Agent.Name = hostname
	}
	if c.Agent.BatchSize <= 0 {
		c.Agent.BatchSize = 100
	}
	if c.Agent.FlushInterval <= 0 {
		c.Agent.FlushInterval = time.Second
	}
	for i := range c.Sources {
		if !c.Sources[i].Follow {
			c.Sources[i].Follow = true
		}
	}
	if c.Labels == nil {
		c.Labels = make(map[string]string)
	}

	// Reliability defaults
	if c.Reliability.BufferMaxSize == "" {
		c.Reliability.BufferMaxSize = "100MB"
	}
	if c.Reliability.HeartbeatInterval <= 0 {
		c.Reliability.HeartbeatInterval = 15 * time.Second
	}
	if c.Reliability.ReconnectInitial <= 0 {
		c.Reliability.ReconnectInitial = time.Second
	}
	if c.Reliability.ReconnectMax <= 0 {
		c.Reliability.ReconnectMax = 30 * time.Second
	}
}

// Validate checks the configuration for errors.
func (c *Config) Validate() error {
	if c.Server.Address == "" {
		return fmt.Errorf("server.address is required")
	}
	if c.Server.TLS.Enabled {
		if !c.Server.TLS.InsecureSkipVerify && c.Server.TLS.CAFile == "" {
			return fmt.Errorf("server.tls.ca_file is required (for a local trial without encryption set server.tls.enabled: false)")
		}
		if (c.Server.TLS.CertFile == "") != (c.Server.TLS.KeyFile == "") {
			return fmt.Errorf("server.tls.cert_file and server.tls.key_file belong together: set both or none")
		}
	}
	if _, err := parseBufferSize(c.Reliability.BufferMaxSize); err != nil {
		return fmt.Errorf("reliability.buffer_max_size: %w", err)
	}
	if len(c.Sources) == 0 {
		return fmt.Errorf("at least one source is required")
	}
	projects := make(map[string]string)
	for i, src := range c.Sources {
		if src.Name == "" {
			return fmt.Errorf("sources[%d].name is required", i)
		}
		if src.Path == "" {
			return fmt.Errorf("sources[%d].path is required", i)
		}
		if src.Type == "" {
			return fmt.Errorf("sources[%d].type is required", i)
		}
		if project, ok := projects[src.Name]; ok && project != src.ProjectID {
			return fmt.Errorf("sources[%d].name %q is used twice with different project_id values", i, src.Name)
		}
		projects[src.Name] = src.ProjectID
		switch src.StartAt {
		case "", "end", agent.StartAtBeginning:
		default:
			return fmt.Errorf("sources[%d].start_at must be \"beginning\" or \"end\", not %q", i, src.StartAt)
		}
		if _, err := time.LoadLocation(src.Timezone); err != nil {
			return fmt.Errorf("sources[%d].timezone: %w", i, err)
		}
	}
	if _, err := c.buildMasker(); err != nil {
		return err
	}
	return nil
}

// WarnIgnoredSettings logs every setting in the config file that has no effect.
func (c *Config) WarnIgnoredSettings(logger func(format string, args ...any)) {
	for _, key := range c.unknownKeys {
		logger("CONFIG WARNING: unknown key %s is ignored", key)
	}
	for _, name := range c.notFollowed {
		logger("CONFIG WARNING: follow: false of source %q is ignored: the agent always follows its files", name)
	}
	if !c.Server.TLS.Enabled {
		logger("SECURITY WARNING: TLS is disabled. Logs travel to the server unencrypted.")
	}
}

// buildMasker compiles the configured custom masking patterns.
func (c *Config) buildMasker() (*privacy.Masker, error) {
	if len(c.Masking.Patterns) == 0 {
		return privacy.Default(), nil
	}
	patterns := make([]privacy.CustomPattern, len(c.Masking.Patterns))
	for i, p := range c.Masking.Patterns {
		patterns[i] = privacy.CustomPattern{
			Name:        p.Name,
			Pattern:     p.Pattern,
			Replacement: p.Replacement,
		}
	}
	return privacy.New(patterns)
}

// Hostname returns the system hostname.
func Hostname() string {
	hostname, _ := os.Hostname()
	return hostname
}

// OS returns the operating system.
func OS() string {
	return runtime.GOOS
}

// Arch returns the CPU architecture.
func Arch() string {
	return runtime.GOARCH
}

// parseBufferSize parses sizes like "100MB" or "1024" to bytes.
func parseBufferSize(s string) (int64, error) {
	number := strings.TrimSpace(strings.ToUpper(s))
	multiplier := int64(1)
	for _, unit := range []struct {
		suffix string
		bytes  int64
	}{{"KB", 1 << 10}, {"MB", 1 << 20}, {"GB", 1 << 30}, {"B", 1}} {
		if rest, ok := strings.CutSuffix(number, unit.suffix); ok {
			number, multiplier = strings.TrimSpace(rest), unit.bytes
			break
		}
	}

	value, err := strconv.ParseInt(number, 10, 64)
	if err != nil || value <= 0 {
		return 0, fmt.Errorf("invalid size %q (use a number with B, KB, MB or GB)", s)
	}
	return value * multiplier, nil
}
