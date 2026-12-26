package auth

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/good-yellow-bee/blazelog/internal/models"
	"github.com/good-yellow-bee/blazelog/internal/storage"
)

// hookedStorage runs hook once, after the refresh handler has checked its token.
type hookedStorage struct {
	storage.Storage
	hook func()
}

func (s *hookedStorage) Users() storage.UserRepository {
	return &hookedUsers{UserRepository: s.Storage.Users(), s: s}
}

type hookedUsers struct {
	storage.UserRepository
	s *hookedStorage
}

func (r *hookedUsers) GetByID(ctx context.Context, id string) (*models.User, error) {
	user, err := r.UserRepository.GetByID(ctx, id)
	if hook := r.s.hook; hook != nil {
		r.s.hook = nil
		hook()
	}
	return user, err
}

func TestHandler_RefreshUsesATokenOnce(t *testing.T) {
	env := newAuthTestEnv(t, 5)
	user := env.seedUser(t, "twice", "ValidPassword123!", models.RoleViewer)
	svc := NewTokenService(env.store, time.Hour)
	token, err := svc.CreateRefreshToken(context.Background(), user.ID)
	if err != nil {
		t.Fatal(err)
	}

	hooked := &hookedStorage{Storage: env.store}
	h := NewHandler(hooked, env.handler.jwtService, env.lockout, time.Hour)
	body := `{"refresh_token":"` + token + `"}`
	var first int
	// The second request runs between the check and the rotation of the first.
	hooked.hook = func() { first = doRefresh(h, body) }

	second := doRefresh(h, body)

	if first != http.StatusOK || second != http.StatusUnauthorized {
		t.Errorf("statuses = %d and %d, want 200 and 401", first, second)
	}
}

func doRefresh(h *Handler, body string) int {
	return postJSON(h.Refresh, "/api/v1/auth/refresh", body).Code
}

func TestTokenRotationKeepsTheOldTokenWhenTheNewOneFails(t *testing.T) {
	env := newAuthTestEnv(t, 5)
	ctx := context.Background()
	user := env.seedUser(t, "keeps", "ValidPassword123!", models.RoleViewer)

	old, plain, err := models.NewRefreshToken(user.ID, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if err := env.store.Tokens().Create(ctx, old); err != nil {
		t.Fatal(err)
	}
	next, _, err := models.NewRefreshToken("no-such-user", time.Hour)
	if err != nil {
		t.Fatal(err)
	}

	if _, err := env.store.Tokens().Rotate(ctx, models.HashToken(plain), next); err == nil {
		t.Fatal("rotation to an unknown user succeeded")
	}
	if _, err := NewTokenService(env.store, time.Hour).ValidateRefreshToken(ctx, plain); err != nil {
		t.Errorf("old token: %v", err)
	}
}

type brokenUsers struct{ storage.UserRepository }

func (brokenUsers) GetByID(context.Context, string) (*models.User, error) {
	return nil, errors.New("database is locked")
}

type brokenUserStorage struct{ storage.Storage }

func (s brokenUserStorage) Users() storage.UserRepository { return brokenUsers{s.Storage.Users()} }

func TestHandler_RefreshAnswers500OnDatabaseErrors(t *testing.T) {
	for name, broken := range map[string]func(storage.Storage) storage.Storage{
		"user lookup": func(s storage.Storage) storage.Storage { return brokenUserStorage{s} },
		"token rotation": func(s storage.Storage) storage.Storage {
			return &hookedStorage{Storage: s, hook: func() { s.Close() }}
		},
	} {
		t.Run(name, func(t *testing.T) {
			env := newAuthTestEnv(t, 5)
			user := env.seedUser(t, "broken", "ValidPassword123!", models.RoleViewer)
			token, err := NewTokenService(env.store, time.Hour).CreateRefreshToken(context.Background(), user.ID)
			if err != nil {
				t.Fatal(err)
			}
			h := NewHandler(broken(env.store), env.handler.jwtService, env.lockout, time.Hour)
			if code := doRefresh(h, `{"refresh_token":"`+token+`"}`); code != http.StatusInternalServerError {
				t.Errorf("status = %d, want 500", code)
			}
		})
	}
}
