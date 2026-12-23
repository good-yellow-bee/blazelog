package web

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// The redirect that drops a trailing slash stays on this server.
func TestTrailingSlashRedirectStaysLocal(t *testing.T) {
	routes := (&Server{}).Routes()
	for target, want := range map[string]string{
		"/logs/":             "/logs",
		"/logs/?q=a":         "/logs?q=a",
		"//other.example/":   "/other.example",
		"/%5Cother.example/": "/%5Cother.example",
		`/\other.example/`:   "/%5Cother.example",
		"///":                "/",
		"/a%3Fb/":            "/a%3Fb",
		"/logs%2F":           "", // no redirect to itself
	} {
		request := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "http://blazelog.test/", nil)
		parsed, err := request.URL.Parse("http://blazelog.test" + target)
		if err != nil {
			t.Fatal(err)
		}
		request.URL = parsed
		response := httptest.NewRecorder()
		routes.ServeHTTP(response, request)
		if got := response.Header().Get("Location"); got != want {
			t.Errorf("%s: Location %q, want %q", target, got, want)
		}
	}
}
