package auth

import (
	"bytes"
	"log"
	"os"
	"strings"
	"testing"
)

func TestHandler_LogoutDoesNotReportSuccessAfterAnError(t *testing.T) {
	env := newAuthTestEnv(t, 5)
	env.store.Close()
	var out bytes.Buffer
	log.SetOutput(&out)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })

	postJSON(env.handler.Logout, "/api/v1/auth/logout", `{"refresh_token":"any"}`)

	if got := out.String(); strings.Contains(got, "logout success") || !strings.Contains(got, "logout error") {
		t.Errorf("log: %s", got)
	}
}
