//go:build integration

package storage

import (
	"context"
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
