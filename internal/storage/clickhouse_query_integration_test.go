//go:build integration

package storage

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

func insertAt(t *testing.T, store *ClickHouseStorage, timestamps ...time.Time) []*LogRecord {
	t.Helper()
	entries := make([]*LogRecord, len(timestamps))
	for i, ts := range timestamps {
		entries[i] = &LogRecord{
			ID:        uuid.NewString(),
			Timestamp: ts,
			Level:     []string{"error", "fatal"}[i%2],
			Message:   fmt.Sprintf("entry %d", i),
			Source:    "test",
			Type:      "magento",
			AgentID:   "test-agent",
		}
	}
	if err := store.Logs().InsertBatch(context.Background(), entries); err != nil {
		t.Fatalf("insert: %v", err)
	}
	return entries
}

func assertEachOnce(t *testing.T, want, got []*LogRecord) {
	t.Helper()
	seen := make(map[string]int)
	for _, entry := range got {
		seen[entry.ID]++
	}
	missing := 0
	for _, entry := range want {
		if seen[entry.ID] == 0 {
			missing++
		}
	}
	if missing > 0 || len(got) != len(want) {
		t.Errorf("got %d entries (%d distinct), want %d; %d missing", len(got), len(seen), len(want), missing)
	}
}

func idsInOrder(t *testing.T, store *ClickHouseStorage, orderBy string, desc bool) []string {
	t.Helper()
	direction := "ASC"
	if desc {
		direction = "DESC"
	}
	var ids []string
	query := fmt.Sprintf("SELECT arrayMap(x -> toString(x), groupArray(id)) FROM (SELECT id FROM logs ORDER BY %s %s, id %s)", orderBy, direction, direction)
	if err := store.db.QueryRow(query).Scan(&ids); err != nil {
		t.Fatalf("ids in order: %v", err)
	}
	return ids
}

func TestClickHouseStorage_Query_PagesReturnEachEntryOnce_Integration(t *testing.T) {
	store, cleanup := setupClickHouseTest(t)
	defer cleanup()

	second := time.Now().UTC().Truncate(time.Second).Add(-time.Minute)
	want := insertAt(t, store, slices.Repeat([]time.Time{second}, 5000)...)

	for _, orderBy := range []string{"timestamp", "level"} {
		for _, desc := range []bool{true, false} {
			for _, perPage := range []int{1000, 70} {
				t.Run(fmt.Sprintf("%s desc=%v per_page=%d", orderBy, desc, perPage), func(t *testing.T) {
					var got []*LogRecord
					for page := 0; ; page++ {
						result, err := store.Logs().Query(context.Background(), &LogFilter{
							StartTime: second.Add(-time.Hour),
							EndTime:   second.Add(time.Hour),
							Levels:    []string{"error", "fatal"},
							OrderBy:   orderBy,
							OrderDesc: desc,
							Limit:     perPage,
							Offset:    page * perPage,
						})
						if err != nil {
							t.Fatalf("page %d: %v", page, err)
						}
						if result.Total != 5000 {
							t.Fatalf("page %d: total = %d, want 5000", page, result.Total)
						}
						got = append(got, result.Entries...)
						if len(result.Entries) < perPage || !result.HasMore {
							break
						}
					}
					assertEachOnce(t, want, got)

					ordered := make([]string, len(got))
					for i, entry := range got {
						ordered[i] = entry.ID
					}
					if !slices.Equal(ordered, idsInOrder(t, store, orderBy, desc)) {
						t.Error("pages are not in the requested order")
					}
				})
			}
		}
	}
}

