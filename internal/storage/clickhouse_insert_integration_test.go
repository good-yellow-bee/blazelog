//go:build integration

package storage

import (
	"cmp"
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/google/uuid"
)

// openEmptyDatabase returns a storage on a database of its own, not migrated yet.
// The server is CLICKHOUSE_TEST_ADDR, or localhost:9000.
func openEmptyDatabase(t *testing.T) *ClickHouseStorage {
	t.Helper()
	config := ClickHouseConfig{
		Addresses:     []string{cmp.Or(os.Getenv("CLICKHOUSE_TEST_ADDR"), "localhost:9000")},
		Database:      "default",
		Username:      cmp.Or(os.Getenv("CLICKHOUSE_TEST_USER"), "default"),
		Password:      os.Getenv("CLICKHOUSE_TEST_PASSWORD"),
		RetentionDays: 3650,
	}
	admin := NewClickHouseStorage(&config)
	if err := admin.Open(); err != nil {
		if os.Getenv("CLICKHOUSE_TEST_ADDR") != "" {
			t.Fatal(err)
		}
		t.Skipf("ClickHouse not available: %v", err)
	}
	name := "insert_test_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	mustExec(t, admin, "CREATE DATABASE "+name)

	own := config
	own.Database = name
	store := NewClickHouseStorage(&own)
	if err := store.Open(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		store.Close()
		mustExec(t, admin, "DROP DATABASE "+name)
		admin.Close()
	})
	return store
}

func mustExec(t *testing.T, s *ClickHouseStorage, query string) {
	t.Helper()
	if _, err := s.db.Exec(query); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
}

func rowCount(t *testing.T, s *ClickHouseStorage) (rows, ids int) {
	t.Helper()
	if err := s.db.QueryRow("SELECT toInt64(count()), toInt64(uniqExact(id)) FROM logs").Scan(&rows, &ids); err != nil {
		t.Fatal(err)
	}
	return rows, ids
}

func recordsAt(start time.Time, step time.Duration, n int) []*LogRecord {
	records := make([]*LogRecord, n)
	for i := range records {
		records[i] = &LogRecord{
			ID:        uuid.NewString(),
			Timestamp: start.Add(time.Duration(i) * step),
			Level:     "error",
			Message:   fmt.Sprintf("entry %d", i),
			ProjectID: "p",
			AgentID:   "a",
		}
	}
	return records
}

func TestInsertBatch_StoresRepeatedEntriesOnce(t *testing.T) {
	store := openEmptyDatabase(t)
	if err := store.Migrate(); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()

	// 500 entries over 125 days: several partitions, times with nanoseconds.
	records := recordsAt(time.Date(2026, 7, 1, 0, 0, 0, 123456789, time.UTC), 6*time.Hour, 500)
	for _, batch := range [][]*LogRecord{
		records[:300],
		records[:300],
		records[200:400],
		append(append([]*LogRecord{}, records[350:]...), records[350:]...),
	} {
		if err := store.Logs().InsertBatch(ctx, batch); err != nil {
			t.Fatal(err)
		}
	}
	if rows, ids := rowCount(t, store); rows != 500 || ids != 500 {
		t.Errorf("%d rows, %d IDs, want 500 of each", rows, ids)
	}
}

func TestInsertBatch_AgentsDoNotShareEntryIDs(t *testing.T) {
	store := openEmptyDatabase(t)
	if err := store.Migrate(); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()

	first := recordsAt(time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC), time.Second, 100)
	second := make([]*LogRecord, len(first))
	for i, record := range first {
		other := *record
		other.AgentID = "b"
		second[i] = &other
	}
	for _, batch := range [][]*LogRecord{
		first[:50], // stored before the other agent's
		second,     // some IDs in the table
		append(append([]*LogRecord{}, first...), second...), // both in one batch, partly repeated
	} {
		if err := store.Logs().InsertBatch(ctx, batch); err != nil {
			t.Fatal(err)
		}
	}
	var a, b int
	if err := store.db.QueryRow("SELECT toInt64(countIf(agent_id = 'a')), toInt64(countIf(agent_id = 'b')) FROM logs").Scan(&a, &b); err != nil {
		t.Fatal(err)
	}
	if a != 100 || b != 100 {
		t.Errorf("%d entries of agent a, %d of agent b, want 100 of each", a, b)
	}
}

