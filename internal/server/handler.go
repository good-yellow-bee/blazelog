package server

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/good-yellow-bee/blazelog/internal/metrics"
	blazelogv1 "github.com/good-yellow-bee/blazelog/internal/proto/blazelog/v1"
	"github.com/google/uuid"
	"golang.org/x/time/rate"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// Validation limits for AgentInfo fields.
const (
	maxAgentHostnameLen = 255
	maxAgentNameLen     = 128
	maxAgentVersionLen  = 64
)

// agentEntry tracks an agent with its last activity time.
type agentEntry struct {
	info       *blazelogv1.AgentInfo
	lastActive atomic.Value // stores time.Time
	problems   atomic.Value // stores string, the last ones logged
}

// Handler implements the LogServiceServer gRPC interface.
type Handler struct {
	blazelogv1.UnimplementedLogServiceServer

	processor *Processor
	agents    sync.Map // agent_id -> *agentEntry
	verbose   bool

	// Metrics
	totalBatches  uint64
	totalEntries  uint64
	activeStreams int32

	// Rate limiters
	registerLimiter *rate.Limiter // 10/sec with burst of 50

	// Cleanup
	agentTTL time.Duration
	stopCh   chan struct{}
	stopOnce sync.Once
}

// NewHandler creates a new gRPC handler.
func NewHandler(processor *Processor, verbose bool) *Handler {
	h := &Handler{
		processor:       processor,
		verbose:         verbose,
		registerLimiter: rate.NewLimiter(10, 50), // 10/sec with burst of 50
		agentTTL:        30 * time.Minute,        // Agents inactive for 30 min are removed
		stopCh:          make(chan struct{}),
	}
	go h.cleanupLoop()
	return h
}

// cleanupLoop periodically removes inactive agents.
func (h *Handler) cleanupLoop() {
	ticker := time.NewTicker(5 * time.Minute)
	defer ticker.Stop()

	for {
		select {
		case <-ticker.C:
			h.cleanupInactiveAgents()
		case <-h.stopCh:
			return
		}
	}
}

// cleanupInactiveAgents removes agents that haven't been active recently.
func (h *Handler) cleanupInactiveAgents() {
	cutoff := time.Now().Add(-h.agentTTL)
	removed := 0

	h.agents.Range(func(key, value any) bool {
		entry := value.(*agentEntry)
		lastActive := entry.lastActive.Load().(time.Time)
		if lastActive.Before(cutoff) {
			h.agents.Delete(key)
			removed++
		}
		return true
	})

	if removed > 0 && h.verbose {
		log.Printf("cleaned up %d inactive agents", removed)
	}
}

// Stop ends the open streams and the handler's background goroutines.
func (h *Handler) Stop() {
	h.stopOnce.Do(func() {
		close(h.stopCh)
	})
}

// Register handles agent registration.
func (h *Handler) Register(ctx context.Context, req *blazelogv1.RegisterRequest) (*blazelogv1.RegisterResponse, error) {
	// Rate limit registration requests
	if !h.registerLimiter.Allow() {
		return &blazelogv1.RegisterResponse{
			Success:      false,
			ErrorMessage: "registration rate limit exceeded",
		}, nil
	}

	agent := req.Agent
	if agent == nil {
		return &blazelogv1.RegisterResponse{
			Success:      false,
			ErrorMessage: "agent info is required",
		}, nil
	}

	// Validate AgentInfo fields
	if len(agent.Hostname) > maxAgentHostnameLen {
		return &blazelogv1.RegisterResponse{
			Success:      false,
			ErrorMessage: "hostname exceeds maximum length",
		}, nil
	}
	if len(agent.Name) > maxAgentNameLen {
		return &blazelogv1.RegisterResponse{
			Success:      false,
			ErrorMessage: "name exceeds maximum length",
		}, nil
	}
	if len(agent.Version) > maxAgentVersionLen {
		return &blazelogv1.RegisterResponse{
			Success:      false,
			ErrorMessage: "version exceeds maximum length",
		}, nil
	}

	// Generate agent ID if not provided
	agentID := agent.AgentId
	if agentID == "" {
		agentID = uuid.New().String()
	}

	// Store agent info with activity timestamp
	entry := &agentEntry{info: agent}
	entry.lastActive.Store(time.Now())
	h.agents.Store(agentID, entry)
	metrics.GRPCAgentsRegistered.Inc()

	projectID := agent.ProjectId
	if projectID != "" {
		log.Printf("agent registered: id=%s name=%s hostname=%s project=%s sources=%d",
			agentID, agent.Name, agent.Hostname, projectID, len(agent.Sources))
	} else {
		log.Printf("agent registered: id=%s name=%s hostname=%s sources=%d (no project)",
			agentID, agent.Name, agent.Hostname, len(agent.Sources))
	}

	return &blazelogv1.RegisterResponse{
		Success: true,
		AgentId: agentID,
		Config: &blazelogv1.StreamConfig{
			MaxBatchSize:       100,
			FlushIntervalMs:    1000,
			CompressionEnabled: false,
		},
	}, nil
}

