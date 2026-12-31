//go:build integration

package storage

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestSearchQuerySettings_Integration(t *testing.T) {
	s := openEmptyDatabase(t)
	if err := s.Migrate(); err != nil {
		t.Fatal(err)
	}
	for _, filter := range []*LogFilter{
		{MessageContains: "sampletoken"},
		{MessageContains: "samplesubstring", SearchMode: SearchModeSubstring},
		{FilterSQL: "message = ?", FilterArgs: []any{"sampleexpression"}},
	} {
		if _, err := s.Logs().Query(t.Context(), filter); err != nil {
			t.Fatal(err)
		}
		if _, err := s.Logs().Count(t.Context(), filter); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.Logs().Query(t.Context(), &LogFilter{Source: "ordinarypage"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Logs().Count(t.Context(), &LogFilter{Source: "ordinarycount"}); err != nil {
		t.Fatal(err)
	}
	bad := &LogFilter{FilterSQL: "missing_column = ?", FilterArgs: []any{"sampleinvalid"}}
	if _, err := s.Logs().Query(t.Context(), bad); err == nil {
		t.Fatal("expected invalid expression to fail")
	}
	mustExec(t, s, "SYSTEM FLUSH LOGS")
	for _, term := range []string{"sampletoken", "samplesubstring", "sampleexpression", "sampleinvalid", "ordinarypage", "ordinarycount"} {
		var count uint64
		err := s.db.QueryRowContext(t.Context(), `SELECT count() FROM system.query_log
			WHERE current_database = currentDatabase() AND position(concat(query, exception), concat(?, ?)) > 0`,
			term[:4], term[4:]).Scan(&count)
		if err != nil {
			t.Fatal(err)
		}
		if (count > 0) != strings.HasPrefix(term, "ordinary") {
			t.Errorf("%s: unexpected query log count %d", term, count)
		}
	}
}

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

// A stop of the server ends a deletion at once, and the next server finishes it.
func TestInterruptedDeletionCanBeRepeated_Integration(t *testing.T) {
	for _, held := range []string{"logs", "logs_daily_volume_mv"} {
		t.Run("held at "+held, func(t *testing.T) { testInterruptedDeletion(t, held) })
	}
}

func testInterruptedDeletion(t *testing.T, held string) {
	ctx := context.Background()
	s := openEmptyDatabase(t)
	if err := s.Migrate(); err != nil {
		t.Fatal(err)
	}
	entry := func(message string) *LogRecord {
		return &LogRecord{ProjectID: "p", AgentID: "a", Timestamp: time.Now().UTC(), Level: "error", Type: "magento", Message: message}
	}
	stored := entry("for person-one")
	stored.ID = uuid.NewString()
	if err := s.Logs().InsertBatch(ctx, []*LogRecord{stored}); err != nil {
		t.Fatal(err)
	}
	table := held
	if held != "logs" {
		_, quoted, err := innerTableName(ctx, s.db, held)
		if err != nil || quoted == "" {
			t.Fatalf("table behind %s = %q, %v", held, quoted, err)
		}
		table = quoted
	}
	mustExec(t, s, "SYSTEM STOP MERGES "+table)

	deleted := make(chan error, 1)
	go func() {
		_, err := s.Logs().DeleteByProjectText(ctx, "p", "person-one")
		deleted <- err
	}()
	for deadline, running := time.Now().Add(time.Minute), 0; running == 0; time.Sleep(100 * time.Millisecond) {
		if err := s.db.QueryRowContext(ctx, "SELECT toInt64(count()) FROM system.mutations WHERE database = currentDatabase() AND table = ? AND NOT is_done",
			strings.Trim(table, "`")).Scan(&running); err != nil {
			t.Fatal(err)
		}
		if time.Now().After(deadline) {
			t.Fatal("the deletion has not started to change a table")
		}
	}
	// An entry of an agent that does not resend: the flush at the stop waits for the deletion.
	buffer := NewLogBuffer(s.Logs(), &LogBufferConfig{FlushInterval: time.Hour})
	if err := <-buffer.AddBatch([]*LogRecord{entry("new")}); err != nil {
		t.Fatal(err)
	}

	closed := make(chan error, 1)
	go func() { closed <- buffer.Close() }()
	select {
	case err := <-closed:
		t.Fatalf("the buffer was flushed beside the deletion: %v", err)
	case <-time.After(200 * time.Millisecond):
	}

	s.InterruptDeletions()
	select {
	case err := <-deleted:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("interrupted deletion: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the deletion goes on after the interruption")
	}
	select {
	case err := <-closed:
		if err != nil {
			t.Fatalf("flush at the stop: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the buffer is not flushed after the interruption")
	}
	if _, err := s.Logs().DeleteByProjectText(ctx, "p", "person-one"); !errors.Is(err, context.Canceled) {
		t.Fatalf("deletion after the interruption: %v", err)
	}

	next := NewClickHouseStorage(s.config)
	if err := next.Open(); err != nil {
		t.Fatal(err)
	}
	defer next.Close()
	mustExec(t, s, "SYSTEM START MERGES "+table)
	var err error
	for deadline := time.Now().Add(time.Minute); ; time.Sleep(100 * time.Millisecond) {
		if _, err = next.Logs().DeleteByProjectText(ctx, "p", "person-one"); !errors.Is(err, ErrLogsChanging) || time.Now().After(deadline) {
			break
		}
	}
	if err != nil {
		t.Fatalf("repeated deletion: %v", err)
	}
	if rows, _ := rowCount(t, next); rows != 1 {
		t.Errorf("%d entries left, want the new one only", rows)
	}
	var sum uint64
	if err := next.db.QueryRowContext(ctx, "SELECT sum(total_count) FROM logs_daily_volume_mv").Scan(&sum); err != nil || sum != 1 {
		t.Errorf("daily summary = %d, %v; want 1", sum, err)
	}
}

func TestRunningSummaryChangeRefusesDeletion_Integration(t *testing.T) {
	ctx := context.Background()
	s := openEmptyDatabase(t)
	if err := s.Migrate(); err != nil {
		t.Fatal(err)
	}
	entry := &LogRecord{ID: uuid.NewString(), ProjectID: "p", AgentID: "a", Timestamp: time.Now().UTC(), Level: "error", Type: "magento", Message: "for person-one"}
	if err := s.Logs().InsertBatch(ctx, []*LogRecord{entry}); err != nil {
		t.Fatal(err)
	}
	_, quoted, err := innerTableName(ctx, s.db, "logs_daily_volume_mv")
	if err != nil || quoted == "" {
		t.Fatalf("table behind the view = %q, %v", quoted, err)
	}
	mustExec(t, s, "SYSTEM STOP MERGES "+quoted)
	mustExec(t, s, "ALTER TABLE "+quoted+" DELETE WHERE 0 SETTINGS mutations_sync = 0")

	if _, err := s.Logs().DeleteByProjectText(ctx, "p", "person-one"); !errors.Is(err, ErrLogsChanging) {
		t.Fatalf("erasure beside a change of a summary table: %v", err)
	}
	if rows, _ := rowCount(t, s); rows != 1 {
		t.Errorf("%d entries left, want 1", rows)
	}
}

// An interrupted insert ends in ClickHouse too, so the flush at the stop does not wait for it.
func TestInterruptedInsertDoesNotHoldTheFlush_Integration(t *testing.T) {
	ctx := context.Background()
	s := openEmptyDatabase(t)
	if err := s.Migrate(); err != nil {
		t.Fatal(err)
	}
	mustExec(t, s, "CREATE TABLE slow (n UInt8) ENGINE = MergeTree ORDER BY n")

	inserted := make(chan error, 1)
	go func() {
		s.logs.insertMu.Lock()
		defer s.logs.insertMu.Unlock()
		inserted <- s.logs.insertSelect(ctx, "INSERT INTO slow SELECT sleepEachRow(1) FROM numbers(60) SETTINGS max_block_size = 1")
	}()
	for deadline, running := time.Now().Add(time.Minute), 0; running == 0; time.Sleep(100 * time.Millisecond) {
		if err := s.db.QueryRowContext(ctx, "SELECT toInt64(count()) FROM system.processes WHERE startsWith(query_id, ?) AND current_database = currentDatabase()", insertQueryPrefix).Scan(&running); err != nil {
			t.Fatal(err)
		}
		if time.Now().After(deadline) {
			t.Fatal("the insert has not started")
		}
	}

	s.InterruptDeletions()
	if err := <-inserted; !errors.Is(err, context.Canceled) {
		t.Fatalf("interrupted insert: %v", err)
	}
	limited, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	entry := &LogRecord{ID: uuid.NewString(), ProjectID: "p", AgentID: "a", Timestamp: time.Now().UTC(), Message: "new"}
	if err := s.Logs().InsertBatch(limited, []*LogRecord{entry}); err != nil {
		t.Fatalf("insert after the interruption: %v", err)
	}
}

func TestDeleteByProjectText_JSONFieldsAndNullMaps_Integration(t *testing.T) {
	ctx := context.Background()
	s := openEmptyDatabase(t)
	if err := s.Migrate(); err != nil {
		t.Fatal(err)
	}

	now := time.Now().UTC().Truncate(time.Second)
	rowLabel := &LogRecord{
		ID: uuid.NewString(), ProjectID: "proj-a", AgentID: "a", Timestamp: now,
		Level: "error", Message: "ordinary-1", Raw: "ordinary-1",
		Labels: map[string]string{"shop": "A&B"},
	}
	rowField := &LogRecord{
		ID: uuid.NewString(), ProjectID: "proj-a", AgentID: "a", Timestamp: now,
		Level: "error", Message: "ordinary-2", Raw: "ordinary-2",
		Fields: map[string]interface{}{"meta": map[string]interface{}{"user": `DOMAIN\name`}},
	}
	rowNoMaps := &LogRecord{
		ID: uuid.NewString(), ProjectID: "proj-a", AgentID: "a", Timestamp: now,
		Level: "error", Message: "ordinary-3", Raw: "ordinary-3",
	}
	rowLiteralNull := &LogRecord{
		ID: uuid.NewString(), ProjectID: "proj-a", AgentID: "a", Timestamp: now,
		Level: "error", Message: "null", Raw: "null",
	}
	rowOtherProj := &LogRecord{
		ID: uuid.NewString(), ProjectID: "proj-b", AgentID: "b", Timestamp: now,
		Level: "error", Message: "null", Raw: "null",
		Labels: map[string]string{"shop": "A&B"},
		Fields: map[string]interface{}{"user": `DOMAIN\name`},
	}

	if err := s.Logs().InsertBatch(ctx, []*LogRecord{rowLabel, rowField, rowNoMaps, rowLiteralNull, rowOtherProj}); err != nil {
		t.Fatalf("InsertBatch: %v", err)
	}

	// 1. Label containing '&' (JSON-escaped as \u0026)
	if cnt, err := s.Logs().CountByProjectText(ctx, "proj-a", "A&B"); err != nil || cnt != 1 {
		t.Fatalf("CountByProjectText(A&B) = %d, %v; want 1", cnt, err)
	}
	if del, err := s.Logs().DeleteByProjectText(ctx, "proj-a", "A&B"); err != nil || del != 1 {
		t.Fatalf("DeleteByProjectText(A&B) = %d, %v; want 1", del, err)
	}

	// 2. Nested field containing backslash (JSON-escaped as \\)
	if cnt, err := s.Logs().CountByProjectText(ctx, "proj-a", `DOMAIN\name`); err != nil || cnt != 1 {
		t.Fatalf("CountByProjectText(DOMAIN\\name) = %d, %v; want 1", cnt, err)
	}
	if del, err := s.Logs().DeleteByProjectText(ctx, "proj-a", `DOMAIN\name`); err != nil || del != 1 {
		t.Fatalf("DeleteByProjectText(DOMAIN\\name) = %d, %v; want 1", del, err)
	}

	// 3. Searching "null" must match only the literal message "null", not missing maps.
	if cnt, err := s.Logs().CountByProjectText(ctx, "proj-a", "null"); err != nil || cnt != 1 {
		t.Fatalf("CountByProjectText(null) = %d, %v; want 1", cnt, err)
	}
	if del, err := s.Logs().DeleteByProjectText(ctx, "proj-a", "null"); err != nil || del != 1 {
		t.Fatalf("DeleteByProjectText(null) = %d, %v; want 1", del, err)
	}

	// Verify what stays: rowNoMaps in proj-a and rowOtherProj in proj-b.
	if cnt, err := s.Logs().CountByProject(ctx, "proj-a"); err != nil || cnt != 1 {
		t.Fatalf("proj-a remaining = %d, %v; want 1", cnt, err)
	}
	if got, err := s.Logs().GetByID(ctx, rowNoMaps.ID); err != nil || got == nil {
		t.Fatalf("rowNoMaps should survive, got %v, %v", got, err)
	}
	if got, err := s.Logs().GetByID(ctx, rowOtherProj.ID); err != nil || got == nil {
		t.Fatalf("rowOtherProj should survive, got %v, %v", got, err)
	}
}

func TestDeleteByProjectText_RefusesWithoutMutationsGrant_Integration(t *testing.T) {
	ctx := context.Background()
	s := openEmptyDatabase(t)
	if err := s.Migrate(); err != nil {
		t.Fatal(err)
	}

	now := time.Now().UTC().Truncate(time.Second)
	rowDelete := &LogRecord{ID: uuid.NewString(), ProjectID: "p", AgentID: "a", Timestamp: now, Level: "error", Message: "for person-one"}
	rowKeep := &LogRecord{ID: uuid.NewString(), ProjectID: "p", AgentID: "a", Timestamp: now, Level: "error", Message: "for person-two"}
	if err := s.Logs().InsertBatch(ctx, []*LogRecord{rowDelete, rowKeep}); err != nil {
		t.Fatal(err)
	}

	user := "mut_limited_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	mustExec(t, s, "CREATE USER "+user+" IDENTIFIED WITH no_password")
	t.Cleanup(func() {
		mustExec(t, s, "DROP USER IF EXISTS "+user)
	})
	mustExec(t, s, "GRANT ALL ON "+s.config.Database+".* TO "+user)

	mustExec(t, s, "SYSTEM STOP MERGES logs")
	t.Cleanup(func() {
		_, _ = s.db.Exec("SYSTEM START MERGES logs")
	})

	firstDone := make(chan error, 1)
	go func() {
		_, err := s.Logs().DeleteByProjectText(ctx, "p", "person-one")
		firstDone <- err
	}()
	for deadline, running := time.Now().Add(time.Minute), 0; running == 0; time.Sleep(100 * time.Millisecond) {
		if err := s.db.QueryRowContext(ctx, "SELECT toInt64(count()) FROM system.mutations WHERE database = currentDatabase() AND table = 'logs' AND NOT is_done").Scan(&running); err != nil {
			t.Fatal(err)
		}
		if time.Now().After(deadline) {
			t.Fatal("first deletion mutation did not start")
		}
	}

	cfg := *s.config
	cfg.Username = user
	cfg.Password = ""
	limited := NewClickHouseStorage(&cfg)
	if err := limited.Open(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = limited.Close() })

	_, secondErr := limited.Logs().DeleteByProjectText(ctx, "p", "no-such-text")

	var staged int64
	if err := s.db.QueryRowContext(ctx, "SELECT count() FROM erasure_ids").Scan(&staged); err != nil {
		t.Fatal(err)
	}

	mustExec(t, s, "SYSTEM START MERGES logs")
	if err := <-firstDone; err != nil {
		t.Fatalf("first deletion failed: %v", err)
	}

	if !errors.Is(secondErr, ErrMutationsUnreadable) {
		t.Fatalf("second deletion = %v (staged ids left=%d); want ErrMutationsUnreadable", secondErr, staged)
	}
	if staged != 1 {
		t.Fatalf("erasure_ids count = %d, want 1 (must not truncate before checking mutations)", staged)
	}
	if got, err := s.Logs().GetByID(ctx, rowDelete.ID); err != nil || got != nil {
		t.Fatalf("rowDelete should be gone, got %v, %v", got, err)
	}
	if got, err := s.Logs().GetByID(ctx, rowKeep.ID); err != nil || got == nil {
		t.Fatalf("rowKeep should survive, got %v, %v", got, err)
	}
}

func TestRebuildSummaryViews_SingleStatementPerView_Integration(t *testing.T) {
	ctx := context.Background()
	s := openEmptyDatabase(t)
	if err := s.Migrate(); err != nil {
		t.Fatal(err)
	}

	now := time.Now().UTC().Truncate(time.Hour)
	var records []*LogRecord
	const numAgents = 5
	for i := 0; i < numAgents; i++ {
		agent := fmt.Sprintf("agent-%d", i)
		// One matching entry to erase and one surviving entry per agent.
		records = append(records,
			&LogRecord{ID: uuid.NewString(), ProjectID: "p", AgentID: agent, Timestamp: now, Level: "error", Type: "magento", Message: "erase-me", HTTPStatus: 500},
			&LogRecord{ID: uuid.NewString(), ProjectID: "p", AgentID: agent, Timestamp: now, Level: "error", Type: "magento", Message: "keep-me", HTTPStatus: 500},
		)
	}
	if err := s.Logs().InsertBatch(ctx, records); err != nil {
		t.Fatal(err)
	}

	mustExec(t, s, "SYSTEM FLUSH LOGS")
	var beforeStmts uint64
	if err := s.db.QueryRowContext(ctx, `SELECT count() FROM system.query_log
		WHERE current_database = currentDatabase() AND type = 'QueryFinish'
		  AND query_kind IN ('Alter', 'Insert') AND position(query, '.inner_id.') > 0`).Scan(&beforeStmts); err != nil {
		t.Fatal(err)
	}

	deleted, err := s.Logs().DeleteByProjectText(ctx, "p", "erase-me")
	if err != nil || deleted != numAgents {
		t.Fatalf("DeleteByProjectText = %d, %v; want %d", deleted, err, numAgents)
	}

	mustExec(t, s, "SYSTEM FLUSH LOGS")
	var afterStmts uint64
	if err := s.db.QueryRowContext(ctx, `SELECT count() FROM system.query_log
		WHERE current_database = currentDatabase() AND type = 'QueryFinish'
		  AND query_kind IN ('Alter', 'Insert') AND position(query, '.inner_id.') > 0`).Scan(&afterStmts); err != nil {
		t.Fatal(err)
	}

	// 3 summary views x (1 delete + 1 insert) = 6 statements regardless of agent count.
	if got := afterStmts - beforeStmts; got != 6 {
		t.Fatalf("summary rebuild ran %d statements for %d agents, want 6", got, numAgents)
	}

	// Verify each summary view matches the surviving 1 entry per agent.
	for view, col := range map[string]string{
		"logs_hourly_errors_mv": "count",
		"logs_daily_volume_mv":  "total_count",
		"logs_http_stats_mv":    "count",
	} {
		var total uint64
		if err := s.db.QueryRowContext(ctx, "SELECT sum("+col+") FROM "+view).Scan(&total); err != nil {
			t.Fatalf("query %s: %v", view, err)
		}
		if total != numAgents {
			t.Errorf("%s total = %d, want %d", view, total, numAgents)
		}
	}
}

func TestDeleteProjectQueuedBatches_Integration(t *testing.T) {
	s := openEmptyDatabase(t)
	if err := s.Migrate(); err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	buffer := NewLogBuffer(s.Logs(), &LogBufferConfig{FlushInterval: time.Hour})
	defer buffer.Close()
	batch := recordsAt(time.Now(), time.Millisecond, 3)
	batch[1].ProjectID = "other"
	ack := buffer.AddBatch(batch)
	var waiting chan error
	n, err := s.logs.DeleteProject(ctx, "p", func() error {
		if s.logs.insertMu.TryLock() {
			s.logs.insertMu.Unlock()
			t.Error("record removal must hold the insert lock")
		}
		waiting = make(chan error, 1)
		entry := recordsAt(time.Now(), 0, 1)
		started := make(chan struct{})
		go func() {
			close(started)
			waiting <- s.Logs().InsertBatch(ctx, entry)
		}()
		<-started
		pendingResult(t, waiting)
		return nil
	})
	if err != nil || n != 0 {
		t.Fatalf("deleted %d, %v, want 0", n, err)
	}
	if waiting == nil {
		t.Fatal("project record was not removed")
	}
	if err := result(t, waiting); err != nil {
		t.Fatal(err)
	}
	if err := buffer.flush(1); err != nil {
		t.Fatal(err)
	}
	if err := result(t, ack); err != nil {
		t.Fatal(err)
	}
	for id, want := range map[string]int64{"p": 0, "other": 1} {
		if got, err := s.Logs().CountByProject(ctx, id); err != nil || got != want {
			t.Errorf("%s count = %d, %v, want %d", id, got, err, want)
		}
	}
}

func TestDeleteProjectRetry_Integration(t *testing.T) {
	s := openEmptyDatabase(t)
	if err := s.Migrate(); err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	removeErr := errors.New("record unavailable")
	for _, failure := range []error{removeErr, nil} {
		if err := s.Logs().InsertBatch(ctx, recordsAt(time.Now(), 0, 1)); err != nil {
			t.Fatal(err)
		}
		n, err := s.logs.DeleteProject(ctx, "p", func() error { return failure })
		if n != 1 || !errors.Is(err, failure) {
			t.Fatalf("deleted %d, %v, want 1, %v", n, err, failure)
		}
	}
	if err := s.Logs().InsertBatch(ctx, recordsAt(time.Now(), 0, 1)); err != nil {
		t.Fatal(err)
	}
	if n, err := s.Logs().CountByProject(ctx, "p"); err != nil || n != 0 {
		t.Fatalf("remaining %d, %v", n, err)
	}
}

func TestRebuildSummaryViewsAcrossMonths_Integration(t *testing.T) {
	s := openEmptyDatabase(t)
	if err := s.Migrate(); err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	const months = 101
	now := time.Now().UTC()
	batch := make([]*LogRecord, 0, 2*months)
	for i := range months {
		at := time.Date(now.Year(), now.Month()-time.Month(i), 1, 0, 0, 0, 0, time.UTC)
		pair := recordsAt(at, 0, 2)
		pair[1].ProjectID = "other"
		pair[0].HTTPStatus, pair[1].HTTPStatus = 200, 200
		batch = append(batch, pair...)
	}
	if err := s.Logs().InsertBatch(ctx, batch); err != nil {
		t.Fatal(err)
	}
	if n, err := s.Logs().DeleteByProject(ctx, "p"); err != nil || n != months {
		t.Fatalf("deleted %d, %v, want %d", n, err, months)
	}
	for _, query := range []string{
		"SELECT sum(count) FROM logs_hourly_errors_mv",
		"SELECT sum(total_count) FROM logs_daily_volume_mv",
		"SELECT sum(count) FROM logs_http_stats_mv",
	} {
		var n uint64
		if err := s.db.QueryRow(query).Scan(&n); err != nil || n != months {
			t.Errorf("%s = %d, %v, want %d", query, n, err, months)
		}
	}
}
