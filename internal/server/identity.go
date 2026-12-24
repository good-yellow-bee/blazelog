package server

import (
	"context"
	"errors"
	"log"
	"strings"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/peer"
	"google.golang.org/grpc/status"

	"github.com/good-yellow-bee/blazelog/internal/metrics"
	"github.com/good-yellow-bee/blazelog/internal/models"
	blazelogv1 "github.com/good-yellow-bee/blazelog/internal/proto/blazelog/v1"
)

// AgentStore finds registered agents.
type AgentStore interface {
	// GetByKeyHash returns the agent with the key, or nil.
	GetByKeyHash(ctx context.Context, keyHash string) (*models.Agent, error)
}

var errAgentsUnavailable = errors.New("the server cannot check the agent's key now")

// authenticate returns the agent whose key came with the call. The agent is read
// from the database each time, so every change to it works at once.
func (h *Handler) authenticate(ctx context.Context) (*models.Agent, error) {
	md, _ := metadata.FromIncomingContext(ctx)
	var key string
	if values := md.Get("authorization"); len(values) > 0 {
		key = strings.TrimPrefix(values[0], "Bearer ")
	}
	if key == "" {
		return nil, h.refuse(ctx, "the agent sent no key: create one on the server with \"blazelog agent create\"")
	}
	agent, err := h.registry.GetByKeyHash(ctx, models.HashAgentKey(key))
	if err != nil {
		log.Printf("cannot check the key of an agent: %v", err)
		return nil, status.Error(codes.Unavailable, errAgentsUnavailable.Error())
	}
	if agent == nil {
		return nil, h.refuse(ctx, "unknown agent key: the agent was removed, its key was renewed, or the key is wrong")
	}
	return agent, nil
}

// refuse logs why a call is refused, not more often than refusalLog allows.
func (h *Handler) refuse(ctx context.Context, reason string) error {
	metrics.GRPCKeyRefusals.Inc()
	if h.refusalLog.Allow() {
		from := "unknown address"
		if p, ok := peer.FromContext(ctx); ok {
			from = p.Addr.String()
		}
		log.Printf("refused an agent from %s: %s", from, reason)
	}
	return status.Error(codes.Unauthenticated, reason)
}

// admit puts the agent's own ID and project on a batch, whatever the batch says.
// An Unauthenticated error ends the stream; after any other the agent keeps the
// batch and sends it again.
func (h *Handler) admit(ctx context.Context, batch *blazelogv1.LogBatch) error {
	agent, err := h.authenticate(ctx)
	if status.Code(err) == codes.Unauthenticated {
		return err
	}
	if err != nil {
		return errAgentsUnavailable
	}
	projectID, err := agent.ResolveProject(batch.ProjectId)
	if err != nil {
		metrics.GRPCProjectRefusals.Inc()
		return err
	}
	batch.AgentId, batch.ProjectId = agent.ID, projectID
	return nil
}
