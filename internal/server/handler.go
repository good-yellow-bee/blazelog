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
	lastActive atomic.Value // stores time.Time
	problems   atomic.Value // stores string, the last ones logged
}

// Handler implements the LogServiceServer gRPC interface.
type Handler struct {
	blazelogv1.UnimplementedLogServiceServer

	processor *Processor
	registry  AgentStore
	agents    sync.Map // agent_id -> *agentEntry
	verbose   bool

	// Metrics
	totalBatches  uint64
	totalEntries  uint64
	activeStreams int32

	// Rate limiters
	registerLimiter *rate.Limiter // 10/sec with burst of 50
	refusalLog      *rate.Limiter // log lines about refused agents

	// Cleanup
	agentTTL time.Duration
	stopCh   chan struct{}
	stopOnce sync.Once
}

// NewHandler creates a new gRPC handler.
func NewHandler(processor *Processor, registry AgentStore, verbose bool) *Handler {
	h := &Handler{
		processor:       processor,
		registry:        registry,
		verbose:         verbose,
		registerLimiter: rate.NewLimiter(10, 50), // 10/sec with burst of 50
		refusalLog:      rate.NewLimiter(1, 10),
		agentTTL:        30 * time.Minute, // Agents inactive for 30 min are removed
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
			// An agent that registered again meanwhile has a new entry and stays.
			if h.agents.CompareAndDelete(key, value) {
				metrics.GRPCAgentsRegistered.Dec()
				removed++
			}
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
	identity, err := h.authenticate(ctx)
	if err != nil {
		return nil, err
	}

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

	// A new entry: the problems of the agent are logged again after it registers.
	entry := &agentEntry{}
	entry.lastActive.Store(time.Now())
	if _, known := h.agents.Swap(identity.ID, entry); !known {
		metrics.GRPCAgentsRegistered.Inc()
	}

	log.Printf("agent registered: id=%s name=%s hostname=%s projects=%d sources=%d",
		identity.ID, identity.Name, agent.Hostname, len(identity.ProjectIDs), len(agent.Sources))

	var refused []string
	for _, src := range agent.Sources {
		if _, err := identity.ResolveProject(src.ProjectId); err != nil {
			refusal := fmt.Sprintf("source %q is refused: %v", src.Name, err)
			refused = append(refused, refusal)
			log.Printf("agent %s: %s", identity.Name, refusal)
		}
	}

	return &blazelogv1.RegisterResponse{
		Success: true,
		AgentId: identity.ID,
		Config: &blazelogv1.StreamConfig{
			MaxBatchSize:       100,
			FlushIntervalMs:    1000,
			CompressionEnabled: false,
		},
		RefusedSources: refused,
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
// Each batch is checked against the agent's current key and projects.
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

	if _, err := h.authenticate(stream.Context()); err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(stream.Context())
	lastRefusal := ""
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

	type recvEvent struct {
		batch *blazelogv1.LogBatch
		err   error
	}
	recvCh := make(chan recvEvent, 1)

	// Receive goroutine - blocks on stream.Recv() which unblocks when:
	// 1. Client sends data (normal flow)
	// 2. Client closes stream (returns io.EOF)
	// 3. Server returns from StreamLogs (gRPC framework cancels stream context)
	// Batches and the terminal error travel on the same channel so EOF cannot
	// overtake the last received batch.
	go func() {
		for {
			batch, err := stream.Recv()
			ev := recvEvent{batch: batch, err: err}
			select {
			case recvCh <- ev:
			case <-ctx.Done():
				return
			}
			if err != nil {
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

		case ev := <-recvCh:
			if ev.err != nil {
				if errors.Is(ev.err, io.EOF) {
					if h.verbose {
						log.Printf("stream closed by client")
					}
					close(received)
					select {
					case <-acksDone:
						select {
						case err := <-ackErr:
							return err
						default:
							return nil
						}
					case <-idleTimer.C:
						return status.Error(codes.DeadlineExceeded, "stream idle timeout")
					case <-h.stopCh:
						return errShuttingDown
					case <-ctx.Done():
						return ctx.Err()
					}
				}
				return ev.err
			}

			batch := ev.batch
			// Reset idle timer
			if !idleTimer.Stop() {
				select {
				case <-idleTimer.C:
				default:
				}
			}
			idleTimer.Reset(streamIdleTimeout)

			err := h.admit(ctx, batch)
			if status.Code(err) == codes.Unauthenticated {
				return err
			}
			next := receivedBatch{sequence: batch.Sequence, entries: len(batch.Entries)}
			switch {
			case err != nil:
				next.result = failed(err)
				if err.Error() != lastRefusal {
					lastRefusal = err.Error()
					log.Printf("refused entries, the agent keeps them: %s", lastRefusal)
				}
			case len(batch.Entries) > maxBatchSize:
				next.result = failed(fmt.Errorf("batch size %d exceeds maximum %d", len(batch.Entries), maxBatchSize))
				next.refused = true
				log.Printf("refused a batch from agent %s: %d entries, maximum %d", batch.AgentId, len(batch.Entries), maxBatchSize)
			default:
				lastRefusal = ""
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

// failed is the result of a batch that was not handed on for storing.
func failed(err error) <-chan error {
	result := make(chan error, 1)
	result <- err
	return result
}

// sendResults answers the received batches in order, as their results come in.
func (h *Handler) sendResults(ctx context.Context, stream grpc.BidiStreamingServer[blazelogv1.LogBatch, blazelogv1.StreamResponse], received <-chan receivedBatch) error {
	for {
		var (
			batch receivedBatch
			ok    bool
		)
		select {
		case <-ctx.Done():
			return nil
		case batch, ok = <-received:
			if !ok {
				return nil
			}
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
	identity, err := h.authenticate(ctx)
	if err != nil {
		return nil, err
	}

	// A quiet agent does not register again after a server restart.
	fresh := &agentEntry{}
	fresh.lastActive.Store(time.Now())
	entry, known := h.agents.LoadOrStore(identity.ID, fresh)
	if !known {
		metrics.GRPCAgentsRegistered.Inc()
	}
	e := entry.(*agentEntry)
	e.lastActive.Store(time.Now())
	problems := truncateString(strings.Join(req.GetStatus().GetErrors(), "; "), maxProblemsLen)
	if old := e.problems.Swap(problems); problems != "" && problems != old {
		log.Printf("agent %q reports: %q", identity.Name, problems)
	}

	if h.verbose {
		reqStatus := req.Status
		if reqStatus != nil {
			log.Printf("heartbeat from %s: processed=%d buffer=%d sources=%d",
				identity.Name, reqStatus.EntriesProcessed, reqStatus.BufferSize, reqStatus.ActiveSources)
		} else {
			log.Printf("heartbeat from %s", identity.Name)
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
