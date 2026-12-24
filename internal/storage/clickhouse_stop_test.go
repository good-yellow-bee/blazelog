package storage

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/ClickHouse/clickhouse-go/v2"
)

func TestDeletionInterruptedByTheStopSaysSo(t *testing.T) {
	// Nothing is sent: a canceled context ends the first statement before it connects.
	db := clickhouse.OpenDB(&clickhouse.Options{Addr: []string{"127.0.0.1:1"}})
	defer db.Close()
	store := &ClickHouseStorage{logs: &clickhouseLogRepo{db: db}}
	store.logs.stopping, store.logs.stop = context.WithCancel(context.Background())
	store.InterruptDeletions()

	_, err := store.logs.DeleteByProject(context.Background(), "p")
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	for _, want := range []string{"the server's stop interrupted the deletion", "repeat the request to finish"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("err = %q, want it to say %q", err, want)
		}
	}
}
