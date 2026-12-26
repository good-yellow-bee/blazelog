package cmd

import (
	"bytes"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/spf13/cobra"

	"github.com/good-yellow-bee/blazelog/internal/api/auth"
	"github.com/good-yellow-bee/blazelog/internal/api/projects"
)

// fakeServer answers like the API and records what was asked of it.
// It answers a request that starts with one of fail with an error.
func fakeServer(t *testing.T, fail ...string) (calls *[]string) {
	t.Helper()
	calls = &[]string{}
	answer := func(w http.ResponseWriter, data any) {
		_ = json.NewEncoder(w).Encode(map[string]any{"data": data})
	}
	mux := http.NewServeMux()
	handle := func(pattern string, handler http.HandlerFunc) {
		mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			if !strings.HasPrefix(r.URL.Path, "/api/v1/auth/") && r.Header.Get("Authorization") != "Bearer access" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			body, _ := io.ReadAll(r.Body)
			r.Body = io.NopCloser(bytes.NewReader(body))
			for _, f := range fail {
				if strings.HasPrefix(r.Method+" "+r.URL.Path+" "+string(body), f) {
					w.WriteHeader(http.StatusInternalServerError)
					_, _ = w.Write([]byte(`{"error":{"code":"X","message":"database is away"}}`))
					return
				}
			}
			handler(w, r)
		})
	}
	handle("POST /api/v1/auth/login", func(w http.ResponseWriter, r *http.Request) {
		var req auth.LoginRequest
		if json.NewDecoder(r.Body).Decode(&req) != nil || req.Username != "admin" || req.Password != "right" {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":{"code":"X","message":"invalid credentials"}}`))
			return
		}
		answer(w, auth.LoginResponse{AccessToken: "access", RefreshToken: "refresh"})
	})
	handle("POST /api/v1/auth/logout", func(w http.ResponseWriter, _ *http.Request) {
		*calls = append(*calls, "logout")
		w.WriteHeader(http.StatusNoContent)
	})
	handle("GET /api/v1/projects", func(w http.ResponseWriter, _ *http.Request) {
		answer(w, []projects.ProjectResponse{{ID: "p1", Name: "other"}, {ID: "p2", Name: "shop"}})
	})
	handle("GET /api/v1/projects/{id}/logs/count", func(w http.ResponseWriter, r *http.Request) {
		if r.PathValue("id") == "p1" { // a server without log storage
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"error":{"code":"LOG_STORAGE_NOT_CONFIGURED","message":"log storage is not configured"}}`))
			return
		}
		answer(w, projects.LogCountResponse{ProjectID: r.PathValue("id"), Count: 7})
	})
	handle("POST /api/v1/projects/{id}/logs/erase", func(w http.ResponseWriter, r *http.Request) {
		var req projects.EraseLogsRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
		}
		resp := projects.EraseLogsResponse{Matching: 3}
		if req.Confirm {
			*calls = append(*calls, "erase "+r.PathValue("id")+" "+req.Text)
			resp.Deleted = 3
		}
		answer(w, resp)
	})
	handle("DELETE /api/v1/projects/{id}", func(w http.ResponseWriter, r *http.Request) {
		*calls = append(*calls, "delete "+r.PathValue("id"))
		w.WriteHeader(http.StatusNoContent)
	})
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)

	apiServer, apiUsername, apiCAFile = server.URL, "admin", ""
	t.Setenv("BLAZELOG_PASSWORD", "right")
	return calls
}

func answerPrompt(t *testing.T, text string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "stdin")
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stdin
	os.Stdin = f
	t.Cleanup(func() { os.Stdin = old; f.Close() })
}

func TestDeletingLogsGoesThroughTheServer(t *testing.T) {
	erase := func() error { return logsEraseCmd.RunE(logsEraseCmd, nil) }
	remove := func() error { return projectDeleteCmd.RunE(projectDeleteCmd, nil) }
	tests := map[string]struct {
		run    func() error
		answer string
		want   []string
	}{
		"erase, confirmed":  {erase, "y\n", []string{"erase p2 jan@example.com", "logout"}},
		"erase, declined":   {erase, "n\n", []string{"logout"}},
		"delete, confirmed": {remove, "y", []string{"delete p2", "logout"}},
		"delete, declined":  {remove, "\n", []string{"logout"}},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			calls := fakeServer(t)
			answerPrompt(t, tt.answer)
			logsProjectName, logsProjectID, logsSearchText, logsForce = "shop", "", " jan@example.com ", false
			projectName, projectID, projectForce, projectSkipLogs = "shop", "", false, false
			if err := tt.run(); err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(*calls, tt.want) {
				t.Errorf("server was asked for %q, want %q", *calls, tt.want)
			}
		})
	}
}

func TestDeletingLogsShowsTheSearchedText(t *testing.T) {
	for text, trimmed := range map[string]bool{" jan@example.com ": true, "jan@example.com": false} {
		calls := fakeServer(t)
		answerPrompt(t, "y\n")
		logsProjectName, logsProjectID, logsSearchText, logsForce = "shop", "", text, false
		printed := stdoutOf(t, func() {
			if err := logsEraseCmd.RunE(logsEraseCmd, nil); err != nil {
				t.Fatal(err)
			}
		})
		if !strings.Contains(printed, `containing "jan@example.com" from project`) {
			t.Errorf("%q: the question does not show the text: %q", text, printed)
		}
		if strings.Contains(printed, "Warning: spaces") != trimmed {
			t.Errorf("%q: warned = %v: %q", text, !trimmed, printed)
		}
		if !slices.Contains(*calls, "erase p2 jan@example.com") {
			t.Errorf("%q: server was asked for %q", text, *calls)
		}
	}
}

func TestForcedLogDeletionDoesNotPrintTheText(t *testing.T) {
	fakeServer(t)
	logsProjectName, logsProjectID, logsSearchText, logsForce = "shop", "", " jan@example.com ", true
	printed := stdoutOf(t, func() {
		if err := logsEraseCmd.RunE(logsEraseCmd, nil); err != nil {
			t.Fatal(err)
		}
	})
	if strings.Contains(printed, "jan@example.com") || !strings.Contains(printed, "Warning: spaces") {
		t.Errorf("printed: %q", printed)
	}
}

func stdoutOf(t *testing.T, run func()) string {
	t.Helper()
	f, err := os.Create(filepath.Join(t.TempDir(), "stdout"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	old := os.Stdout
	os.Stdout = f
	defer func() { os.Stdout = old }()
	run()
	data, err := os.ReadFile(f.Name())
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestDeletingLogsReportsWhatTheServerSays(t *testing.T) {
	fakeServer(t)
	logsProjectName, logsProjectID, logsSearchText, logsForce = "missing", "", "x", true
	if err := logsEraseCmd.RunE(logsEraseCmd, nil); err == nil || !strings.Contains(err.Error(), "project not found: missing") {
		t.Errorf("got %v", err)
	}
	t.Setenv("BLAZELOG_PASSWORD", "wrong")
	if err := logsEraseCmd.RunE(logsEraseCmd, nil); err == nil || !strings.Contains(err.Error(), "invalid credentials") {
		t.Errorf("got %v", err)
	}
	apiServer = ""
	if err := logsEraseCmd.RunE(logsEraseCmd, nil); err == nil || !strings.Contains(err.Error(), "--server") {
		t.Errorf("got %v", err)
	}
}

func TestServerAddress(t *testing.T) {
	for server, ok := range map[string]bool{
		"https://logs.example.com": true, "https://logs.example.com/": true, "http://127.0.0.1:8080": true,
		"http://localhost:8080": true, "http://[::1]:8080": true,
		"http://logs.example.com": false, "logs.example.com": false, "ftp://127.0.0.1": false, "": false,
	} {
		if _, err := newAPIClient(server, ""); (err == nil) != ok {
			t.Errorf("%q: error %v, want accepted %v", server, err, ok)
		}
	}
}

func TestOwnCertificateAuthority(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"data":{"access_token":"access"}}`))
	}))
	defer server.Close()
	path := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw}), 0o600); err != nil {
		t.Fatal(err)
	}
	for file, ok := range map[string]bool{"": false, path: true} {
		client, err := newAPIClient(server.URL, file)
		if err != nil {
			t.Fatal(err)
		}
		if err := client.login(t.Context(), "admin", "right"); (err == nil) != ok {
			t.Errorf("CA file %q: error %v, want accepted %v", file, err, ok)
		}
	}
}

