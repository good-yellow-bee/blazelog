package api

import (
	"context"
	"testing"
	"time"

	"github.com/good-yellow-bee/blazelog/internal/models"
)

func TestRunDeletesLongExpiredRefreshTokens(t *testing.T) {
	srv, store, cleanup := testServer(t)
	defer cleanup()
	srv.server.Addr = "127.0.0.1:0"
	ctx := context.Background()
	user := models.NewUser("tina", "tina@example.com", models.RoleViewer)
	user.ID = "tina"
	user.PasswordHash = "x"
	if err := store.Users().Create(ctx, user); err != nil {
		t.Fatal(err)
	}
	hashes := map[time.Duration]string{}
	for _, ttl := range []time.Duration{-25 * time.Hour, -time.Hour, time.Hour} {
		token, plain, err := models.NewRefreshToken(user.ID, ttl)
		if err != nil {
			t.Fatal(err)
		}
		if err := store.Tokens().Create(ctx, token); err != nil {
			t.Fatal(err)
		}
		hashes[ttl] = models.HashToken(plain)
	}
	kept := func(ttl time.Duration) bool {
		token, err := store.Tokens().GetByTokenHash(ctx, hashes[ttl])
		if err != nil {
			t.Fatal(err)
		}
		return token != nil
	}

	runCtx, stop := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { done <- srv.Run(runCtx) }()
	for deadline := time.Now().Add(5 * time.Second); kept(-25*time.Hour) && time.Now().Before(deadline); {
		time.Sleep(10 * time.Millisecond)
	}
	stop()
	if err := <-done; err != nil {
		t.Fatal(err)
	}

	if kept(-25 * time.Hour) {
		t.Error("a token expired a day ago is still there")
	}
	if !kept(-time.Hour) || !kept(time.Hour) {
		t.Error("a token that expired within a day, or not at all, is gone")
	}
}
