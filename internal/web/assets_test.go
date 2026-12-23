package web

import (
	"io/fs"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
)

// The pages work without any other server: the chart library and the fonts come
// from the program, with their licenses.
func TestAssetsAreServedByTheProgram(t *testing.T) {
	handler := (&Server{}).StaticFS()
	get := func(path string) string {
		t.Helper()
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/"+path, nil))
		if rec.Code != http.StatusOK || rec.Body.Len() == 0 {
			t.Errorf("%s: status %d, %d bytes", path, rec.Code, rec.Body.Len())
		}
		return rec.Body.String()
	}

	for _, path := range []string{
		"vendor/echarts/echarts.min.js", "vendor/echarts/LICENSE", "vendor/echarts/NOTICE",
		"fonts/OFL-ibmplexsans.txt", "fonts/OFL-jetbrainsmono.txt", "fonts/OFL-spacegrotesk.txt",
	} {
		get(path)
	}
	fonts := regexp.MustCompile(`url\(([^)]+)\)`).FindAllStringSubmatch(get("fonts/fonts.css"), -1)
	if len(fonts) == 0 {
		t.Error("fonts.css names no font")
	}
	for _, font := range fonts {
		get("fonts/" + font[1])
	}

	outside := regexp.MustCompile(`(src=|href=|url\()["']?(https?:)?//`)
	err := fs.WalkDir(staticFS, "static", func(path string, d fs.DirEntry, err error) error {
		if err == nil && strings.HasSuffix(path, ".css") && outside.MatchString(get(strings.TrimPrefix(path, "static/"))) {
			t.Errorf("%s loads from another server", path)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}
