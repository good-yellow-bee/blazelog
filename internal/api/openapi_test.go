package api

import (
	"net/http"
	"os"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/good-yellow-bee/blazelog/internal/features"
	"gopkg.in/yaml.v3"
)

func TestOpenAPIMatchesRouter(t *testing.T) {
	data, err := os.ReadFile("../../docs/api/openapi.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var spec struct {
		Paths map[string]map[string]any `yaml:"paths"`
	}
	if err := yaml.Unmarshal(data, &spec); err != nil {
		t.Fatal(err)
	}
	documented := map[string]bool{}
	for path, methods := range spec.Paths {
		for method := range methods {
			documented[strings.ToUpper(method)+" "+path] = true
		}
	}

	// Switched off routes are left out of the spec. Read before the fixture turns every function on.
	switchedOff := map[string]bool{"/api/v1/alerts": !features.Alerts, "/api/v1/connections": !features.SSHConnections}

	err = chi.Walk(newAccessFixture(t).srv.setupRouter(), func(method, route string, _ http.Handler, _ ...func(http.Handler) http.Handler) error {
		for prefix, off := range switchedOff {
			if off && strings.HasPrefix(route, prefix+"/") {
				return nil
			}
		}
		key := method + " " + strings.TrimSuffix(route, "/")
		if !documented[key] {
			t.Errorf("%s is not in openapi.yaml", key)
		}
		delete(documented, key)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for key := range documented {
		t.Errorf("%s is in openapi.yaml but not in the router", key)
	}
}
