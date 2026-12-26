// Package storagetest stands in for the log table in tests of its readers.
package storagetest

import (
	"slices"
	"time"

	"github.com/good-yellow-bee/blazelog/internal/storage"
)

// Entries is a log table in memory.
type Entries []*storage.LogRecord

// Page answers a query of a live stream as ClickHouse does: oldest first, each key once, whole seconds in the time range.
func (e Entries) Page(filter *storage.LogFilter) *storage.LogQueryResult {
	after := storage.LogKey{Millis: filter.After.Timestamp.UnixMilli(), ID: filter.After.ID}
	if after.ID == "" {
		after.ID = "00000000-0000-0000-0000-000000000000"
	}
	var page []*storage.LogRecord
	for _, entry := range e {
		key := keyOf(entry)
		_, skipped := filter.Skip[key]
		if !skipped && key.Compare(after) > 0 &&
			!entry.Timestamp.Before(filter.StartTime.Truncate(time.Second)) &&
			!entry.Timestamp.After(filter.EndTime.Truncate(time.Second)) {
			page = append(page, entry)
		}
	}
	slices.SortFunc(page, func(a, b *storage.LogRecord) int { return keyOf(a).Compare(keyOf(b)) })
	page = slices.CompactFunc(page, func(a, b *storage.LogRecord) bool { return keyOf(a) == keyOf(b) })
	hasMore := len(page) > filter.Limit
	return &storage.LogQueryResult{Entries: page[:min(len(page), filter.Limit)], HasMore: hasMore}
}

func keyOf(entry *storage.LogRecord) storage.LogKey {
	return storage.LogKey{Millis: entry.Timestamp.UnixMilli(), ID: entry.ID}
}
