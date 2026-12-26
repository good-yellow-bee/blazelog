package storage

import (
	"bytes"
	"context"
	"log"
	"os"
	"strings"
	"testing"
	"time"
)

func TestParseTTLDays(t *testing.T) {
	cases := []struct {
		query string
		want  int
	}{
		{"CREATE TABLE blazelog.logs (...) TTL _date + toIntervalDay(30) DELETE", 30},
		{"CREATE TABLE blazelog.logs (...) TTL _date + INTERVAL 30 DAY DELETE", 30},
		{"CREATE TABLE blazelog.logs (...) TTL _date + INTERVAL 7 DAY DELETE SETTINGS index_granularity = 8192", 7},
		{"CREATE TABLE blazelog.logs (...) TTL _date + INTERVAL 99 DAY DELETE", 99},
		{"CREATE TABLE blazelog.logs (...) ENGINE = MergeTree()", 0},
	}
	for _, tc := range cases {
		if got := parseTTLDays(tc.query); got != tc.want {
			t.Errorf("parseTTLDays(%q) = %d, want %d", tc.query, got, tc.want)
		}
	}
}

func TestClickHouseRepoValidationGuards(t *testing.T) {
	repo := &clickhouseLogRepo{}
	ctx := context.Background()

	if _, err := repo.CountByProject(ctx, ""); err == nil {
		t.Error("CountByProject with empty projectID should fail")
	}
	if _, err := repo.DeleteByProject(ctx, ""); err == nil {
		t.Error("DeleteByProject with empty projectID should fail")
	}
	if _, err := repo.CountByProjectText(ctx, "", "abc"); err == nil {
		t.Error("CountByProjectText with empty projectID should fail")
	}
	if _, err := repo.CountByProjectText(ctx, "proj-1", "   "); err == nil {
		t.Error("CountByProjectText with blank text should fail")
	}
	if _, err := repo.DeleteByProjectText(ctx, "", "abc"); err == nil {
		t.Error("DeleteByProjectText with empty projectID should fail")
	}
	if _, err := repo.DeleteByProjectText(ctx, "proj-1", ""); err == nil {
		t.Error("DeleteByProjectText with empty text should fail")
	}
}

func TestStuckMutationMessage_IncludesRematerializeForIndex(t *testing.T) {
	msg := stuckMutationMessage("blazelog", "logs", "m1", "MATERIALIZE INDEX idx_message_lower", "disk full")
	if !strings.Contains(msg, "ALTER TABLE logs MATERIALIZE INDEX idx_message_lower") {
		t.Errorf("index build message missing rematerialize instruction: %s", msg)
	}
	if !strings.Contains(msg, "KILL MUTATION WHERE database = 'blazelog' AND table = 'logs' AND mutation_id = 'm1'") {
		t.Errorf("index build message missing KILL MUTATION: %s", msg)
	}

	delMsg := stuckMutationMessage("blazelog", "logs", "m2", "DELETE WHERE project_id = 'p'", "disk full")
	if strings.Contains(delMsg, "MATERIALIZE INDEX") {
		t.Errorf("non-index mutation should not include MATERIALIZE INDEX instruction: %s", delMsg)
	}
}

func TestClickHouseOpen_WarnsOnMultipleAddresses(t *testing.T) {
	var buf bytes.Buffer
	log.SetOutput(&buf)
	defer log.SetOutput(os.Stderr)

	s := NewClickHouseStorage(&ClickHouseConfig{
		Addresses:   []string{"127.0.0.1:1", "127.0.0.1:2"},
		DialTimeout: 50 * time.Millisecond,
	})
	_ = s.Open()

	if !strings.Contains(buf.String(), "clickhouse.addresses has 2 entries") {
		t.Errorf("expected multi-address warning in log, got: %q", buf.String())
	}
}
