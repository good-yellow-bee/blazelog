package server

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"time"

	blazelogv1 "github.com/good-yellow-bee/blazelog/internal/proto/blazelog/v1"
	"github.com/good-yellow-bee/blazelog/internal/security"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/keepalive"
)

// shutdownTimeout is how long running calls may take to end at shutdown.
const shutdownTimeout = 3 * time.Second

// Config holds server configuration.
type Config struct {
	GRPCAddress string
	Verbose     bool
	TLS         *TLSConfig // nil = insecure mode
	LogBuffer   LogBuffer  // nil = no ClickHouse storage
	Agents      AgentStore // the agents that may connect

	// RetentionDays is the age at which logs are deleted, required with a LogBuffer.
	RetentionDays int
}

// LogBuffer interface for log buffering (implemented by storage.LogBuffer).
type LogBuffer interface {
	// AddBatch takes entries for storing; the channel gets the one result.
	AddBatch(entries []*LogRecord) <-chan error
	Close() error
}

// LogRecord represents a log entry for storage.
type LogRecord struct {
	ID         string
	ProjectID  string
	Timestamp  time.Time
	Level      string
	Message    string
	Source     string
	Type       string
	Raw        string
	AgentID    string
	FilePath   string
	LineNumber int64
	Fields     map[string]interface{}
	Labels     map[string]string
	HTTPStatus int
	HTTPMethod string
	URI        string
}

// TLSConfig holds TLS configuration for the server.
type TLSConfig struct {
	CertFile     string
	KeyFile      string
	ClientCAFile string // empty: agents need no certificate, only their key
}

// Server is the BlazeLog gRPC server.
type Server struct {
	config     *Config
	grpcServer *grpc.Server
	handler    *Handler
	processor  *Processor
}

// New creates a new BlazeLog server.
func New(cfg *Config) (*Server, error) {
	if cfg.Agents == nil {
		return nil, errors.New("an agent store is required")
	}
	if cfg.LogBuffer != nil && cfg.RetentionDays < 1 {
		return nil, errors.New("the retention of the log storage is required")
	}

	// Message size limits to prevent DoS via memory exhaustion
	const (
		maxRecvMsgSize      = 4 * 1024 * 1024 // 4MB
		maxSendMsgSize      = 4 * 1024 * 1024 // 4MB
		maxConcurrentStream = 100
	)

	opts := []grpc.ServerOption{
		grpc.MaxRecvMsgSize(maxRecvMsgSize),
		grpc.MaxSendMsgSize(maxSendMsgSize),
		grpc.MaxConcurrentStreams(maxConcurrentStream),
		grpc.KeepaliveParams(keepalive.ServerParameters{
			MaxConnectionIdle: 15 * time.Minute,
			Time:              5 * time.Minute,
			Timeout:           1 * time.Minute,
		}),
	}

	// Configure TLS if enabled
	if cfg.TLS != nil {
		tlsCfg := &security.ServerTLSConfig{
			CertFile:     cfg.TLS.CertFile,
			KeyFile:      cfg.TLS.KeyFile,
			ClientCAFile: cfg.TLS.ClientCAFile,
		}
		creds, err := security.LoadServerTLS(tlsCfg)
		if err != nil {
			return nil, fmt.Errorf("load server TLS: %w", err)
		}
		opts = append(opts, grpc.Creds(creds))
		if cfg.TLS.ClientCAFile != "" {
			log.Printf("TLS enabled for gRPC server, agents need a certificate and a key")
		} else {
			log.Printf("TLS enabled for gRPC server, agents need a key")
		}
	} else {
		opts = append(opts, grpc.Creds(insecure.NewCredentials()))
		log.Printf("WARNING: gRPC server running in insecure mode (no TLS)")
	}

	if cfg.LogBuffer == nil {
		log.Printf("WARNING: %s", storageOffNote)
	}

	processor := NewProcessor(cfg.Verbose, cfg.LogBuffer, cfg.RetentionDays)
	handler := NewHandler(processor, cfg.Agents, cfg.Verbose)
	grpcServer := grpc.NewServer(opts...)
	blazelogv1.RegisterLogServiceServer(grpcServer, handler)

	return &Server{
		config:     cfg,
		grpcServer: grpcServer,
		handler:    handler,
		processor:  processor,
	}, nil
}

// Run starts the server and blocks until context is canceled.
func (s *Server) Run(ctx context.Context) error {
	var lc net.ListenConfig
	listener, err := lc.Listen(ctx, "tcp", s.config.GRPCAddress)
	if err != nil {
		return fmt.Errorf("listen on %s: %w", s.config.GRPCAddress, err)
	}

	log.Printf("gRPC server listening on %s", s.config.GRPCAddress)

	// Handle shutdown
	go func() {
		<-ctx.Done()
		log.Printf("shutting down gRPC server...")
		s.Shutdown()
	}()

	// After Shutdown, Serve returns only when every stream has ended.
	if err := s.grpcServer.Serve(listener); err != nil {
		return fmt.Errorf("serve: %w", err)
	}

	return nil
}

// Shutdown ends the open streams and stops the server, by force after shutdownTimeout.
func (s *Server) Shutdown() {
	s.handler.Stop()
	force := time.AfterFunc(shutdownTimeout, s.grpcServer.Stop)
	defer force.Stop()
	s.grpcServer.GracefulStop()
}

// Stats returns current server statistics.
func (s *Server) Stats() (batches, entries uint64, streams int32, agents int) {
	batches, entries, streams = s.handler.Stats()
	agents = s.handler.AgentCount()
	return
}