func TestDeletingLogsFailsWhenTheServerDoes(t *testing.T) {
	const erasePath = "POST /api/v1/projects/p2/logs/erase "
	for fail, run := range map[string]*cobra.Command{
		"GET /api/v1/projects ":                    logsEraseCmd,
		erasePath + `{"text":"x","confirm":false}`: logsEraseCmd,
		erasePath + `{"text":"x","confirm":true}`:  logsEraseCmd,
		"GET /api/v1/projects/p2/logs/count":       projectDeleteCmd,
		"DELETE /api/v1/projects/p2":               projectDeleteCmd,
	} {
		t.Run(fail, func(t *testing.T) {
			calls := fakeServer(t, fail)
			logsProjectName, logsProjectID, logsSearchText, logsForce = "", "p2", "x", true
			projectName, projectID, projectForce, projectSkipLogs = "", "p2", true, false
			if err := run.RunE(run, nil); err == nil || !strings.Contains(err.Error(), "database is away") {
				t.Errorf("got %v", err)
			}
			if !slices.Equal(*calls, []string{"logout"}) {
				t.Errorf("server was asked for %q", *calls)
			}
		})
	}
}

func TestNoAnswerIsAnError(t *testing.T) {
	calls := fakeServer(t)
	answerPrompt(t, "")
	logsProjectName, logsProjectID, logsSearchText, logsForce = "", "p2", "x", false
	if err := logsEraseCmd.RunE(logsEraseCmd, nil); err == nil || !strings.Contains(err.Error(), "--force") {
		t.Errorf("got %v", err)
	}
	if !slices.Equal(*calls, []string{"logout"}) {
		t.Errorf("server was asked for %q", *calls)
	}
}