func TestClickHouseStorage_Query_RepeatedRowsHideNoEntry_Integration(t *testing.T) {
	store, cleanup := setupClickHouseTest(t)
	defer cleanup()

	second := time.Now().UTC().Truncate(time.Second).Add(-time.Minute)
	entries := insertAt(t, store, slices.Repeat([]time.Time{second}, 20)...)
	if err := store.Logs().InsertBatch(context.Background(), []*LogRecord{entries[4], entries[9], entries[9]}); err != nil {
		t.Fatalf("insert: %v", err)
	}

	for perPage := 1; perPage <= 23; perPage++ {
		seen := make(map[string]bool)
		for page := range 24 {
			result, err := store.Logs().Query(context.Background(), &LogFilter{
				OrderBy: "timestamp",
				Limit:   perPage,
				Offset:  page * perPage,
			})
			if err != nil {
				t.Fatalf("query: %v", err)
			}
			for _, entry := range result.Entries {
				seen[entry.ID] = true
			}
			if len(result.Entries) < perPage {
				break
			}
		}
		if len(seen) != len(entries) {
			t.Errorf("per_page=%d: %d distinct entries, want %d", perPage, len(seen), len(entries))
		}
	}
}

func TestClickHouseStorage_Query_FullPagesDuringInserts_Integration(t *testing.T) {
	store, cleanup := setupClickHouseTest(t)
	defer cleanup()

	insertAt(t, store, slices.Repeat([]time.Time{time.Now().Add(-time.Minute)}, 500)...)

	stop, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		for {
			select {
			case <-stop:
				return
			default:
				insertAt(t, store, slices.Repeat([]time.Time{time.Now()}, 50)...)
			}
		}
	}()
	defer func() { close(stop); <-done }()

	for i := range 300 {
		result, err := store.Logs().Query(context.Background(), &LogFilter{Limit: 100})
		if err != nil {
			t.Fatalf("query: %v", err)
		}
		if len(result.Entries) != 100 || !result.HasMore {
			t.Fatalf("query %d: %d entries, more=%v, want a full page of 100 and more", i, len(result.Entries), result.HasMore)
		}
	}
}

func TestClickHouseStorage_Query_FilterRunsOnce_Integration(t *testing.T) {
	store, cleanup := setupClickHouseTest(t)
	defer cleanup()

	insertAt(t, store, slices.Repeat([]time.Time{time.Now().Add(-time.Minute)}, 500)...)

	// Like now(), rand() differs from one query to the next.
	result, err := store.Logs().Query(context.Background(), &LogFilter{FilterSQL: "rand(message) % 2 = 0", Limit: 100})
	if err != nil {
		t.Fatalf("query: %v", err)
	}
	if len(result.Entries) != 100 {
		t.Errorf("got %d entries, want a full page of 100", len(result.Entries))
	}
}

func TestClickHouseStorage_Query_SameKeyInOtherProject_Integration(t *testing.T) {
	store, cleanup := setupClickHouseTest(t)
	defer cleanup()

	id, ts := uuid.NewString(), time.Now().Add(-time.Minute)
	if err := store.Logs().InsertBatch(context.Background(), []*LogRecord{
		{ID: id, Timestamp: ts, ProjectID: "shop-a", Message: "a"},
		{ID: id, Timestamp: ts, ProjectID: "shop-b", Message: "b"},
	}); err != nil {
		t.Fatalf("insert: %v", err)
	}

	for project, message := range map[string]string{"shop-a": "a", "shop-b": "b"} {
		result, err := store.Logs().Query(context.Background(), &LogFilter{ProjectID: project, Offset: -1})
		if err != nil {
			t.Fatalf("query: %v", err)
		}
		if len(result.Entries) != 1 || result.Entries[0].Message != message || result.Total != 1 {
			t.Errorf("%s: got %d entries (total %d), want 1 entry with total 1", project, len(result.Entries), result.Total)
		}
	}

	pastEnd, err := store.Logs().Query(context.Background(), &LogFilter{ProjectID: "shop-a", Limit: 10, Offset: 100})
	if err != nil {
		t.Fatalf("past-end query: %v", err)
	}
	if len(pastEnd.Entries) != 0 || pastEnd.Total != 1 || pastEnd.HasMore {
		t.Errorf("past-end: entries=%d total=%d hasMore=%v, want 0, 1, false", len(pastEnd.Entries), pastEnd.Total, pastEnd.HasMore)
	}
}

