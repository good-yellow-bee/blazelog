package storage

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/google/uuid"
)

func TestOrderOf(t *testing.T) {
	tests := []struct {
		filter LogFilter
		want   string
	}{
		{LogFilter{}, "timestamp DESC, id DESC"},
		{LogFilter{OrderBy: "timestamp"}, "timestamp ASC, id ASC"},
		{LogFilter{OrderBy: "level", OrderDesc: true}, "level DESC, id DESC"},
		{LogFilter{OrderBy: "message; DROP TABLE logs"}, "timestamp ASC, id ASC"},
	}
	for _, tt := range tests {
		if got := orderOf(&tt.filter); got != tt.want {
			t.Errorf("orderOf(%q, desc=%v) = %q, want %q", tt.filter.OrderBy, tt.filter.OrderDesc, got, tt.want)
		}
	}
}

func TestReadError(t *testing.T) {
	tests := []struct {
		name     string
		err      error
		tooLarge bool
	}{
		{"query limit", &clickhouse.Exception{Code: 241, Message: "Memory limit (for query) exceeded"}, true},
		{"server limit", &clickhouse.Exception{Code: 241, Message: "Memory limit (total) exceeded"}, false},
		{"other exception", &clickhouse.Exception{Code: 62, Message: "Syntax error"}, false},
		{"other error", errors.New("connection refused"), false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := readError(fmt.Errorf("query: %w", tt.err))
			if errors.Is(got, ErrQueryTooLarge) != tt.tooLarge {
				t.Errorf("readError() = %v, want too large: %v", got, tt.tooLarge)
			}
			if !errors.Is(got, tt.err) {
				t.Errorf("readError() = %v, lost the cause", got)
			}
		})
	}
	if readError(nil) != nil {
		t.Error("readError(nil) should be nil")
	}
}

func TestCursor_RoundTrip(t *testing.T) {
	ts := time.Date(2026, 1, 2, 3, 4, 5, 678_000_000, time.UTC)
	id := "11111111-2222-3333-4444-555555555555"
	got, ok := parseCursor(formatCursor(ts, id))
	if !ok || !got.Timestamp.Equal(ts) || got.ID != id {
		t.Errorf("parseCursor() = %+v, %v", got, ok)
	}
	for _, invalid := range []string{"", formatCursor(ts, "not-a-uuid"), formatCursor(ts, "")} {
		if _, ok := parseCursor(invalid); ok {
			t.Errorf("parseCursor(%q) should fail", invalid)
		}
	}
}

func TestNormalizePage(t *testing.T) {
	tests := []struct {
		limit, offset         int
		wantLimit, wantOffset int
	}{
		{0, 0, 100, 0},
		{-5, -1, 100, 0},
		{25, -10, 25, 0},
		{50, 200, 50, 200},
	}
	for _, tt := range tests {
		gotLimit, gotOffset := normalizePage(tt.limit, tt.offset)
		if gotLimit != tt.wantLimit || gotOffset != tt.wantOffset {
			t.Errorf("normalizePage(%d, %d) = (%d, %d), want (%d, %d)",
				tt.limit, tt.offset, gotLimit, gotOffset, tt.wantLimit, tt.wantOffset)
		}
	}
}

func TestRead_WaitsForFreeSlot(t *testing.T) {
	repo := &clickhouseLogRepo{readSlots: make(chan struct{}, 1)}
	repo.readSlots <- struct{}{}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancel()
	if err := repo.read(ctx, "SELECT 1", nil, nil); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("err = %v, want context.DeadlineExceeded", err)
	}
}

func TestRead_AllReadsUseSlots(t *testing.T) {
	repo := &clickhouseLogRepo{} // no slot is ever free, and a direct use of the nil db would panic
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	reads := map[string]func() error{
		"Query":         func() error { _, err := repo.Query(ctx, &LogFilter{}); return err },
		"Count":         func() error { _, err := repo.Count(ctx, &LogFilter{}); return err },
		"GetByID":       func() error { _, err := repo.GetByID(ctx, uuid.Nil.String()); return err },
		"GetContext":    func() error { _, err := repo.GetContext(ctx, &ContextFilter{TargetID: uuid.Nil.String()}); return err },
		"GetErrorRates": func() error { _, err := repo.GetErrorRates(ctx, &AggregationFilter{}); return err },
		"GetTopSources": func() error { _, err := repo.GetTopSources(ctx, &AggregationFilter{}, 10); return err },
		"GetLogVolume":  func() error { _, err := repo.GetLogVolume(ctx, &AggregationFilter{}, "hour"); return err },
		"GetHTTPStats":  func() error { _, err := repo.GetHTTPStats(ctx, &AggregationFilter{}); return err },
	}
	for name, read := range reads {
		if err := read(); !errors.Is(err, context.Canceled) {
			t.Errorf("%s: err = %v, want context.Canceled", name, err)
		}
	}
}

func TestReadLimits_FitIntoSmallServer(t *testing.T) {
	if total := maxConcurrentReads * maxReadMemory; total > 2_000_000_000 {
		t.Errorf("all reads together may use %d bytes, want at most 2 GB", total)
	}
}

func TestBuildConditions(t *testing.T) {
	start := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	prewhere, where, _ := (&clickhouseLogRepo{}).buildConditions(&LogFilter{
		ProjectIDs:        []string{"shop-a", "shop-b"},
		IncludeUnassigned: true,
		StartTime:         start,
		EndTime:           start.Add(time.Hour),
		After:             &LogPosition{Timestamp: time.UnixMilli(1_700_000_000_123)},
		FilterSQL:         "level = ? OR level = ?",
		FilterArgs:        []any{"error", "fatal"},
	})

	bind := func(c clause) string {
		return fmt.Sprintf(strings.ReplaceAll(c.sql(""), "?", "%v"), c.args...)
	}
	if got, want := bind(prewhere), fmt.Sprintf("timestamp >= %v AND timestamp <= %v AND (project_id IN (shop-a, shop-b) OR project_id = '')", start, start.Add(time.Hour)); !strings.Contains(got, want) {
		t.Errorf("prewhere = %q, want %q", got, want)
	}
	for _, want := range []string{
		"(timestamp, id) > (fromUnixTimestamp64Milli(toInt64(1700000000123)), toUUID(00000000-0000-0000-0000-000000000000))",
		" AND (level = error OR level = fatal)",
	} {
		if got := bind(where); !strings.Contains(got, want) {
			t.Errorf("where = %q, want %q in it", got, want)
		}
	}

	_, where, _ = (&clickhouseLogRepo{}).buildConditions(&LogFilter{Levels: []string{"error", "fatal"}, Types: []string{"nginx"}})
	if got, want := bind(where), "level IN (error, fatal) AND type IN (nginx)"; !strings.Contains(got, want) {
		t.Errorf("where = %q, want %q", got, want)
	}
}