func TestRedirectIsNotFollowed(t *testing.T) {
	followed := false
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/elsewhere" {
			followed = true
			return
		}
		http.Redirect(w, r, "/elsewhere", http.StatusTemporaryRedirect)
	}))
	defer server.Close()
	client, err := newAPIClient(server.URL, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := client.login(t.Context(), "admin", "right"); err == nil || followed {
		t.Errorf("error %v, followed %v", err, followed)
	}
}

func TestProjectIsDeletedWithoutLogStorage(t *testing.T) {
	calls := fakeServer(t)
	projectName, projectID, projectForce, projectSkipLogs = "", "p1", true, false
	stdout, err := os.CreateTemp(t.TempDir(), "stdout")
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stdout
	os.Stdout = stdout
	err = projectDeleteCmd.RunE(projectDeleteCmd, nil)
	os.Stdout = old
	if err != nil {
		t.Fatal(err)
	}
	output, err := os.ReadFile(stdout.Name())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(output), "its log entries were not") {
		t.Errorf("output = %q", output)
	}
	if !slices.Contains(*calls, "delete p1") {
		t.Errorf("server was asked for %q", *calls)
	}
}

func TestUnfinishedAnswerIsNotAYes(t *testing.T) {
	broken := io.MultiReader(strings.NewReader("y"), iotest.ErrReader(errors.New("terminal gone")))
	if ok, err := answeredYes(broken); ok || err == nil {
		t.Errorf("got %v, %v", ok, err)
	}
}

