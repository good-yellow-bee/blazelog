package main

import (
	"context"
	"crypto/tls"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"regexp"
	"syscall"
	"time"

	"github.com/good-yellow-bee/blazelog/internal/api"
	"github.com/good-yellow-bee/blazelog/internal/api/health"
	"github.com/good-yellow-bee/blazelog/internal/metrics"
	"github.com/good-yellow-bee/blazelog/internal/server"
	"github.com/good-yellow-bee/blazelog/internal/storage"
	"github.com/good-yellow-bee/blazelog/pkg/config"
	"github.com/spf13/cobra"
)

var (
	configFile string
	profile    string
	grpcAddr   string
	verbose    bool
)

var rootCmd = &cobra.Command{
	Use:   "blazelog-server",
	Short: "BlazeLog Server - Central log processing server",
	Long: `BlazeLog Server receives logs from agents, processes them,
and provides a central point for log management and analysis.`,
	RunE: runServer,
}

var versionCmd = &cobra.Command{
	Use:   "version",
	Short: "Print version information",
	Run: func(cmd *cobra.Command, args []string) {
		fmt.Printf("blazelog-server %s\n", config.Version)
		fmt.Printf("  commit: %s\n", config.Commit)
		fmt.Printf("  built:  %s\n", config.BuildTime)
	},
}

var healthCmd = &cobra.Command{
	Use:   "health",
	Short: "Check server health (for container health checks)",
	RunE:  runHealthCheck,
}

var initDBCmd = &cobra.Command{
	Use:   "init-db",
	Args:  cobra.NoArgs,
	Short: "Explicitly initialize a new encrypted SQLite database",
	Long: `Create and initialize a new encrypted SQLite database at the configured
database.path using BLAZELOG_DB_KEY. Refuses to overwrite an existing file or
orphaned WAL/SHM/journal sidecar.`,
	RunE: runInitDB,
}

var dbPathCmd = &cobra.Command{
	Use:   "db-path",
	Args:  cobra.NoArgs,
	Short: "Print the configured SQLite database path",
	RunE:  runDBPath,
}

func init() {
	rootCmd.PersistentFlags().StringVarP(&configFile, "config", "c", "", "config file path (optional)")
	rootCmd.PersistentFlags().StringVarP(&profile, "profile", "p", "", "config profile, loads configs/server-{profile}.yaml")
	rootCmd.PersistentFlags().StringVarP(&grpcAddr, "address", "a", "", "gRPC listen address (overrides config, default \":9443\")")
	rootCmd.PersistentFlags().BoolVarP(&verbose, "verbose", "v", false, "verbose output")

	rootCmd.AddCommand(versionCmd)
	rootCmd.AddCommand(healthCmd)
	rootCmd.AddCommand(initDBCmd)
	rootCmd.AddCommand(dbPathCmd)

	healthCmd.Flags().String("url", "", "health endpoint URL (default: this machine, port and scheme from --config)")
}

func main() {
	if err := rootCmd.Execute(); err != nil {
		os.Exit(1)
	}
}

// configPath returns the config file named by --config or --profile, empty if neither is given.
func configPath() (string, error) {
	if configFile != "" && profile != "" {
		return "", fmt.Errorf("cannot use both --config and --profile flags; choose one")
	}
	if configFile != "" || profile == "" {
		return configFile, nil
	}
	if !profilePattern.MatchString(profile) {
		return "", fmt.Errorf("invalid profile %q: must contain only letters, numbers, and hyphens", profile)
	}
	return fmt.Sprintf("configs/server-%s.yaml", profile), nil
}