const (
	maxBatchSize      = 100
	streamIdleTimeout = 5 * time.Minute
	maxProblemsLen    = 2000

	// maxUnackedBatches is how many batches of a stream may wait for their
	// result; more are not read until the first ones have it.
	maxUnackedBatches = 1000
)

// errShuttingDown ends a stream when the handler stops.
var errShuttingDown = status.Error(codes.Unavailable, "server is shutting down")

// receivedBatch is a batch waiting for its result.
type receivedBatch struct {
	sequence uint64
	entries  int
	result   <-chan error
	refused  bool // the result is final, sending the batch again does not help
}

// StreamLogs handles bidirectional log streaming from agents.
//
// Every batch gets a response with its sequence number, in the order received:
// without an error once its entries are stored, with one if they are not. The
// server keeps no state per agent. An agent sends again what was not
// acknowledged, and the entry IDs keep a repeated entry from being stored twice.
func (h *Handler) StreamLogs(stream grpc.BidiStreamingServer[blazelogv1.LogBatch, blazelogv1.StreamResponse]) error {
	atomic.AddInt32(&h.activeStreams, 1)
	metrics.GRPCStreamsActive.Inc()
	defer func() {
		atomic.AddInt32(&h.activeStreams, -1)
		metrics.GRPCStreamsActive.Dec()
	}()

	if h.verbose {
		log.Printf("stream started, active streams: %d", atomic.LoadInt32(&h.activeStreams))
	}

	ctx, cancel := context.WithCancel(stream.Context())
	received := make(chan receivedBatch, maxUnackedBatches)
	ackErr := make(chan error, 1)
	acksDone := make(chan struct{})
	go func() {
		defer close(acksDone)
		if err := h.sendResults(ctx, stream, received); err != nil {
			ackErr <- err
		}
	}()
	// The stream must not be used after this function returns.
	defer func() {
		cancel()
		<-acksDone
	}()

	// Idle timeout timer
	idleTimer := time.NewTimer(streamIdleTimeout)
	defer idleTimer.Stop()

	recvCh := make(chan *blazelogv1.LogBatch, 1)
	errCh := make(chan error, 1)

	// Receive goroutine - blocks on stream.Recv() which unblocks when:
	// 1. Client sends data (normal flow)
	// 2. Client closes stream (returns io.EOF)
	// 3. Server returns from StreamLogs (gRPC framework cancels stream context)
	// On idle timeout, returning from this function triggers gRPC cleanup
	// which cancels the stream context and unblocks stream.Recv().
	go func() {
		for {
			batch, err := stream.Recv()
			if err != nil {
				errCh <- err
				return
			}
			select {
			case recvCh <- batch:
			case <-ctx.Done():
				return
			}
		}
	}()

	for {
		select {
		case <-idleTimer.C:
			return status.Error(codes.DeadlineExceeded, "stream idle timeout")

		case <-h.stopCh:
			return errShuttingDown

		case err := <-ackErr:
			return err

		case err := <-errCh:
			if errors.Is(err, io.EOF) {
				if h.verbose {
					log.Printf("stream closed by client")
				}
				return nil
			}
			return err

		case batch := <-recvCh:
			// Reset idle timer
			if !idleTimer.Stop() {
				select {
				case <-idleTimer.C:
				default:
				}
			}
			idleTimer.Reset(streamIdleTimeout)

			next := receivedBatch{sequence: batch.Sequence, entries: len(batch.Entries)}
			if len(batch.Entries) > maxBatchSize {
				refusal := make(chan error, 1)
				refusal <- fmt.Errorf("batch size %d exceeds maximum %d", len(batch.Entries), maxBatchSize)
				next.result, next.refused = refusal, true
				log.Printf("refused a batch from agent %s: %d entries, maximum %d", batch.AgentId, len(batch.Entries), maxBatchSize)
			} else {
				next.result = h.processor.ProcessBatch(batch)
			}

			select {
			case received <- next:
			case err := <-ackErr:
				return err
			case <-ctx.Done():
				return ctx.Err()
			case <-h.stopCh:
				return errShuttingDown
			}
		}
	}
}