func TestInsertBatch_WaitsForAnInsertLeftRunning(t *testing.T) {
	store := openEmptyDatabase(t)
	if err := store.Migrate(); err != nil {
		t.Fatal(err)
	}
	record := recordsAt(time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC), 0, 1)

	// The insert of a server that was killed: still running, its row not visible yet.
	left := make(chan error, 1)
	go func() {
		ctx := clickhouse.Context(context.Background(), clickhouse.WithQueryID(insertQueryPrefix+uuid.NewString()))
		_, err := store.db.ExecContext(ctx, `INSERT INTO logs (id, project_id, agent_id, level, timestamp)
			SELECT '`+record[0].ID+`', 'p', 'a', 'error', toDateTime64('2026-12-01 00:00:00', 3, 'UTC') FROM numbers(1) WHERE sleep(2) = 0`)
		left <- err
	}()
	for running := 0; running == 0; time.Sleep(10 * time.Millisecond) {
		if err := store.db.QueryRow("SELECT toInt64(count()) FROM system.processes WHERE startsWith(query_id, ?) AND current_database = currentDatabase()", insertQueryPrefix).Scan(&running); err != nil {
			t.Fatal(err)
		}
	}

	restarted := &clickhouseLogRepo{db: store.db}
	if err := restarted.InsertBatch(context.Background(), record); err != nil {
		t.Fatal(err)
	}
	if err := <-left; err != nil {
		t.Fatal(err)
	}
	if rows, _ := rowCount(t, store); rows != 1 {
		t.Errorf("%d rows, want 1", rows)
	}
}

func TestInsertBatch_FailedInsertIsNotSettled(t *testing.T) {
	store := openEmptyDatabase(t)
	if err := store.Migrate(); err != nil {
		t.Fatal(err)
	}
	mustExec(t, store, "ALTER TABLE logs ADD CONSTRAINT only_good CHECK message != 'bad'")
	repo := &clickhouseLogRepo{db: store.db}
	records := recordsAt(time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC), 0, 2)
	if err := repo.InsertBatch(context.Background(), records[:1]); err != nil || !repo.settled {
		t.Fatalf("error %v, settled %v after a good insert", err, repo.settled)
	}
	records[1].Message = "bad"
	if err := repo.InsertBatch(context.Background(), records[1:]); err == nil || repo.settled {
		t.Errorf("error %v, settled %v after a failed insert", err, repo.settled)
	}
}

// The logs table as the first releases created it.
const firstLogsTable = `
	CREATE TABLE logs (
		id UUID DEFAULT generateUUIDv4(),
		timestamp DateTime64(3, 'UTC'),
		level LowCardinality(String),
		message String,
		source String,
		type LowCardinality(String),
		raw String,
		agent_id String,
		file_path String,
		line_number Int64,
		fields String,
		labels String,
		http_status UInt16 DEFAULT 0,
		http_method LowCardinality(String) DEFAULT '',
		uri String DEFAULT '',
		_date Date DEFAULT toDate(timestamp)
	)
	ENGINE = MergeTree()
	PARTITION BY toYYYYMM(_date)
	ORDER BY (agent_id, type, level, timestamp, id)`

func TestInsertBatch_ExistingDatabase(t *testing.T) {
	store := openEmptyDatabase(t)
	mustExec(t, store, firstLogsTable)
	mustExec(t, store, `INSERT INTO logs (timestamp, level, message, agent_id)
		SELECT toDateTime64('2026-12-01 00:00:00', 3, 'UTC') + number, 'error', toString(number), 'a' FROM numbers(1000)`)
	checksum := func() (sum string) {
		if err := store.db.QueryRow("SELECT toString(groupBitXor(cityHash64(id, message))) FROM logs WHERE project_id != 'p'").Scan(&sum); err != nil {
			t.Fatal(err)
		}
		return sum
	}

	if err := store.Migrate(); err != nil {
		t.Fatal(err)
	}
	before := checksum()
	records := recordsAt(time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC), time.Second, 100)
	for i := 0; i < 2; i++ {
		// A new repository each time, as after a server restart.
		if err := (&clickhouseLogRepo{db: store.db}).InsertBatch(context.Background(), records); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.Migrate(); err != nil {
		t.Fatal(err)
	}

	if rows, ids := rowCount(t, store); rows != 1100 || ids != 1100 {
		t.Errorf("%d rows, %d IDs, want 1100 of each", rows, ids)
	}
	if after := checksum(); after != before {
		t.Error("the entries stored before have changed")
	}
}
