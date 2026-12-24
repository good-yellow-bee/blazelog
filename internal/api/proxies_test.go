package api

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/good-yellow-bee/blazelog/internal/storage"
)

func TestNewRefusesInvalidTrustedProxy(t *testing.T) {
	store := storage.NewSQLiteStorage(filepath.Join(t.TempDir(), "api.db"), nil, []byte("database-key-32-bytes-long-test!"))
	_, err := New(&Config{JWTSecret: []byte("jwt-secret"), TrustedProxies: []string{"10.0.0.0/8", "10.0.0.256"}}, store, nil)
	if err == nil || !strings.Contains(err.Error(), "10.0.0.256") {
		t.Fatalf("New() error = %v, want the refused entry", err)
	}
}