func TestErasingLogsOfADeletedProjectByID(t *testing.T) {
	calls := fakeServer(t)
	logsProjectName, logsProjectID, logsSearchText, logsForce = "", "gone", "x", true
	if err := logsEraseCmd.RunE(logsEraseCmd, nil); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(*calls, "erase gone x") {
		t.Errorf("calls %v", *calls)
	}
}

// erasingServer lists no projects and answers every erasure with status and body.
func erasingServer(t *testing.T, status int, body string) {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/logs/erase"):
			var req projects.EraseLogsRequest
			if json.NewDecoder(r.Body).Decode(&req) == nil && !req.Confirm && status != http.StatusNotFound {
				_, _ = w.Write([]byte(`{"data":{"matching":2}}`))
				return
			}
			w.WriteHeader(status)
			_, _ = w.Write([]byte(body))
		case strings.HasSuffix(r.URL.Path, "/auth/login"):
			_, _ = w.Write([]byte(`{"data":{"access_token":"access"}}`))
		case strings.HasSuffix(r.URL.Path, "/projects"):
			_, _ = w.Write([]byte(`{"data":[]}`))
		}
	}))
	t.Cleanup(server.Close)
	apiServer, apiUsername = server.URL, "admin"
	t.Setenv("BLAZELOG_PASSWORD", "right")
	logsProjectName, logsProjectID, logsSearchText, logsForce = "", "gone", "x", true
}

func TestErasureWithoutAnAnswerOfTheServerIsNotConfirmed(t *testing.T) {
	for name, tt := range map[string]struct {
		status      int
		body        string
		unconfirmed bool
	}{
		"proxy gave up":   {http.StatusGatewayTimeout, "<html>", true},
		"answer cut off":  {http.StatusOK, `{"data":`, true},
		"server's answer": {http.StatusServiceUnavailable, `{"error":{"code":"X","message":"try later"}}`, false},
	} {
		erasingServer(t, tt.status, tt.body)
		err := logsEraseCmd.RunE(logsEraseCmd, nil)
		if err == nil || strings.Contains(err.Error(), "not confirmed") != tt.unconfirmed {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestProjectDeletionWithoutAnAnswerIsNotConfirmed(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusGatewayTimeout)
	}))
	defer server.Close()
	client, err := newAPIClient(server.URL, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := client.deleteProject(t.Context(), "p1"); err == nil || !strings.Contains(err.Error(), "not confirmed") {
		t.Errorf("got %v", err)
	}
}

func TestForeignNotFoundIsNoAllClear(t *testing.T) {
	erasingServer(t, http.StatusNotFound, "404 page not found")
	if err := logsEraseCmd.RunE(logsEraseCmd, nil); err == nil || strings.Contains(err.Error(), "no log entries are kept") {
		t.Errorf("got %v", err)
	}
}

func TestDeletionNeverSentIsNotCalledRunning(t *testing.T) {
	server := httptest.NewServer(http.NotFoundHandler())
	server.Close()
	client, err := newAPIClient(server.URL, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := client.deleteProject(t.Context(), "p1"); err == nil || strings.Contains(err.Error(), "not confirmed") {
		t.Errorf("got %v", err)
	}
}

func TestErasingByIDSaysThatTheProjectRecordIsMissing(t *testing.T) {
	erasingServer(t, http.StatusNotFound, `{"error":{"code":"NOT_FOUND","message":"project not found"}}`)
	stdout, err := os.CreateTemp(t.TempDir(), "stdout")
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stdout
	os.Stdout = stdout
	err = logsEraseCmd.RunE(logsEraseCmd, nil)
	os.Stdout = old
	if err == nil || !strings.Contains(err.Error(), "no log entries are kept") {
		t.Errorf("error: %v", err)
	}
	output, err := os.ReadFile(stdout.Name())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(output), "no record") {
		t.Errorf("output = %q", output)
	}
}
