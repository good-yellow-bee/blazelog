package middleware

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/good-yellow-bee/blazelog/internal/metrics"
	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"
)

func TestPrometheusMiddleware_BoundedLabels(t *testing.T) {
	r := chi.NewRouter()
	r.Use(PrometheusMiddleware)
	r.Get("/known/{id}", func(w http.ResponseWriter, _ *http.Request) {})
	r.Route("/mount", func(r chi.Router) { r.Get("/", func(http.ResponseWriter, *http.Request) {}) })

	tests := []struct {
		name, method, target, wantMethod, wantPath, wantStatus string
	}{
		{"known route", "GET", "/known/7", "GET", "/known/{id}", "200"},
		{"unknown path", "GET", "/someone@example.com", "GET", "unmatched", "404"},
		{"unknown under mount", "GET", "/mount/someone@example.com", "GET", "/mount/*", "404"},
		{"unknown method", "FOO1", "/known/7", "other", "unmatched", "405"},
		{"invalid UTF-8", "GET", "/%ff", "GET", "unmatched", "404"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			counter := metrics.HTTPRequestsTotal.WithLabelValues(tt.wantMethod, tt.wantPath, tt.wantStatus)
			before := counterValue(t, counter)

			r.ServeHTTP(httptest.NewRecorder(), httptest.NewRequestWithContext(context.Background(), tt.method, tt.target, nil))

			if got := counterValue(t, counter) - before; got != 1 {
				t.Errorf("%s %s %s counted %v times, want 1", tt.wantMethod, tt.wantPath, tt.wantStatus, got)
			}
		})
	}
}

func counterValue(t *testing.T, c prometheus.Counter) float64 {
	t.Helper()
	var m dto.Metric
	if err := c.Write(&m); err != nil {
		t.Fatal(err)
	}
	return m.GetCounter().GetValue()
}
