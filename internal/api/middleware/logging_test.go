package middleware

import (
	"bytes"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

// A request path cannot add lines to the log.
func TestRequestPathStaysOnOneLogLine(t *testing.T) {
	var output bytes.Buffer
	log.SetOutput(&output)
	defer log.SetOutput(os.Stderr)

	panics := Recoverer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic("boom") }))
	for name, handler := range map[string]http.Handler{
		"request log": RequestLogger(false)(http.NotFoundHandler()),
		"panic log":   panics,
	} {
		output.Reset()
		handler.ServeHTTP(httptest.NewRecorder(),
			httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/a%0Aforged", nil))
		if !strings.Contains(output.String(), "/a%0Aforged") {
			t.Errorf("%s: %q", name, output.String())
		}
	}
}