func TestClickHouseStorage_Query_AfterContinuesInsideMillisecond_Integration(t *testing.T) {
	store, cleanup := setupClickHouseTest(t)
	defer cleanup()

	second := time.Now().UTC().Truncate(time.Second).Add(-time.Minute)
	timestamps := slices.Repeat([]time.Time{second.Add(300 * time.Millisecond)}, 250)
	timestamps = append(timestamps, slices.Repeat([]time.Time{second.Add(301 * time.Millisecond)}, 250)...)
	want := insertAt(t, store, timestamps...)
	insertAt(t, store, second.Add(299*time.Millisecond))

	position := LogPosition{Timestamp: second.Add(300 * time.Millisecond)}
	var got []*LogRecord
	for range 10 {
		result, err := store.Logs().Query(context.Background(), &LogFilter{
			StartTime: position.Timestamp,
			EndTime:   time.Now(),
			After:     &position,
			OrderBy:   "timestamp",
			Limit:     100,
		})
		if err != nil {
			t.Fatalf("query: %v", err)
		}
		if len(result.Entries) == 0 {
			break
		}
		got = append(got, result.Entries...)
		last := result.Entries[len(result.Entries)-1]
		position = LogPosition{Timestamp: last.Timestamp, ID: last.ID}
	}
	assertEachOnce(t, want, got)
}

func TestClickHouseStorage_GetContext_PagesInsideSecond_Integration(t *testing.T) {
	store, cleanup := setupClickHouseTest(t)
	defer cleanup()

	second := time.Now().UTC().Truncate(time.Second).Add(-time.Minute)
	var timestamps []time.Time
	for i := range 90 {
		timestamps = append(timestamps, second.Add(time.Duration(i/3)*time.Millisecond))
	}
	entries := insertAt(t, store, timestamps...)
	anchor := entries[45]

	filter := &ContextFilter{
		TargetID:  anchor.ID,
		AgentID:   anchor.AgentID,
		Timestamp: anchor.Timestamp,
		Before:    10,
		After:     10,
	}
	got := []*LogRecord{anchor}
	for range 20 {
		result, err := store.Logs().GetContext(context.Background(), filter)
		if err != nil {
			t.Fatalf("get context: %v", err)
		}
		for _, entry := range result.Before {
			if entry.Timestamp.After(anchor.Timestamp) {
				t.Errorf("entry before the anchor has a later time: %v", entry.Timestamp)
			}
		}
		for _, entry := range result.After {
			if entry.Timestamp.Before(anchor.Timestamp) {
				t.Errorf("entry after the anchor has an earlier time: %v", entry.Timestamp)
			}
		}
		got = append(append(got, result.Before...), result.After...)
		if !result.HasMoreBefore {
			filter.Before = 0
		}
		if !result.HasMoreAfter {
			filter.After = 0
		}
		if filter.Before == 0 && filter.After == 0 {
			break
		}
		filter.BeforeCursor, filter.AfterCursor = result.BeforeCursor, result.AfterCursor
	}
	assertEachOnce(t, entries, got)
}

func TestClickHouseStorage_Query_LargeEntries_Integration(t *testing.T) {
	store, cleanup := setupClickHouseTest(t)
	defer cleanup()

	now := time.Now().UTC().Truncate(time.Second)
	large := strings.Repeat("0123456789abcdef", 4096)
	for batch := range 10 {
		entries := make([]*LogRecord, 100)
		for i := range entries {
			entries[i] = &LogRecord{
				Timestamp: now.Add(-time.Duration(batch) * time.Second),
				Level:     "error",
				Message:   large,
				Raw:       large,
				Fields:    map[string]interface{}{"trace": large},
			}
		}
		if err := store.Logs().InsertBatch(context.Background(), entries); err != nil {
			t.Fatalf("insert: %v", err)
		}
	}

	result, err := store.Logs().Query(context.Background(), &LogFilter{Limit: 1000})
	if err != nil {
		t.Fatalf("query: %v", err)
	}
	if len(result.Entries) != 1000 {
		t.Fatalf("got %d entries, want 1000", len(result.Entries))
	}
	if result.Entries[0].Raw != "" {
		t.Error("the raw line was read, though no reader shows it")
	}
}

