package server

import (
	"context"
	"testing"
	"time"

	dto "github.com/prometheus/client_model/go"
	"google.golang.org/grpc/metadata"

	"github.com/good-yellow-bee/blazelog/internal/metrics"
	"github.com/good-yellow-bee/blazelog/internal/models"
	blazelogv1 "github.com/good-yellow-bee/blazelog/internal/proto/blazelog/v1"
)

func TestRegisteredAgentsGauge(t *testing.T) {
	agents := &fakeAgents{agents: map[string]models.Agent{testKey: {ID: "gauge-agent", Name: "gauge"}}}
	h := NewHandler(NewProcessor(false, nil), agents, false)
	defer h.Stop()
	gauge := func() float64 {
		var m dto.Metric
		if err := metrics.GRPCAgentsRegistered.Write(&m); err != nil {
			t.Fatal(err)
		}
		return m.GetGauge().GetValue()
	}
	before := gauge()
	registered := func() float64 { return gauge() - before }

	ctx := metadata.NewIncomingContext(context.Background(), metadata.Pairs("authorization", "Bearer "+testKey))
	req := &blazelogv1.RegisterRequest{Agent: &blazelogv1.AgentInfo{Name: "gauge"}}
	for range 2 {
		if _, err := h.Register(ctx, req); err != nil {
			t.Fatal(err)
		}
	}
	if got := registered(); got != 1 {
		t.Errorf("after two registrations of one agent: %v, want 1", got)
	}

	h.agentTTL = -time.Second
	h.cleanupInactiveAgents()
	if got := registered(); got != 0 {
		t.Errorf("after the agent is dropped: %v, want 0", got)
	}
}
