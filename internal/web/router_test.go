package web

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/go-chi/chi/v5"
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

// A folder under /static/ is not found: a slash added to it would be dropped again.
func TestStaticFolderDoesNotRedirectInALoop(t *testing.T) {
	routes := (&Server{csrfKey: make([]byte, 32)}).Routes()
	for _, target := range []string{"/static/css", "/static/js", "/static/css/index.html"} {
		at, err := url.Parse(target)
		if err != nil {
			t.Fatal(err)
		}
		code := 0
		for range 3 {
			response := httptest.NewRecorder()
			routes.ServeHTTP(response, httptest.NewRequestWithContext(t.Context(), http.MethodGet, at.Path, nil))
			code = response.Code
			location, err := url.Parse(response.Header().Get("Location"))
			if err != nil {
				t.Fatal(err)
			}
			if location.String() == "" {
				break
			}
			at = at.ResolveReference(location)
		}
		if code != http.StatusNotFound {
			t.Errorf("%s: %d at %s, want 404", target, code, at)
		}
	}
}

// An escaped slash does not turn the asset root into a listing.
func TestStaticRootIsNotListed(t *testing.T) {
	s := &Server{}
	r := chi.NewRouter()
	r.Handle("/static/*", http.StripPrefix("/static/", s.StaticFS()))
	for _, path := range []string{"/static/", "/static/%2F", "/static/%2F%2F"} {
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, path, nil))
		if rec.Code != http.StatusNotFound {
			t.Errorf("%s: status %d, body %q", path, rec.Code, rec.Body.String())
		}
	}
}
