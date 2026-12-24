package main

import (
	"context"
	"html"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/good-yellow-bee/blazelog/internal/storage"
)

func TestConfiguredLockoutDurationReachesWebLogin(t *testing.T) {
	setGoodSecrets(t)
	address := freeAddress(t)
	path := filepath.Join(t.TempDir(), "server.yaml")
	config := "server: {http_address: '" + address + "', allow_insecure: true}\nauth: {lockout_threshold: 1, lockout_duration: 2s}\n"
	if err := os.WriteFile(path, []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	store := storage.NewSQLiteStorage(filepath.Join(t.TempDir(), "server.db"), nil, []byte(goodKey))
	if err := store.Open(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	if err := store.Migrate(); err != nil {
		t.Fatal(err)
	}
	srv, err := initAPIServer(cfg, store, nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan error, 1)
	go func() { stopped <- srv.Run(ctx) }()
	defer func() { cancel(); <-stopped }()

	send := func(req *http.Request) (status int, cookies []*http.Cookie, body string) {
		var res *http.Response
		for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(20 * time.Millisecond) {
			if res, err = http.DefaultClient.Do(req); err == nil || req.Method != http.MethodGet || time.Now().After(deadline) {
				break
			}
		}
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		data, err := io.ReadAll(res.Body)
		if err != nil {
			t.Fatal(err)
		}
		return res.StatusCode, res.Cookies(), string(data)
	}
	get, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+address+"/login", nil)
	if err != nil {
		t.Fatal(err)
	}
	status, cookies, body := send(get)
	_, rest, found := strings.Cut(body, `name="csrf_token" value="`)
	if !found {
		t.Fatalf("no token on the login page: %d", status)
	}
	token, _, _ := strings.Cut(rest, `"`)

	login := func() int {
		form := url.Values{"username": {"alice"}, "password": {"wrong"}, "csrf_token": {html.UnescapeString(token)}}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://"+address+"/login", strings.NewReader(form.Encode()))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		for _, c := range cookies {
			req.AddCookie(c)
		}
		status, _, _ := send(req)
		return status
	}
	if first, second := login(), login(); first != http.StatusUnauthorized || second != http.StatusTooManyRequests {
		t.Fatalf("status %d then %d, want 401 then 429", first, second)
	}
	time.Sleep(2100 * time.Millisecond)
	if status := login(); status != http.StatusUnauthorized {
		t.Errorf("status %d after the configured duration, want 401", status)
	}
}