// sendResults answers the received batches in order, as their results come in.
func (h *Handler) sendResults(ctx context.Context, stream grpc.BidiStreamingServer[blazelogv1.LogBatch, blazelogv1.StreamResponse], received <-chan receivedBatch) error {
	for {
		var batch receivedBatch
		select {
		case <-ctx.Done():
			return nil
		case batch = <-received:
		}

		var err error
		select {
		case <-ctx.Done():
			return nil
		case err = <-batch.result:
		}

		resp := &blazelogv1.StreamResponse{AckedSequence: batch.sequence}
		if err != nil {
			metrics.GRPCBatchProcessErrors.Inc()
			resp.Error = err.Error()
			resp.Retry = !batch.refused
		} else {
			atomic.AddUint64(&h.totalBatches, 1)
			atomic.AddUint64(&h.totalEntries, uint64(batch.entries))
			metrics.GRPCBatchesTotal.Inc()
			metrics.GRPCEntriesTotal.Add(float64(batch.entries))
		}
		if err := stream.Send(resp); err != nil {
			return err
		}
	}
}

// Heartbeat handles agent heartbeat messages.
func (h *Handler) Heartbeat(ctx context.Context, req *blazelogv1.HeartbeatRequest) (*blazelogv1.HeartbeatResponse, error) {
	// Update agent's last active time
	if req.AgentId != "" {
		if entry, ok := h.agents.Load(req.AgentId); ok {
			e := entry.(*agentEntry)
			e.lastActive.Store(time.Now())
			problems := truncateString(strings.Join(req.GetStatus().GetErrors(), "; "), maxProblemsLen)
			if old := e.problems.Swap(problems); problems != "" && problems != old {
				log.Printf("agent %q reports: %q", req.AgentId, problems)
			}
		}
	}

	if h.verbose {
		reqStatus := req.Status
		if reqStatus != nil {
			log.Printf("heartbeat from %s: processed=%d buffer=%d sources=%d",
				req.AgentId, reqStatus.EntriesProcessed, reqStatus.BufferSize, reqStatus.ActiveSources)
		} else {
			log.Printf("heartbeat from %s", req.AgentId)
		}
	}

	return &blazelogv1.HeartbeatResponse{
		Acknowledged: true,
	}, nil
}

// Stats returns current handler statistics.
func (h *Handler) Stats() (batches, entries uint64, streams int32) {
	return atomic.LoadUint64(&h.totalBatches),
		atomic.LoadUint64(&h.totalEntries),
		atomic.LoadInt32(&h.activeStreams)
}

// AgentCount returns the number of registered agents.
func (h *Handler) AgentCount() int {
	count := 0
	h.agents.Range(func(_, _ interface{}) bool {
		count++
		return true
	})
	return count
}
