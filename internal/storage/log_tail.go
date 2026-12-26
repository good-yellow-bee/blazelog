package storage

import (
	"context"
	"maps"
	"slices"
	"time"
)

const (
	defaultFlushInterval = 5 * time.Second

	// entryDelay is the time an entry may need besides the flush interval: a timestamp in
	// whole seconds hides up to 1 s, the agent looks for lines every 250 ms, holds the last
	// entry of a file for 1 s and sends every 1 s. The rest is for the insert.
	entryDelay = 5 * time.Second

	// maxTailSent bounds the memory of a stream: 10 s of its 500 entries a second.
	maxTailSent = 5000
)

// LogTail reads stored entries for a live stream, each of them once. Every read looks
// again at the last seconds, as entries are not stored in the order of their timestamps.
type LogTail struct {
	lookBack time.Duration
	after    LogPosition // every entry sent from behind it is in sent
	newest   int64       // milliseconds of the latest entry sent
	sent     map[LogKey]struct{}
}

// NewLogTail reads from start. Entries reach the storage every flushInterval (0: the default).
func NewLogTail(start time.Time, flushInterval time.Duration) *LogTail {
	if flushInterval <= 0 {
		flushInterval = defaultFlushInterval
	}
	return &LogTail{
		lookBack: flushInterval + entryDelay,
		after:    LogPosition{Timestamp: start},
		newest:   start.UnixMilli(),
		sent:     make(map[LogKey]struct{}),
	}
}

// Next returns the next page of entries that match the filter, and whether more follow.
func (t *LogTail) Next(ctx context.Context, logs LogRepository, filter *LogFilter) ([]*LogRecord, bool, error) {
	after := t.after
	page := *filter
	page.StartTime = after.Timestamp
	page.EndTime = time.Now()
	page.After = &after
	page.Skip = t.sent
	result, err := logs.Query(ctx, &page)
	if err != nil {
		return nil, false, err
	}

	for _, entry := range result.Entries {
		key := LogKey{entry.Timestamp.UnixMilli(), entry.ID}
		t.sent[key] = struct{}{}
		t.newest = max(t.newest, key.Millis)
	}
	t.forget()
	return result.Entries, result.HasMore, nil
}

// forget moves the look-back forward and drops the entries that fall out of it.
func (t *LogTail) forget() {
	// In milliseconds, as in ClickHouse: within one, the ID in after still counts.
	oldest := t.newest - t.lookBack.Milliseconds()
	if oldest > t.after.Timestamp.UnixMilli() {
		t.after = LogPosition{Timestamp: time.UnixMilli(oldest)}
		maps.DeleteFunc(t.sent, func(key LogKey, _ struct{}) bool { return key.Millis < oldest })
	}
	if excess := len(t.sent) - maxTailSent; excess > 0 {
		keys := slices.SortedFunc(maps.Keys(t.sent), LogKey.Compare)
		for _, key := range keys[:excess] {
			delete(t.sent, key)
		}
		last := keys[excess-1]
		t.after = LogPosition{Timestamp: time.UnixMilli(last.Millis), ID: last.ID}
	}
}
