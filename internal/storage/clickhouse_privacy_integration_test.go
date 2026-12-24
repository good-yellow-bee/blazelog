//go:build integration

package storage

import (
	"bytes"
	"context"
	"errors"
	"log"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestRetentionChange_Integration(t *testing.T) {
	s := openEmptyDatabase(t)
	for _, days := range []int{7, 99, 7} {
		s.config.RetentionDays = days
		if err := s.Migrate(); err != nil {
			t.Fatalf("Migrate(%d): %v", days, err)
		}
		for _, table := range []string{"logs", "logs_hourly_errors_mv", "logs_daily_volume_mv", "logs_http_stats_mv"} {
			if table != "logs" {
				inner, _, err := innerTableName(t.Context(), s.db, table)
				if err != nil || inner == "" {
					t.Fatalf("inner table of %s: %q, %v", table, inner, err)
				}
				table = inner
			}
			if got, err := tableTTLDays(t.Context(), s.db, table); err != nil || got != days {
				t.Errorf("%s after Migrate(%d): %d days, %v", table, days, got, err)
			}
		}
	}
}

func TestDeleteByProjectAndText_Integration(t *testing.T) {
	ctx := context.Background()
	s := openEmptyDatabase(t)
	if err := s.Migrate(); err != nil {
		t.Fatal(err)
	}

	projA := "proj-a-" + uuid.NewString()[:8]
	projB := "proj-b-" + uuid.NewString()[:8]
	agentA := "agent-a-" + uuid.NewString()[:8]
	agentB := "agent-b-" + uuid.NewString()[:8]
	now := time.Now().UTC().Truncate(time.Second)

	sameID := uuid.NewString() // an ID counts within its project
	entries := []*LogRecord{
		{ID: sameID, ProjectID: projA, AgentID: agentA, Timestamp: now, Level: "error", Type: "magento", Source: "s1", Message: "entry for person-one", Raw: "raw person-one", HTTPStatus: 500, URI: "/a"},
		{ID: uuid.NewString(), ProjectID: projA, AgentID: agentA, Timestamp: now, Level: "error", Type: "magento", Source: "s1", Message: "entry for person-two", Raw: "raw person-two", HTTPStatus: 500, URI: "/b"},
		{ID: sameID, ProjectID: projB, AgentID: agentB, Timestamp: now, Level: "error", Type: "magento", Source: "s2", Message: "entry for person-one in B", Raw: "raw person-one B", HTTPStatus: 500, URI: "/c"},
	}
	if err := s.Logs().InsertBatch(ctx, entries); err != nil {
		t.Fatalf("InsertBatch: %v", err)
	}

	// 1. Delete one person's entries in projA only
	cnt, err := s.Logs().CountByProjectText(ctx, projA, "person-one")
	if err != nil || cnt != 1 {
		t.Fatalf("CountByProjectText = %d, %v; want 1", cnt, err)
	}
	del, err := s.Logs().DeleteByProjectText(ctx, projA, "person-one")
	if err != nil || del != 1 {
		t.Fatalf("DeleteByProjectText = %d, %v; want 1", del, err)
	}
	if cnt, err := s.Logs().CountByProjectText(ctx, projA, "person-one"); err != nil || cnt != 0 {
		t.Fatalf("after erase: projA person-one count = %d, %v; want 0", cnt, err)
	}
	if cnt, err := s.Logs().CountByProject(ctx, projA); err != nil || cnt != 1 {
		t.Fatalf("after erase: projA total = %d, %v; want 1", cnt, err)
	}
	if cnt, err := s.Logs().CountByProject(ctx, projB); err != nil || cnt != 1 {
		t.Fatalf("after erase: projB total = %d, %v; want 1", cnt, err)
	}

	// Verify summary views for agentA reflect remaining 1 error
	var hourlySum uint64
	if err := s.db.QueryRowContext(ctx, "SELECT coalesce(sum(count), 0) FROM logs_hourly_errors_mv WHERE agent_id = ?", agentA).Scan(&hourlySum); err != nil {
		t.Fatalf("query logs_hourly_errors_mv: %v", err)
	}
	if hourlySum != 1 {
		t.Errorf("logs_hourly_errors_mv sum for agentA = %d, want 1", hourlySum)
	}

	// 2. Delete all of projA
	delProj, err := s.Logs().DeleteByProject(ctx, projA)
	if err != nil || delProj != 1 {
		t.Fatalf("DeleteByProject(projA) = %d, %v; want 1", delProj, err)
	}
	if cnt, err := s.Logs().CountByProject(ctx, projA); err != nil || cnt != 0 {
		t.Fatalf("after DeleteByProject: projA count = %d, %v; want 0", cnt, err)
	}
	for _, mv := range []string{"logs_hourly_errors_mv", "logs_daily_volume_mv", "logs_http_stats_mv"} {
		col := "count"
		if strings.Contains(mv, "daily_volume") {
			col = "total_count"
		}
		var sum uint64
		if err := s.db.QueryRowContext(ctx, "SELECT coalesce(sum("+col+"), 0) FROM "+mv+" WHERE agent_id = ?", agentA).Scan(&sum); err != nil {
			t.Fatalf("query %s: %v", mv, err)
		}
		if sum != 0 {
			t.Errorf("%s sum for deleted project agentA = %d, want 0", mv, sum)
		}
	}
}

func TestFailedErasureCanBeRepeated_Integration(t *testing.T) {
	ctx := context.Background()
	s := openEmptyDatabase(t)
	if err := s.Migrate(); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Second)
	entry := func(message string) *LogRecord {
		return &LogRecord{ID: uuid.NewString(), ProjectID: "p", AgentID: "a", Timestamp: now, Level: "error", Type: "magento", Message: message, HTTPStatus: 500}
	}
	if err := s.Logs().InsertBatch(ctx, []*LogRecord{entry("for person-one"), entry("for person-two")}); err != nil {
		t.Fatal(err)
	}
	views := map[string]string{"logs_hourly_errors_mv": "count", "logs_daily_volume_mv": "total_count", "logs_http_stats_mv": "count"}

	// A summary that cannot be written stops the erasure part way.
	inner, quoted, err := innerTableName(ctx, s.db, "logs_daily_volume_mv")
	if err != nil || inner == "" {
		t.Fatalf("inner table: %q, %v", inner, err)
	}
	mustExec(t, s, "ALTER TABLE "+quoted+" ADD CONSTRAINT refuse CHECK 0")
	if _, err := s.Logs().DeleteByProjectText(ctx, "p", "person-one"); err == nil {
		t.Fatal("erasure succeeded although a summary cannot be written")
	}
	mustExec(t, s, "ALTER TABLE "+quoted+" DROP CONSTRAINT refuse")

	// Nothing is deleted while an earlier change of the table is still running.
	mustExec(t, s, "SYSTEM STOP MERGES logs")
	mustExec(t, s, "ALTER TABLE logs DELETE WHERE 0 SETTINGS mutations_sync = 0")
	if _, err := s.Logs().DeleteByProjectText(ctx, "p", "person-one"); !errors.Is(err, ErrLogsChanging) {
		t.Fatalf("erasure beside another change: %v", err)
	}
	mustExec(t, s, "SYSTEM START MERGES logs")
	mustExec(t, s, "ALTER TABLE logs DELETE WHERE 0 SETTINGS mutations_sync = 1")

	if n, err := s.Logs().CountByProjectText(ctx, "p", "person-one"); err != nil || n != 1 {
		t.Fatalf("preview = %d, %v; want 1", n, err)
	}

	if n, err := s.Logs().DeleteByProjectText(ctx, "p", "person-one"); err != nil || n != 1 {
		t.Fatalf("repeated erasure = %d, %v; want 1", n, err)
	}
	for view, column := range views {
		var sum uint64
		if err := s.db.QueryRowContext(ctx, "SELECT sum("+column+") FROM "+view+" WHERE agent_id = 'a'").Scan(&sum); err != nil || sum != 1 {
			t.Errorf("%s = %d, %v; want 1", view, sum, err)
		}
	}

	// Ids collected for one text are not deleted with the next.
	mustExec(t, s, "ALTER TABLE "+quoted+" ADD CONSTRAINT refuse CHECK 0")
	if err := s.Logs().InsertBatch(ctx, []*LogRecord{entry("for person-three")}); err == nil {
		t.Fatal("insert passed the constraint")
	}
	if _, err := s.Logs().DeleteByProjectText(ctx, "p", "person-two"); err == nil {
		t.Fatal("erasure succeeded although a summary cannot be written")
	}
	mustExec(t, s, "ALTER TABLE "+quoted+" DROP CONSTRAINT refuse")
	if n, err := s.Logs().DeleteByProjectText(ctx, "p", "person-three"); err != nil || n != 1 {
		t.Fatalf("erasure of another text = %d, %v; want 1", n, err)
	}
	if n, err := s.Logs().CountByProjectText(ctx, "p", "person-two"); err != nil || n != 1 {
		t.Fatalf("after it: person-two = %d, %v; want 1", n, err)
	}

	// The searched text is in no query or mutation that ClickHouse keeps.
	mustExec(t, s, "SYSTEM FLUSH LOGS")
	var logged uint64
	if err := s.db.QueryRowContext(ctx, "SELECT count() FROM system.query_log WHERE current_database = currentDatabase() AND position(query, 'needle') > 0").Scan(&logged); err != nil || logged == 0 {
		t.Fatalf("search queries in the log: %d, %v", logged, err)
	}
	for _, where := range []string{
		"system.query_log WHERE current_database = currentDatabase() AND position(query, concat('person', '-one')) > 0",
		"system.mutations WHERE database = currentDatabase() AND position(command, concat('person', '-one')) > 0",
	} {
		var kept uint64
		query := "SELECT count() FROM " + where
		if err := s.db.QueryRowContext(ctx, query).Scan(&kept); err != nil || kept != 0 {
			t.Errorf("searched text kept %d times in %s, %v", kept, where, err)
		}
	}
}

