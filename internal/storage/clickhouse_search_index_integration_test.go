//go:build integration

package storage

import (
	"context"
	"errors"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"
)

const lowerIndex = ", INDEX idx_message_lower lowerUTF8(message) TYPE tokenbf_v1(32768, 3, 0) GRANULARITY 4"

// A table of an earlier release gets the index for the rows it already holds,
// once, and a search then skips what cannot match.
func TestClickHouseStorage_SearchIndexOnFilledTable_Integration(t *testing.T) {
	store, cleanup := setupClickHouseTest(t)
	defer cleanup()
	ctx := context.Background()
	exec := func(statement string, args ...any) {
		t.Helper()
		if _, err := store.db.ExecContext(ctx, statement, args...); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	number := func(statement string) (n uint64) {
		t.Helper()
		if err := store.db.QueryRowContext(ctx, statement).Scan(&n); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
		return n
	}

	var create string
	if err := store.db.QueryRowContext(ctx, "SELECT create_table_query FROM system.tables WHERE database = currentDatabase() AND name = 'logs'").Scan(&create); err != nil {
		t.Fatal(err)
	}
	earlier := strings.Replace(create, lowerIndex, "", 1)
	if earlier == create {
		t.Fatalf("no search index in %s", create)
	}
	exec("DROP TABLE logs SYNC")
	exec(earlier)

	const rows = 400000
	exec("INSERT INTO logs (timestamp, level, message) SELECT ?, 'info', concat('request ', toString(number), if(number = 123456, ' Zażółć', ' served')) FROM numbers("+strconv.Itoa(rows)+")", time.Now())

	// Held back, so that the build is still running when a deletion is asked for.
	exec("SYSTEM STOP MERGES logs")
	defer exec("SYSTEM START MERGES logs")
	for range 2 {
		if err := store.Migrate(); err != nil {
			t.Fatalf("migrate: %v", err)
		}
	}
	if _, err := store.Logs().DeleteByProjectText(ctx, "shop", "request"); !errors.Is(err, ErrIndexBuilding) {
		t.Errorf("deletion during the build: err = %v, want ErrIndexBuilding", err)
	}
	exec("SYSTEM START MERGES logs")
	const mutations = "SELECT count() FROM system.mutations WHERE database = currentDatabase() AND table = 'logs' AND command LIKE '%idx_message_lower%'"
	deadline := time.Now().Add(time.Minute)
	for number(mutations+" AND NOT is_done") > 0 {
		if time.Now().After(deadline) {
			t.Fatal("the index was not built")
		}
		time.Sleep(100 * time.Millisecond)
	}
	// One build, however often the server starts.
	if n := number(mutations); n != 1 {
		t.Errorf("%d builds of the index, want 1", n)
	}
	if n := number("SELECT count() FROM logs"); n != rows {
		t.Errorf("%d rows, want %d", n, rows)
	}

	var where clause
	if err := addSearch(&where, "zażółć", SearchModeToken); err != nil {
		t.Fatal(err)
	}
	result, err := store.db.QueryContext(ctx, "EXPLAIN indexes = 1 SELECT message FROM logs"+where.sql("WHERE"), where.args...)
	if err != nil {
		t.Fatal(err)
	}
	defer result.Close()
	var plan strings.Builder
	for result.Next() {
		var line string
		if err := result.Scan(&line); err != nil {
			t.Fatal(err)
		}
		plan.WriteString(line + "\n")
	}
	granules := regexp.MustCompile(`idx_message_lower\s+Description:[^\n]*\s+Parts: \d+/\d+\s+Granules: (\d+)/(\d+)`).FindStringSubmatch(plan.String())
	if granules == nil {
		t.Fatalf("the search does not use the index:\n%s", plan.String())
	}
	read, _ := strconv.Atoi(granules[1])
	total, _ := strconv.Atoi(granules[2])
	if read == 0 || read > total/4 {
		t.Errorf("the search reads %d of %d granules:\n%s", read, total, plan.String())
	}
	t.Log(plan.String())
}

// A ClickHouse user with rights on its own database only still gets the search index
// on an earlier table, while deletions are refused until SELECT ON system.mutations is granted.
func TestClickHouseStorage_SearchIndexWithoutSystemGrants_Integration(t *testing.T) {
	admin, cleanup := setupClickHouseTest(t)
	defer cleanup()
	ctx := context.Background()
	for _, statement := range []string{
		"CREATE USER IF NOT EXISTS blazelog_limited IDENTIFIED WITH no_password",
		"GRANT ALL ON blazelog_test.* TO blazelog_limited",
		"ALTER TABLE logs DROP INDEX idx_message_lower",
	} {
		if _, err := admin.db.ExecContext(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	defer admin.db.ExecContext(ctx, "DROP USER blazelog_limited")

	config := *admin.config
	config.Username = "blazelog_limited"
	store := NewClickHouseStorage(&config)
	if err := store.Open(); err != nil {
		t.Fatalf("open: %v", err)
	}
	defer store.Close()
	if err := store.Migrate(); err != nil {
		t.Fatalf("migrate: %v", err)
	}

	var create string
	if err := store.db.QueryRowContext(ctx, "SELECT create_table_query FROM system.tables WHERE database = currentDatabase() AND name = 'logs'").Scan(&create); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(create, "idx_message_lower") {
		t.Errorf("no search index: %s", create)
	}
	if _, err := store.Logs().DeleteByProjectText(ctx, "shop", "request"); !errors.Is(err, ErrMutationsUnreadable) {
		t.Errorf("delete = %v, want ErrMutationsUnreadable", err)
	}
}
