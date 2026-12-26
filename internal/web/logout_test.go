package web

import (
	"context"
	"html"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"
)

func TestLogoutWorksWhenTheDatabaseFails(t *testing.T) {
	s := newLoginServer(t, false, 0, 0)
	cookie := s.login("alice", loginPassword).Result().Cookies()[0]
	routes := s.server.Routes()

	page := httptest.NewRecorder()
	routes.ServeHTTP(page, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/login", nil))
	match := regexp.MustCompile(`name="csrf_token" value="([^"]+)"`).FindStringSubmatch(page.Body.String())
	if match == nil {
		t.Fatal("no CSRF token on the login page")
	}
	s.server.storage.Close()

	logout := func(token string) *httptest.ResponseRecorder {
		body := url.Values{"csrf_token": {token}}.Encode()
		req := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/logout", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.AddCookie(cookie)
		for _, c := range page.Result().Cookies() {
			req.AddCookie(c)
		}
		rec := httptest.NewRecorder()
		routes.ServeHTTP(rec, req)
		return rec
	}

	if rec := logout(""); rec.Code != http.StatusForbidden {
		t.Errorf("without a CSRF token: status %d, want 403", rec.Code)
	}
	rec := logout(html.UnescapeString(match[1]))
	if rec.Code != http.StatusFound || rec.Header().Get("Location") != "/login" {
		t.Errorf("status %d to %q, want 302 to /login", rec.Code, rec.Header().Get("Location"))
	}
	if _, ok := s.sessions.Get(cookie.Value); ok {
		t.Error("the session is still there")
	}
}
