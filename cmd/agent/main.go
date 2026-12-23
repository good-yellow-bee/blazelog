package main

import (
	"context"
	"fmt"
	"log"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/good-yellow-bee/blazelog/internal/agent"
	"github.com/good-yellow-bee/blazelog/internal/parser"
	"github.com/good-yellow-bee/blazelog/pkg/config"
	"github.com/spf13/cobra"
)

var (
	configFile string
	serverAddr string
	verbose    bool
)

var rootCmd = &cobra.Command{
	Use:   "blazelog-agent",
	Short: "BlazeLog Agent - Log collection agent",
	Long: `BlazeLog Agent collects logs from local files and streams them
to a BlazeLog server for processing and analysis.`,
	RunE: runAgent,
}

var versionCmd = &cobra.Command{
	Use:   "version",
	Short: "Print version information",
	Run: func(cmd *cobra.Command, args []string) {
		fmt.Printf("blazelog-agent %s\n", config.Version)
		fmt.Printf("  commit: %s\n", config.Commit)
		fmt.Printf("  built:  %s\n", config.BuildTime)
	},
}

func init() {
	rootCmd.PersistentFlags().StringVarP(&configFile, "config", "c", "agent.yaml", "config file path")
	rootCmd.PersistentFlags().StringVarP(&serverAddr, "server", "s", "", "server address (overrides config)")
	rootCmd.PersistentFlags().BoolVarP(&verbose, "verbose", "v", false, "verbose output")

	rootCmd.AddCommand(versionCmd)
}

func main() {
	if err := rootCmd.Execute(); err != nil {
		os.Exit(1)
	}
}

func runAgent(cmd *cobra.Command, args []string) error {
	cmd.SilenceUsage = true // the usage text would bury the error

	// Load configuration
	cfg, err := LoadConfig(configFile)
	if err != nil {
		return fmt.Errorf("load config: %w", err)
	}

	cfg.WarnIgnoredSettings(log.Printf)

	// Override server address if provided
	if serverAddr != "" {
		cfg.Server.Address = serverAddr
	}

	// Register custom parsers
	if len(cfg.Parsers) > 0 {
		if err := parser.RegisterCustomParsers(parser.DefaultRegistry, cfg.Parsers); err != nil {
			return fmt.Errorf("register custom parsers: %w", err)
		}
		if verbose {
			log.Printf("registered %d custom parsers", len(cfg.Parsers))
		}
	}

	agentCfg, err := cfg.agentConfig()
	if err != nil {
		return err
	}

	// Create agent
	a, err := agent.New(agentCfg)
	if err != nil {
		return fmt.Errorf("create agent: %w", err)
	}

	// Setup signal handling
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	sigChan := make(chan os.Signal, 1)
	signal.Notify(sigChan, syscall.SIGINT, syscall.SIGTERM)

	go func() {
		sig := <-sigChan
		log.Printf("received signal %v, shutting down...", sig)
		cancel()
	}()

	// Run agent
	log.Printf("starting blazelog-agent %s", config.Version)
	log.Printf("connecting to %s", cfg.Server.Address)
	log.Printf("collecting from %d sources", len(cfg.Sources))

	if err := a.Run(ctx); err != nil {
		return fmt.Errorf("run agent: %w", err)
	}

	log.Printf("agent stopped")
	return nil
}

// agentConfig returns the settings of the agent itself.
func (c *Config) agentConfig() (*agent.Config, error) {
	masker, err := c.buildMasker()
	if err != nil {
		return nil, fmt.Errorf("init masker: %w", err)
	}

	sources := make([]agent.SourceConfig, len(c.Sources))
	for i, src := range c.Sources {
		masking := src.Masking
		if masking == nil {
			masking = c.Masking.Enabled
		}
		location, err := time.LoadLocation(src.Timezone)
		if err != nil {
			return nil, fmt.Errorf("sources[%d].timezone: %w", i, err)
		}
		sources[i] = agent.SourceConfig{
			Name:      src.Name,
			Type:      src.Type,
			Path:      src.Path,
			Follow:    src.Follow,
			ProjectID: src.ProjectID,
			StartAt:   src.StartAt,
			Location:  location,
			Masking:   masking,
			Masker:    masker,
		}
	}

	bufferMaxSize, err := parseBufferSize(c.Reliability.BufferMaxSize)
	if err != nil {
		return nil, fmt.Errorf("reliability.buffer_max_size: %w", err)
	}

	agentCfg := &agent.Config{
		ID:            c.Agent.ID,
		Name:          c.Agent.Name,
		ProjectID:     c.Agent.ProjectID,
		Key:           agent.Key{File: c.Agent.KeyFile, Value: os.Getenv("BLAZELOG_AGENT_KEY")},
		ServerAddress: c.Server.Address,
		BatchSize:     c.Agent.BatchSize,
		FlushInterval: c.Agent.FlushInterval,
		Sources:       sources,
		Labels:        c.Labels,
		Verbose:       verbose,

		// Reliability settings
		BufferDir:         c.Reliability.BufferDir,
		BufferMaxSize:     bufferMaxSize,
		HeartbeatInterval: c.Reliability.HeartbeatInterval,
		ReconnectInitial:  c.Reliability.ReconnectInitial,
		ReconnectMax:      c.Reliability.ReconnectMax,
	}

	// Configure TLS if enabled
	if c.Server.TLS.Enabled {
		agentCfg.TLS = &agent.TLSConfig{
			CertFile:           c.Server.TLS.CertFile,
			KeyFile:            c.Server.TLS.KeyFile,
			CAFile:             c.Server.TLS.CAFile,
			InsecureSkipVerify: c.Server.TLS.InsecureSkipVerify,
		}
	}
	return agentCfg, nil
}
