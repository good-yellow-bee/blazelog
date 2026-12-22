package web

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/good-yellow-bee/blazelog/internal/features"
)

func TestSwitchedOffPagesSayNotAvailable(t *testing.T) {
	f := newWebAccessFixture(t)
	features.Alerts, features.SSHConnections = false, false
	f.router = f.server.Routes()

	for _, path := range []string{"/settings/alerts", "/settings/connections"} {
		rec := f.get(path, "admin")
		if rec.Code != http.StatusNotFound || !strings.Contains(rec.Body.String(), "not available in this version") {
			t.Errorf("GET %s = %d, want %d with a sentence", path, rec.Code, http.StatusNotFound)
		}
	}

	for _, path := range []string{"/dashboard", "/settings/users"} {
		body := f.get(path, "admin").Body.String()
		for _, hidden := range []string{"/settings/alerts", "/settings/connections", "Active Alerts"} {
			if strings.Contains(body, hidden) {
				t.Errorf("GET %s still shows %q", path, hidden)
			}
		}
	}
}

func TestForbiddenPageHasAMessage(t *testing.T) {
	f := newWebAccessFixture(t)
	rec := f.get("/settings/users", "viewer-a")
	if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "not allowed to open this page") {
		t.Errorf("status = %d, want %d with a sentence", rec.Code, http.StatusForbidden)
	}
}

func TestExpiredFormHasAMessage(t *testing.T) {
	f := newWebAccessFixture(t)
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/login", strings.NewReader("username=a&password=b"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	f.router.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "The form has expired") {
		t.Errorf("status = %d, want %d with a sentence", rec.Code, http.StatusForbidden)
	}
}