// runHealthCheck asks a running server for its health.
func runHealthCheck(cmd *cobra.Command, args []string) error {
	url, _ := cmd.Flags().GetString("url")
	ownServer := url == ""
	if ownServer {
		cfg := &Config{}
		cfg.setDefaults()
		path, err := configPath()
		if err != nil {
			return err
		}
		if path != "" {
			if cfg, err = LoadConfig(path); err != nil {
				return fmt.Errorf("load config: %w", err)
			}
		}
		if url, err = localHealthURL(cfg); err != nil {
			return err
		}
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return fmt.Errorf("create request: %w", err)
	}

	client := &http.Client{}
	if ownServer || isLoopback(req.URL.Hostname()) {
		// The certificate names the public address, which this check does not use.
		client.Transport = &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}
	}
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("health check failed: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("unhealthy: status %d", resp.StatusCode)
	}

	fmt.Println("healthy")
	return nil
}

// localHealthURL returns the readiness URL of the server that runs with cfg on this machine.
func localHealthURL(cfg *Config) (string, error) {
	host, port, err := net.SplitHostPort(cfg.Server.HTTPAddress)
	if err != nil {
		return "", fmt.Errorf("server.http_address: %w", err)
	}
	if ip := net.ParseIP(host); host == "" || (ip != nil && ip.IsUnspecified()) {
		host = "127.0.0.1"
	}
	scheme := "http"
	if cfg.Server.HTTPTLS.Enabled {
		scheme = "https"
	}
	return fmt.Sprintf("%s://%s/health/ready", scheme, net.JoinHostPort(host, port)), nil
}

func isLoopback(host string) bool {
	ip := net.ParseIP(host)
	return host == "localhost" || (ip != nil && ip.IsLoopback())
}

// profilePattern validates profile names (alphanumeric and hyphens only).
var profilePattern = regexp.MustCompile(`^[a-zA-Z0-9-]+$`)

func loadServerConfig() (*Config, string, error) {
	cfgPath, err := configPath()
	if err != nil {
		return nil, "", err
	}
	if cfgPath == "" {
		return DefaultConfig(), "", nil
	}
	cfg, err := LoadConfig(cfgPath)
	if err != nil {
		if profile != "" {
			return nil, "", fmt.Errorf("load config for profile %q: %w", profile, err)
		}
		return nil, "", fmt.Errorf("load config: %w", err)
	}
	return cfg, cfgPath, nil
}

// runDBPath prints the resolved database.path from the server configuration.
func runDBPath(cmd *cobra.Command, args []string) error {
	cmd.SilenceUsage = true
	cfg, _, err := loadServerConfig()
	if err != nil {
		return err
	}
	fmt.Fprintln(cmd.OutOrStdout(), cfg.Database.Path)
	return nil
}

// runInitDB explicitly initializes a new encrypted SQLite database at cfg.Database.Path.
func runInitDB(cmd *cobra.Command, args []string) error {
	cmd.SilenceUsage = true

	cfg, _, err := loadServerConfig()
	if err != nil {
		return err
	}

	dbKey := os.Getenv("BLAZELOG_DB_KEY")
	if problem := secretProblem(dbKey, minKeyLength); problem != "" {
		return fmt.Errorf("BLAZELOG_DB_KEY %s; %s", problem, makeKeyHint)
	}

	store := storage.NewSQLiteStorage(cfg.Database.Path, nil, []byte(dbKey))
	if err := store.Init(); err != nil {
		return fmt.Errorf("initialize database: %w", err)
	}
	if err := store.Close(); err != nil {
		return fmt.Errorf("close initialized database: %w", err)
	}

	log.Printf("database initialized at %s", cfg.Database.Path)
	return nil
}

