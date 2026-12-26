package auth

import (
	"net/http"
	"testing"

	"github.com/good-yellow-bee/blazelog/internal/models"
)

// The answer must not tell whether an account exists.
func TestHandler_UnknownAccountIsAnsweredAsAWrongPassword(t *testing.T) {
	env := newAuthTestEnv(t, 2)
	env.seedUser(t, "dora", "ValidPassword123!", models.RoleViewer)

	login := func(name string) (int, string) {
		rec := postJSON(env.handler.Login, "/api/v1/auth/login", `{"username":"`+name+`","password":"WrongPassword123!"}`)
		return rec.Code, rec.Body.String()
	}
	// Two failures, then the lockout.
	for i, want := range []int{http.StatusUnauthorized, http.StatusUnauthorized, http.StatusTooManyRequests} {
		knownStatus, knownBody := login("dora")
		status, body := login("nobody")
		if knownStatus != want || status != want || body != knownBody {
			t.Errorf("attempt %d: known %d %s, unknown %d %s, want %d", i+1, knownStatus, knownBody, status, body, want)
		}
	}
}