func TestClickHouseStorage_ReadMemoryLimit_Integration(t *testing.T) {
	store, cleanup := setupClickHouseTest(t)
	defer cleanup()

	repo := store.logs
	_, err := repo.queryRecords(context.Background(), "SELECT uniqExact(number) FROM numbers(100000000)", nil)
	if !errors.Is(err, ErrQueryTooLarge) {
		t.Fatalf("err = %v, want ErrQueryTooLarge", err)
	}
	if err := store.Ping(context.Background()); err != nil {
		t.Errorf("ping after a refused query: %v", err)
	}
}

func TestClickHouseStorage_Query_LargestExport_Integration(t *testing.T) {
	store, cleanup := setupClickHouseTest(t)
	defer cleanup()

	want := insertAt(t, store, slices.Repeat([]time.Time{time.Now().Add(-time.Minute)}, 10001)...)
	result, err := store.Logs().Query(context.Background(), &LogFilter{Limit: 10000})
	if err != nil {
		t.Fatalf("query: %v", err)
	}
	if len(result.Entries) != 10000 || result.Total != int64(len(want)) {
		t.Errorf("got %d entries of %d, want 10000 of %d", len(result.Entries), result.Total, len(want))
	}
}

func TestLogTail_SendsEachEntryOnce_Integration(t *testing.T) {
	store, cleanup := setupClickHouseTest(t)
	defer cleanup()

	// More entries in one second than the tail remembers: it has to forget them in the order of ClickHouse.
	second := time.Now().UTC().Truncate(time.Second).Add(-time.Minute)
	tail := NewLogTail(second.Add(-time.Minute), 0)
	var got []*LogRecord
	read := func() {
		for more := true; more; {
			var entries []*LogRecord
			var err error
			entries, more, err = tail.Next(t.Context(), store.Logs(), &LogFilter{Limit: 500, SkipTotal: true, OrderBy: "timestamp"})
			if err != nil {
				t.Fatal(err)
			}
			got = append(got, entries...)
		}
	}

	want := insertAt(t, store, slices.Repeat([]time.Time{second}, maxTailSent+1000)...)
	read()
	assertEachOnce(t, want, got)

	next := second.Add(20 * time.Second)
	for range 3 {
		want = append(want, insertAt(t, store, slices.Repeat([]time.Time{next}, 50)...)...)
		read()
		read()
	}
	assertEachOnce(t, want, got)
}

func TestLogTail_AdvancesPastRepeatedRows_Integration(t *testing.T) {
	store, cleanup := setupClickHouseTest(t)
	defer cleanup()

	second := time.Now().UTC().Truncate(time.Second).Add(-time.Minute)
	want := insertAt(t, store, slices.Repeat([]time.Time{second}, 300)...)
	if err := store.Logs().(*clickhouseLogRepo).insert(t.Context(), want); err != nil {
		t.Fatal(err)
	}
	want = append(want, insertAt(t, store, second.Add(time.Second))...)

	tail := NewLogTail(second.Add(-time.Minute), 0)
	var got []*LogRecord
	for range 6 {
		entries, _, err := tail.Next(t.Context(), store.Logs(), &LogFilter{Limit: 100, SkipTotal: true, OrderBy: "timestamp"})
		if err != nil {
			t.Fatal(err)
		}
		got = append(got, entries...)
	}
	assertEachOnce(t, want, got)
}
