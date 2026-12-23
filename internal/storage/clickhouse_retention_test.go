package storage

import (
	"context"
	"testing"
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
