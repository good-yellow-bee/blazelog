package api

import (
	"bufio"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/good-yellow-bee/blazelog/internal/features"
)

func TestSwitchedOffFunctionsAnswerNotAvailable(t *testing.T) {
	f := newAccessFixture(t)
	features.Alerts, features.SSHConnections = false, false
	router := f.srv.setupRouter()

	for _, prefix := range []string{"/api/v1/alerts", "/api/v1/connections"} {
		for _, route := range []struct{ method, path string }{
			{http.MethodGet, ""},
			{http.MethodPost, ""},
			{http.MethodGet, "/some-id"},
			{http.MethodPut, "/some-id"},
			{http.MethodDelete, "/some-id"},
			{http.MethodPost, "/some-id/test"},
		} {
			t.Run(route.method+" "+prefix+route.path, func(t *testing.T) {
				req := httptest.NewRequestWithContext(t.Context(), route.method, prefix+route.path, strings.NewReader("{}"))
				rec := httptest.NewRecorder()
				router.ServeHTTP(rec, req)
				if rec.Code != http.StatusUnauthorized {
					t.Errorf("without an account: status = %d, want %d", rec.Code, http.StatusUnauthorized)
				}

				req = httptest.NewRequestWithContext(t.Context(), route.method, prefix+route.path, strings.NewReader("{}"))
				req.Header.Set("Authorization", "Bearer "+f.tokens["admin"])
				rec = httptest.NewRecorder()
				router.ServeHTTP(rec, req)
				if rec.Code != http.StatusNotImplemented {
					t.Fatalf("status = %d, want %d", rec.Code, http.StatusNotImplemented)
				}
				var body Response
				if err := json.NewDecoder(rec.Body).Decode(&body); err != nil {
					t.Fatalf("decode: %v", err)
				}
				if body.Error == nil || body.Error.Code != ErrCodeNotAvailable {
					t.Errorf("error = %+v, want code %s", body.Error, ErrCodeNotAvailable)
				}
			})
		}
	}
}

func TestLogStreamPassesMiddleware(t *testing.T) {
	f := newAccessFixture(t)
	ts := httptest.NewServer(f.srv.setupRouter())
	defer ts.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	start := time.Now().Add(-24 * time.Hour).UTC().Format(time.RFC3339)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, ts.URL+"/api/v1/logs/stream?start="+start, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+f.tokens["admin"])
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("stream: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want %d", resp.StatusCode, http.StatusOK)
	}
	line, err := bufio.NewReader(resp.Body).ReadString('\n')
	if err != nil {
		t.Fatalf("read first event: %v", err)
	}
	if !strings.HasPrefix(line, "event:") && !strings.HasPrefix(line, "data:") {
		t.Errorf("first line = %q, want an event", line)
	}
}
