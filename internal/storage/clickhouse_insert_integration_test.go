//go:build integration

package storage

import (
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
func openEmptyDatabase(t *testing.T) *ClickHouseStorage {
	t.Helper()
	address := os.Getenv("BLAZELOG_TEST_CLICKHOUSE")
	if address == "" {
		t.Fatal("BLAZELOG_TEST_CLICKHOUSE is not set")
	}
	config := ClickHouseConfig{
		Addresses:     []string{address},
		Database:      "default",
		Username:      "default",
		RetentionDays: 3650,
	}
	admin := NewClickHouseStorage(&config)
	if err := admin.Open(); err != nil {
		t.Fatal(err)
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

func TestInsertBatch_StoresRepeatedEntriesOnce_Integration(t *testing.T) {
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

func TestInsertBatch_WaitsForAnInsertLeftRunning_Integration(t *testing.T) {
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
	deadline := time.Now().Add(10 * time.Second)
	for running := 0; running == 0; time.Sleep(10 * time.Millisecond) {
		select {
		case err := <-left:
			t.Fatalf("the insert ended before it was seen running: %v", err)
		default:
		}
		if time.Now().After(deadline) {
			t.Fatal("the insert does not show up as running")
		}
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

func TestInsertBatch_FailedInsertIsNotSettled_Integration(t *testing.T) {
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

func TestInsertBatch_ManyMonths_Integration(t *testing.T) {
	store := openEmptyDatabase(t)
	store.config.RetentionDays = 10000
	if err := store.Migrate(); err != nil {
		t.Fatal(err)
	}
	mustExec(t, store, "ALTER TABLE logs ADD CONSTRAINT only_good CHECK message != 'bad'")
	records := make([]*LogRecord, 250)
	thisMonth := time.Now().UTC().Truncate(24*time.Hour).AddDate(0, 0, 1-time.Now().UTC().Day())
	for i := range records {
		records[i] = recordsAt(thisMonth.AddDate(0, -i, 0), 0, 1)[0]
	}
	insert := func() error { return store.Logs().InsertBatch(context.Background(), records) }

	records[150].Message = "bad" // in the second part
	if err := insert(); err == nil {
		t.Fatal("no error although the second part failed")
	}
	if store.logs.settled {
		t.Error("settled after the second part failed")
	}
	if rows, _ := rowCount(t, store); rows != 100 {
		t.Errorf("%d rows after the second part failed, want the 100 of the first", rows)
	}
	records[150].Message = "good"
	for range 2 {
		if err := insert(); err != nil {
			t.Fatal(err)
		}
		if rows, ids := rowCount(t, store); rows != 250 || ids != 250 {
			t.Errorf("%d rows, %d IDs after the batch was sent again, want 250 of each", rows, ids)
		}
	}
}

func TestInsertBatch_DisablesAsyncInsert_Integration(t *testing.T) {
	store := openEmptyDatabase(t)
	if err := store.Migrate(); err != nil {
		t.Fatal(err)
	}
	mustExec(t, store, "ALTER TABLE logs ADD CONSTRAINT only_good CHECK message != 'bad'")

	user := "async_test_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	mustExec(t, store, fmt.Sprintf(
		"CREATE USER %s IDENTIFIED WITH no_password SETTINGS async_insert = 1, wait_for_async_insert = 0, async_insert_busy_timeout_ms = 60000",
		user,
	))
	t.Cleanup(func() {
		mustExec(t, store, "DROP USER IF EXISTS "+user)
	})
	mustExec(t, store, fmt.Sprintf("GRANT SELECT, INSERT ON %s.* TO %s", store.config.Database, user))
	mustExec(t, store, fmt.Sprintf("GRANT SELECT ON system.processes TO %s", user))

	cfg := *store.config
	cfg.Username = user
	cfg.Password = ""
	asyncStore := NewClickHouseStorage(&cfg)
	if err := asyncStore.Open(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = asyncStore.Close() })

	records := recordsAt(time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC), 0, 2)
	records[0].Message = "bad"
	if err := asyncStore.Logs().InsertBatch(context.Background(), records[:1]); err == nil {
		t.Fatal("InsertBatch succeeded on a constraint-rejected row under an async_insert profile; expected synchronous rejection")
	}
	if err := asyncStore.Logs().InsertBatch(context.Background(), records[1:]); err != nil {
		t.Fatalf("InsertBatch failed on valid row: %v", err)
	}
	if rows, _ := rowCount(t, store); rows != 1 {
		t.Errorf("%d rows, want 1", rows)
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

func TestInsertBatch_ExistingDatabase_Integration(t *testing.T) {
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

func TestMigrate_FailsWhenProjectColumnMissing_Integration(t *testing.T) {
	admin := openEmptyDatabase(t)
	mustExec(t, admin, firstLogsTable)

	user := "nocol_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	mustExec(t, admin, "CREATE USER "+user+" IDENTIFIED WITH no_password")
	t.Cleanup(func() {
		mustExec(t, admin, "DROP USER IF EXISTS "+user)
	})
	mustExec(t, admin, fmt.Sprintf(
		"GRANT CREATE TABLE, CREATE VIEW, SELECT, INSERT, ALTER MODIFY TTL, ALTER ADD INDEX, ALTER MATERIALIZE INDEX ON %s.* TO %s",
		admin.config.Database, user,
	))
	mustExec(t, admin, "GRANT SELECT ON system.processes TO "+user)

	cfg := *admin.config
	cfg.Username = user
	cfg.Password = ""
	limited := NewClickHouseStorage(&cfg)
	if err := limited.Open(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = limited.Close() })

	if err := limited.Migrate(); err == nil {
		t.Fatal("Migrate succeeded even though logs table is missing project_id and user cannot ADD COLUMN")
	}

	// Once the column exists, the same restricted user can migrate and insert.
	mustExec(t, admin, "ALTER TABLE logs ADD COLUMN project_id String DEFAULT '' AFTER id")
	if err := limited.Migrate(); err != nil {
		t.Fatalf("Migrate failed after project_id was added: %v", err)
	}
	records := recordsAt(time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC), 0, 1)
	if err := limited.Logs().InsertBatch(context.Background(), records); err != nil {
		t.Fatalf("InsertBatch failed for restricted user: %v", err)
	}
}