func runServer(cmd *cobra.Command, args []string) error {
	cmd.SilenceUsage = true // the usage text would bury the error

	cfg, cfgPath, err := loadServerConfig()
	if err != nil {
		return err
	}
	if cfgPath != "" {
		if profile != "" {
			log.Printf("loaded config from %s (profile: %s)", cfgPath, profile)
		} else {
			log.Printf("loaded config from %s", cfgPath)
		}
	}

	// Override with CLI flags
	if grpcAddr != "" {
		cfg.Server.GRPCAddress = grpcAddr
	}
	cfg.Verbose = verbose

	// Validate the effective configuration (including defaults and CLI overrides).
	if err := cfg.Validate(); err != nil {
		return fmt.Errorf("validate config: %w", err)
	}

	// Log security warnings for insecure configuration
	cfg.WarnSecurityIssues(log.Printf)
	cfg.WarnIgnoredSettings(log.Printf)

	if err := checkSecrets(cfg); err != nil {
		return fmt.Errorf("check secrets:\n%w", err)
	}
	masterKey := os.Getenv("BLAZELOG_MASTER_KEY")
	dbKey := os.Getenv("BLAZELOG_DB_KEY")

	// Open existing encrypted database
	store := storage.NewSQLiteStorage(cfg.Database.Path, []byte(masterKey), []byte(dbKey))
	if err := store.Open(); err != nil {
		return fmt.Errorf("open database: %w", err)
	}
	defer store.Close()

	if err := store.Migrate(); err != nil {
		return fmt.Errorf("migrate database: %w", err)
	}

	// Create default admin user on first run
	if err := store.EnsureAdminUser(); err != nil {
		return fmt.Errorf("ensure admin user: %w", err)
	}

	log.Printf("database opened at %s", cfg.Database.Path)

	// Initialize ClickHouse storage (if enabled)
	var logBuffer *storage.LogBuffer
	var logStore storage.LogStorage
	interruptDeletions := func() {}
	if cfg.ClickHouse.Enabled {
		buffer, clickHouse, chErr := initClickHouse(cfg)
		if chErr != nil {
			return fmt.Errorf("init clickhouse: %w", chErr)
		}
		logBuffer, logStore, interruptDeletions = buffer, clickHouse, clickHouse.InterruptDeletions
		defer logStore.Close()
		defer logBuffer.Close()
	}

	// Build server config
	serverCfg := &server.Config{
		GRPCAddress: cfg.Server.GRPCAddress,
		Verbose:     cfg.Verbose,
		Agents:      store.Agents(),
	}

	// Pass LogBuffer to server if ClickHouse enabled
	if logBuffer != nil {
		serverCfg.LogBuffer = &logBufferAdapter{logBuffer}
		serverCfg.RetentionDays = cfg.ClickHouse.RetentionDays
	}

	// Configure TLS if enabled
	if cfg.Server.TLS.Enabled {
		serverCfg.TLS = &server.TLSConfig{
			CertFile:     cfg.Server.TLS.CertFile,
			KeyFile:      cfg.Server.TLS.KeyFile,
			ClientCAFile: cfg.Server.TLS.ClientCAFile,
		}
	}

	// Create gRPC server
	srv, err := server.New(serverCfg)
	if err != nil {
		return fmt.Errorf("create server: %w", err)
	}

	// Initialize HTTP API server
	apiServer, err := initAPIServer(cfg, store, logStore)
	if err != nil {
		return fmt.Errorf("init api server: %w", err)
	}

	// Register health checkers
	apiServer.RegisterHealthChecker(health.NewSQLiteChecker(store.DB()))
	if logStore != nil {
		apiServer.RegisterHealthChecker(health.NewClickHouseChecker(logStore))
	}

	// Initialize metrics server (if enabled)
	var metricsServer *metrics.Server
	if cfg.Metrics.Enabled {
		metrics.SetBuildInfo(config.Version, config.Commit, config.BuildTime)
		metricsServer = metrics.NewServer(cfg.Metrics.Address)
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

	// Run servers
	log.Printf("starting blazelog-server %s", config.Version)
	log.Printf("gRPC listening on %s", cfg.Server.GRPCAddress)

	errChan := make(chan error, 3)
	grpcDone := make(chan struct{})
	apiDone := make(chan struct{})

	// Start gRPC server
	go func() {
		defer close(grpcDone)
		if err := srv.Run(ctx); err != nil {
			errChan <- fmt.Errorf("grpc server: %w", err)
		}
	}()

	// Start HTTP API server
	go func() {
		defer close(apiDone)
		if err := apiServer.Run(ctx); err != nil {
			errChan <- fmt.Errorf("api server: %w", err)
		}
	}()

	// Start metrics server (if enabled)
	if metricsServer != nil {
		go func() {
			if err := metricsServer.Start(); err != nil {
				errChan <- fmt.Errorf("metrics server: %w", err)
			}
		}()
	}

	// Wait for shutdown or error
	var runErr error
	select {
	case <-ctx.Done():
	case runErr = <-errChan:
		cancel()
	}

	// Entries come in over gRPC only: once it has ended, the buffer can be
	// flushed. The stores close last, in the deferred calls.
	<-grpcDone
	// The flush waits for a running deletion of logs, which can take far longer than a stop may.
	interruptDeletions()
	if logBuffer != nil {
		if err := logBuffer.Close(); err != nil {
			log.Printf("log buffer close error: %v", err)
		}
	}
	<-apiDone

	if metricsServer != nil {
		shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer shutdownCancel()
		if err := metricsServer.Shutdown(shutdownCtx); err != nil {
			log.Printf("metrics server shutdown error: %v", err)
		}
	}
	log.Printf("server stopped")

	return runErr
}

// initAPIServer initializes the HTTP API server.
func initAPIServer(cfg *Config, store storage.Storage, logStore storage.LogStorage) (*api.Server, error) {
	// Parse durations
	accessTTL, err := time.ParseDuration(cfg.Auth.AccessTokenTTL)
	if err != nil {
		return nil, fmt.Errorf("parse access_token_ttl: %w", err)
	}
	refreshTTL, err := time.ParseDuration(cfg.Auth.RefreshTokenTTL)
	if err != nil {
		return nil, fmt.Errorf("parse refresh_token_ttl: %w", err)
	}
	lockoutDuration, err := time.ParseDuration(cfg.Auth.LockoutDuration)
	if err != nil {
		return nil, fmt.Errorf("parse lockout_duration: %w", err)
	}
	maxQueryRange, err := time.ParseDuration(cfg.API.MaxQueryRange)
	if err != nil {
		return nil, fmt.Errorf("parse api.max_query_range: %w", err)
	}
	queryTimeout, err := time.ParseDuration(cfg.API.QueryTimeout)
	if err != nil {
		return nil, fmt.Errorf("parse api.query_timeout: %w", err)
	}
	streamMaxDuration, err := time.ParseDuration(cfg.API.StreamMaxDuration)
	if err != nil {
		return nil, fmt.Errorf("parse api.stream_max_duration: %w", err)
	}
	streamPollInterval, err := time.ParseDuration(cfg.API.StreamPollInterval)
	if err != nil {
		return nil, fmt.Errorf("parse api.stream_poll_interval: %w", err)
	}
	var logFlushInterval time.Duration
	if cfg.ClickHouse.Enabled {
		logFlushInterval, err = time.ParseDuration(cfg.ClickHouse.FlushInterval)
		if err != nil {
			return nil, fmt.Errorf("parse flush_interval: %w", err)
		}
	}

	apiConfig := &api.Config{
		Address:            cfg.Server.HTTPAddress,
		JWTSecret:          []byte(os.Getenv(cfg.Auth.JWTSecretEnv)),
		CSRFSecret:         os.Getenv(cfg.Auth.CSRFSecretEnv),
		TrustedProxies:     cfg.Auth.TrustedProxies,
		WebUIEnabled:       webUIEnabled(),
		UseSecureCookies:   cfg.secureCookies(),
		HTTPTLSEnabled:     cfg.Server.HTTPTLS.Enabled,
		HTTPTLSCertFile:    cfg.Server.HTTPTLS.CertFile,
		HTTPTLSKeyFile:     cfg.Server.HTTPTLS.KeyFile,
		AccessTokenTTL:     accessTTL,
		RefreshTokenTTL:    refreshTTL,
		RateLimitPerIP:     cfg.Auth.RateLimitPerIP,
		RateLimitPerUser:   cfg.Auth.RateLimitPerUser,
		LockoutThreshold:   cfg.Auth.LockoutThreshold,
		LockoutDuration:    lockoutDuration,
		MaxQueryRange:      maxQueryRange,
		QueryTimeout:       queryTimeout,
		StreamMaxDuration:  streamMaxDuration,
		StreamPollInterval: streamPollInterval,
		LogFlushInterval:   logFlushInterval,
		Verbose:            cfg.Verbose,
	}

	return api.New(apiConfig, store, logStore)
}

const minBufferSize = 15000

// initClickHouse initializes ClickHouse storage and returns a LogBuffer and LogStorage.
func initClickHouse(cfg *Config) (*storage.LogBuffer, *storage.ClickHouseStorage, error) {
	// Parse flush interval
	flushInterval, err := time.ParseDuration(cfg.ClickHouse.FlushInterval)
	if err != nil {
		return nil, nil, fmt.Errorf("parse flush_interval: %w", err)
	}

	// Get password from env if specified
	password := cfg.ClickHouse.Password
	if cfg.ClickHouse.PasswordEnv != "" {
		password = os.Getenv(cfg.ClickHouse.PasswordEnv)
	}

	// Create ClickHouse config
	chConfig := &storage.ClickHouseConfig{
		Addresses:     cfg.ClickHouse.Addresses,
		Database:      cfg.ClickHouse.Database,
		Username:      cfg.ClickHouse.Username,
		Password:      password,
		MaxOpenConns:  cfg.ClickHouse.MaxOpenConns,
		MaxIdleConns:  cfg.ClickHouse.MaxOpenConns,
		DialTimeout:   5 * time.Second,
		Compression:   true,
		RetentionDays: cfg.ClickHouse.RetentionDays,
	}

	// Initialize ClickHouse storage
	logStorage := storage.NewClickHouseStorage(chConfig)
	if err := logStorage.Open(); err != nil {
		return nil, nil, fmt.Errorf("open clickhouse: %w", err)
	}

	if err := logStorage.Migrate(); err != nil {
		logStorage.Close()
		return nil, nil, fmt.Errorf("migrate clickhouse: %w", err)
	}

	log.Printf("clickhouse initialized at %v (database: %s)", cfg.ClickHouse.Addresses, cfg.ClickHouse.Database)

	// An agent sends up to 15,000 entries ahead; with less room it is refused all the time.
	maxBufferSize := cfg.ClickHouse.MaxBufferSize
	if maxBufferSize < minBufferSize {
		log.Printf("warning: clickhouse max_buffer_size %d is too small, using %d", maxBufferSize, minBufferSize)
		maxBufferSize = minBufferSize
	}

	// Create LogBuffer
	bufferConfig := &storage.LogBufferConfig{
		BatchSize:     cfg.ClickHouse.BatchSize,
		FlushInterval: flushInterval,
		MaxSize:       maxBufferSize,
	}
	logBuffer := storage.NewLogBuffer(logStorage.Logs(), bufferConfig)

	return logBuffer, logStorage, nil
}

// logBufferAdapter adapts storage.LogBuffer to server.LogBuffer interface.
type logBufferAdapter struct {
	buffer *storage.LogBuffer
}

func (a *logBufferAdapter) AddBatch(entries []*server.LogRecord) <-chan error {
	// Convert server.LogRecord to storage.LogRecord
	records := make([]*storage.LogRecord, len(entries))
	for i, e := range entries {
		records[i] = &storage.LogRecord{
			ID:         e.ID,
			ProjectID:  e.ProjectID,
			Timestamp:  e.Timestamp,
			Level:      e.Level,
			Message:    e.Message,
			Source:     e.Source,
			Type:       e.Type,
			Raw:        e.Raw,
			AgentID:    e.AgentID,
			FilePath:   e.FilePath,
			LineNumber: e.LineNumber,
			Fields:     e.Fields,
			Labels:     e.Labels,
			HTTPStatus: e.HTTPStatus,
			HTTPMethod: e.HTTPMethod,
			URI:        e.URI,
		}
	}
	return a.buffer.AddBatch(records)
}

func (a *logBufferAdapter) Close() error {
	return a.buffer.Close()
}