func TestFailingChangeIsNamedToTheOperator_Integration(t *testing.T) {
	t.Run("logs table", func(t *testing.T) { testFailingChange(t, "") })
	t.Run("summary table", func(t *testing.T) { testFailingChange(t, "logs_daily_volume_mv") })
}

// testFailingChange checks a failing change of the logs table, or of the table behind view.
func testFailingChange(t *testing.T, view string) {
	ctx := context.Background()
	s := openEmptyDatabase(t)
	if err := s.Migrate(); err != nil {
		t.Fatal(err)
	}
	entry := &LogRecord{ID: uuid.NewString(), ProjectID: "p", AgentID: "a", Timestamp: time.Now().UTC(), Level: "error", Type: "magento", Message: "for person-one"}
	if err := s.Logs().InsertBatch(ctx, []*LogRecord{entry}); err != nil {
		t.Fatal(err)
	}
	table, column := "logs", "project_id"
	if view != "" {
		_, quoted, err := innerTableName(ctx, s.db, view)
		if err != nil || quoted == "" {
			t.Fatalf("table behind %s = %q, %v", view, quoted, err)
		}
		table, column = quoted, "agent_id"
	}
	mustExec(t, s, "ALTER TABLE "+table+" DELETE WHERE throwIf("+column+" != '') SETTINGS mutations_sync = 0")
	deadline := time.Now().Add(time.Minute)
	for failed := 0; failed == 0; {
		if err := s.db.QueryRowContext(ctx, "SELECT toInt64(count()) FROM system.mutations WHERE database = currentDatabase() AND latest_fail_reason != ''").Scan(&failed); err != nil {
			t.Fatal(err)
		}
		if time.Now().After(deadline) {
			t.Fatal("the change has not failed")
		}
		time.Sleep(100 * time.Millisecond)
	}

	// An index build waiting behind it must not hide it.
	mustExec(t, s, "ALTER TABLE logs MATERIALIZE INDEX idx_message_lower SETTINGS mutations_sync = 0")

	var logged bytes.Buffer
	log.SetOutput(&logged)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	if _, err := s.Logs().DeleteByProjectText(ctx, "p", "person-one"); !errors.Is(err, ErrLogsStuck) {
		t.Fatalf("erasure beside a failing change: %v", err)
	}
	statement := regexp.MustCompile(`KILL MUTATION WHERE [^;]+'`).FindString(logged.String())
	if statement == "" || !strings.Contains(logged.String(), "throwIf") {
		t.Fatalf("the log does not name the change: %s", logged.String())
	}

	// The logged statement is enough to get erasures going again.
	mustExec(t, s, statement+" SYNC")
	mustExec(t, s, "ALTER TABLE logs MATERIALIZE INDEX idx_message_lower SETTINGS mutations_sync = 1")
	if n, err := s.Logs().DeleteByProjectText(ctx, "p", "person-one"); err != nil || n != 1 {
		t.Fatalf("erasure after it = %d, %v; want 1", n, err)
	}
}
