//go:build integration

package storage

import (
	"context"
	"fmt"
	"math/rand"
	"testing"
	"time"
)

// Benchmark tests require running ClickHouse.
// Run with: go test -tags=integration -bench=. ./internal/storage/...

var benchmarkLevels = []string{"debug", "info", "warning", "error", "fatal"}
var benchmarkSources = []string{"nginx", "apache", "magento", "prestashop", "wordpress"}
var benchmarkMessages = []string{
	"Request processed successfully",
	"Database connection established",
	"Cache hit for key",
	"User authentication successful",
	"API request completed",
	"Background job executed",
	"Configuration reloaded",
	"Session created",
	"File uploaded",
	"Email sent successfully",
}

func setupBenchmarkData(b *testing.B, store *ClickHouseStorage, count int) {
	b.Helper()

	ctx := context.Background()
	batchSize := 1000
	now := time.Now()

	for i := 0; i < count; i += batchSize {
		entries := make([]*LogRecord, batchSize)
		for j := 0; j < batchSize && i+j < count; j++ {
			entries[j] = &LogRecord{
				Timestamp:  now.Add(-time.Duration(rand.Intn(24*7)) * time.Hour), // Random time in last 7 days
				Level:      benchmarkLevels[rand.Intn(len(benchmarkLevels))],
				Message:    benchmarkMessages[rand.Intn(len(benchmarkMessages))],
				Source:     benchmarkSources[rand.Intn(len(benchmarkSources))],
				Type:       benchmarkSources[rand.Intn(len(benchmarkSources))],
				AgentID:    fmt.Sprintf("agent-%d", rand.Intn(10)),
				HTTPStatus: rand.Intn(5)*100 + 200, // 200, 300, 400, 500, 600
				URI:        fmt.Sprintf("/api/v1/resource/%d", rand.Intn(100)),
			}
		}
		if err := store.Logs().InsertBatch(ctx, entries); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkInsertBatch_1000(b *testing.B) {
	store, cleanup := setupClickHouseTest(b)
	defer cleanup()

	ctx := context.Background()
	entries := make([]*LogRecord, 1000)
	for i := 0; i < 1000; i++ {
		entries[i] = &LogRecord{
			Timestamp: time.Now(),
			Level:     "info",
			Message:   "benchmark test message",
			AgentID:   "benchmark-agent",
		}
	}

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if err := store.Logs().InsertBatch(ctx, entries); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkInsertBatch_5000(b *testing.B) {
	store, cleanup := setupClickHouseTest(b)
	defer cleanup()

	ctx := context.Background()
	entries := make([]*LogRecord, 5000)
	for i := 0; i < 5000; i++ {
		entries[i] = &LogRecord{
			Timestamp: time.Now(),
			Level:     "info",
			Message:   "benchmark test message",
			AgentID:   "benchmark-agent",
		}
	}

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if err := store.Logs().InsertBatch(ctx, entries); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkQuery_LastHour(b *testing.B) {
	store, cleanup := setupClickHouseTest(b)
	defer cleanup()

	setupBenchmarkData(b, store, 10000)

	ctx := context.Background()
	now := time.Now()
	filter := &LogFilter{
		StartTime: now.Add(-time.Hour),
		EndTime:   now,
		Limit:     100,
	}

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := store.Logs().Query(ctx, filter); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkQuery_Last24Hours(b *testing.B) {
	store, cleanup := setupClickHouseTest(b)
	defer cleanup()

	setupBenchmarkData(b, store, 10000)

	ctx := context.Background()
	now := time.Now()
	filter := &LogFilter{
		StartTime: now.Add(-24 * time.Hour),
		EndTime:   now,
		Limit:     100,
	}

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := store.Logs().Query(ctx, filter); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkQuery_Last7Days(b *testing.B) {
	store, cleanup := setupClickHouseTest(b)
	defer cleanup()

	setupBenchmarkData(b, store, 10000)

	ctx := context.Background()
	now := time.Now()
	filter := &LogFilter{
		StartTime: now.Add(-7 * 24 * time.Hour),
		EndTime:   now,
		Limit:     100,
	}

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := store.Logs().Query(ctx, filter); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkQuery_WithLevelFilter(b *testing.B) {
	store, cleanup := setupClickHouseTest(b)
	defer cleanup()

	setupBenchmarkData(b, store, 10000)

	ctx := context.Background()
	now := time.Now()
	filter := &LogFilter{
		StartTime: now.Add(-24 * time.Hour),
		EndTime:   now,
		Level:     "error",
		Limit:     100,
	}

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := store.Logs().Query(ctx, filter); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkSearch_Token(b *testing.B) {
	store, cleanup := setupClickHouseTest(b)
	defer cleanup()

	setupBenchmarkData(b, store, 10000)

	ctx := context.Background()
	now := time.Now()
	filter := &LogFilter{
		StartTime:       now.Add(-24 * time.Hour),
		EndTime:         now,
		MessageContains: "database",
		SearchMode:      SearchModeToken,
		Limit:           100,
	}

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := store.Logs().Query(ctx, filter); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkSearch_Substring(b *testing.B) {
	store, cleanup := setupClickHouseTest(b)
	defer cleanup()

	setupBenchmarkData(b, store, 10000)

	ctx := context.Background()
	now := time.Now()
	filter := &LogFilter{
		StartTime:       now.Add(-24 * time.Hour),
		EndTime:         now,
		MessageContains: "base",
		SearchMode:      SearchModeSubstring,
		Limit:           100,
	}

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := store.Logs().Query(ctx, filter); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkSearch_Phrase(b *testing.B) {
	store, cleanup := setupClickHouseTest(b)
	defer cleanup()

	setupBenchmarkData(b, store, 10000)

	ctx := context.Background()
	now := time.Now()
	filter := &LogFilter{
		StartTime:       now.Add(-24 * time.Hour),
		EndTime:         now,
		MessageContains: "database connection",
		SearchMode:      SearchModePhrase,
		Limit:           100,
	}

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := store.Logs().Query(ctx, filter); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkAggregation_ErrorRates(b *testing.B) {
	store, cleanup := setupClickHouseTest(b)
	defer cleanup()

	setupBenchmarkData(b, store, 10000)

	ctx := context.Background()
	now := time.Now()
	filter := &AggregationFilter{
		StartTime: now.Add(-24 * time.Hour),
		EndTime:   now,
	}

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := store.Logs().GetErrorRates(ctx, filter); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkAggregation_TopSources(b *testing.B) {
	store, cleanup := setupClickHouseTest(b)
	defer cleanup()

	setupBenchmarkData(b, store, 10000)

	ctx := context.Background()
	now := time.Now()
	filter := &AggregationFilter{
		StartTime: now.Add(-24 * time.Hour),
		EndTime:   now,
	}

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := store.Logs().GetTopSources(ctx, filter, 10); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkAggregation_LogVolume(b *testing.B) {
	store, cleanup := setupClickHouseTest(b)
	defer cleanup()

	setupBenchmarkData(b, store, 10000)

	ctx := context.Background()
	now := time.Now()
	filter := &AggregationFilter{
		StartTime: now.Add(-24 * time.Hour),
		EndTime:   now,
	}

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := store.Logs().GetLogVolume(ctx, filter, "hour"); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkAggregation_HTTPStats(b *testing.B) {
	store, cleanup := setupClickHouseTest(b)
	defer cleanup()

	setupBenchmarkData(b, store, 10000)

	ctx := context.Background()
	now := time.Now()
	filter := &AggregationFilter{
		StartTime: now.Add(-24 * time.Hour),
		EndTime:   now,
	}

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := store.Logs().GetHTTPStats(ctx, filter); err != nil {
			b.Fatal(err)
		}
	}
}

// BenchmarkQuery_Concurrent measures Query performance under parallel load.
// Tests the immutable filter pattern (local copy instead of input mutation).
func BenchmarkQuery_Concurrent(b *testing.B) {
	store, cleanup := setupClickHouseTest(b)
	defer cleanup()

	setupBenchmarkData(b, store, 10000)

	ctx := context.Background()
	now := time.Now()

	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		// Each goroutine uses its own filter - validates no mutation side effects
		filter := &LogFilter{
			StartTime: now.Add(-24 * time.Hour),
			EndTime:   now,
			Limit:     100,
		}
		for pb.Next() {
			if _, err := store.Logs().Query(ctx, filter); err != nil {
				b.Error(err)
				return
			}
		}
	})
}

// BenchmarkQuery_FilterReuse validates filter can be safely reused.
// Before the fix, filter.Limit would be mutated during Query execution.
// This benchmark ensures the same filter object works correctly across calls.
func BenchmarkQuery_FilterReuse(b *testing.B) {
	store, cleanup := setupClickHouseTest(b)
	defer cleanup()

	setupBenchmarkData(b, store, 10000)

	ctx := context.Background()
	now := time.Now()

	// Single filter instance reused across all iterations
	filter := &LogFilter{
		StartTime: now.Add(-24 * time.Hour),
		EndTime:   now,
		Limit:     50,
	}

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		result, err := store.Logs().Query(ctx, filter)
		if err != nil {
			b.Fatal(err)
		}
		// Verify limit wasn't mutated (should still be 50)
		if filter.Limit != 50 {
			b.Fatalf("filter.Limit mutated: expected 50, got %d", filter.Limit)
		}
		// Verify HasMore works correctly with limit+1 optimization
		if !result.HasMore {
			b.Fatal("expected another page")
		}
	}
}

// BenchmarkQuery_LimitPlusOneOptimization measures the limit+1 optimization.
// Compares performance of queries that trigger HasMore detection.
func BenchmarkQuery_LimitPlusOneOptimization(b *testing.B) {
	store, cleanup := setupClickHouseTest(b)
	defer cleanup()

	setupBenchmarkData(b, store, 10000)

	ctx := context.Background()
	now := time.Now()

	// Small limit that will likely have more results (triggers HasMore)
	filter := &LogFilter{
		StartTime: now.Add(-7 * 24 * time.Hour),
		EndTime:   now,
		Limit:     10, // Small limit to ensure HasMore=true
	}

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		result, err := store.Logs().Query(ctx, filter)
		if err != nil {
			b.Fatal(err)
		}
		if !result.HasMore {
			b.Fatal("expected another page")
		}
	}
}
