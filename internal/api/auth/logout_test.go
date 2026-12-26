package auth

import (
	"bytes"
	"log"
	"net/http"
	"os"
	"strings"
	"testing"
)

func TestHandler_DatabaseErrorsAreNotSuccessOrABadToken(t *testing.T) {
	env := newAuthTestEnv(t, 5)
	env.store.Close()
	var out bytes.Buffer
	log.SetOutput(&out)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })

	logout := postJSON(env.handler.Logout, "/api/v1/auth/logout", `{"refresh_token":"any"}`)
	refresh := postJSON(env.handler.Refresh, "/api/v1/auth/refresh", `{"refresh_token":"any"}`)
	if logout.Code != http.StatusInternalServerError || refresh.Code != http.StatusInternalServerError {
		t.Errorf("logout %d, refresh %d, want 500 and 500", logout.Code, refresh.Code)
	}

	if got := out.String(); strings.Contains(got, "logout success") || !strings.Contains(got, "logout error") {
		t.Errorf("log: %s", got)
	}
}
