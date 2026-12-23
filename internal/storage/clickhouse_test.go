package storage

import (
	"context"
	"testing"
	"time"
)

// Unit tests (no ClickHouse required)

func TestLogRecord_Fields(t *testing.T) {
	record := &LogRecord{
		ID:        "test-id",
		Timestamp: time.Now(),
		Level:     "info",
		Message:   "test message",
		Fields: map[string]interface{}{
			"status": float64(200),
			"method": "GET",
		},
		Labels: map[string]string{
			"env": "test",
		},
	}

	if record.Level != "info" {
		t.Errorf("expected level 'info', got %s", record.Level)
	}
	if record.Fields["status"].(float64) != 200 {
		t.Errorf("expected status 200, got %v", record.Fields["status"])
	}
	if record.Labels["env"] != "test" {
		t.Errorf("expected env 'test', got %s", record.Labels["env"])
	}
}

func TestLogFilter_Defaults(t *testing.T) {
	filter := &LogFilter{}

	if filter.Limit != 0 {
		t.Errorf("expected default limit 0, got %d", filter.Limit)
	}
	if filter.Offset != 0 {
		t.Errorf("expected default offset 0, got %d", filter.Offset)
	}
}

func TestLogFilter_TimeRange(t *testing.T) {
	now := time.Now()
	filter := &LogFilter{
		StartTime: now.Add(-time.Hour),
		EndTime:   now,
	}

	if filter.StartTime.IsZero() {
		t.Error("expected StartTime to be set")
	}
	if filter.EndTime.IsZero() {
		t.Error("expected EndTime to be set")
	}
}

func TestClickHouseBuildProjectFilter(t *testing.T) {
	repo := &clickhouseLogRepo{}

	tests := []struct {
		name      string
		filter    *LogFilter
		wantSQL   string
		wantCount int
	}{
		{
			name:      "admin unrestricted nil ProjectIDs",
			filter:    &LogFilter{},
			wantSQL:   "",
			wantCount: 0,
		},
		{
			name:      "single project filter",
			filter:    &LogFilter{ProjectID: "proj-a"},
			wantSQL:   "project_id = ?",
			wantCount: 1,
		},
		{
			name:      "assigned projects without unassigned",
			filter:    &LogFilter{ProjectIDs: []string{"proj-a", "proj-b"}, IncludeUnassigned: false},
			wantSQL:   "(project_id IN (?, ?))",
			wantCount: 2,
		},
		{
			name:      "non-nil empty project list returns false predicate",
			filter:    &LogFilter{ProjectIDs: []string{}, IncludeUnassigned: false},
			wantSQL:   "1 = 0",
			wantCount: 0,
		},
		{
			name:      "include unassigned only",
			filter:    &LogFilter{ProjectIDs: []string{}, IncludeUnassigned: true},
			wantSQL:   "(project_id = '')",
			wantCount: 0,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			gotSQL, gotArgs := repo.buildProjectFilter(tt.filter)
			if gotSQL != tt.wantSQL {
				t.Errorf("buildProjectFilter SQL = %q, want %q", gotSQL, tt.wantSQL)
			}
			if len(gotArgs) != tt.wantCount {
				t.Errorf("buildProjectFilter args len = %d, want %d", len(gotArgs), tt.wantCount)
			}
		})
	}
}

func TestClickHouseBuildAggregationProjectFilter(t *testing.T) {
	repo := &clickhouseLogRepo{}

	tests := []struct {
		name      string
		filter    *AggregationFilter
		wantSQL   string
		wantCount int
	}{
		{
			name:      "admin unrestricted nil ProjectIDs",
			filter:    &AggregationFilter{},
			wantSQL:   "",
			wantCount: 0,
		},
		{
			name:      "single project filter",
			filter:    &AggregationFilter{ProjectID: "proj-a"},
			wantSQL:   "project_id = ?",
			wantCount: 1,
		},
		{
			name:      "assigned projects without unassigned",
			filter:    &AggregationFilter{ProjectIDs: []string{"proj-a"}, IncludeUnassigned: false},
			wantSQL:   "(project_id IN (?))",
			wantCount: 1,
		},
		{
			name:      "non-nil empty project list returns false predicate",
			filter:    &AggregationFilter{ProjectIDs: []string{}, IncludeUnassigned: false},
			wantSQL:   "1 = 0",
			wantCount: 0,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			gotSQL, gotArgs := repo.buildAggregationProjectFilter(tt.filter)
			if gotSQL != tt.wantSQL {
				t.Errorf("buildAggregationProjectFilter SQL = %q, want %q", gotSQL, tt.wantSQL)
			}
			if len(gotArgs) != tt.wantCount {
				t.Errorf("buildAggregationProjectFilter args len = %d, want %d", len(gotArgs), tt.wantCount)
			}
		})
	}
}

// LogBuffer unit tests

func TestLogBuffer_AddBatch(t *testing.T) {
	// Create a mock repository
	mock := &mockLogRepo{
		insertBatchCalls: 0,
	}

	config := &LogBufferConfig{
		BatchSize:     3,
		FlushInterval: time.Hour, // Long interval so timer doesn't trigger
		MaxSize:       100,
	}

	buffer := NewLogBuffer(mock, config)
	defer buffer.Close()

	// Add entries below batch size
	err := buffer.AddBatch([]*LogRecord{
		{ID: "1", Message: "test1"},
		{ID: "2", Message: "test2"},
	})
	if err != nil {
		t.Fatalf("AddBatch failed: %v", err)
	}

	// Should not have flushed yet
	if mock.insertBatchCalls != 0 {
		t.Errorf("expected 0 insertBatch calls, got %d", mock.insertBatchCalls)
	}

	// Add more to trigger batch size
	err = buffer.AddBatch([]*LogRecord{
		{ID: "3", Message: "test3"},
	})
	if err != nil {
		t.Fatalf("AddBatch failed: %v", err)
	}

	// Should have flushed
	if mock.insertBatchCalls != 1 {
		t.Errorf("expected 1 insertBatch call, got %d", mock.insertBatchCalls)
	}
	if mock.lastBatchSize != 3 {
		t.Errorf("expected batch size 3, got %d", mock.lastBatchSize)
	}
}

func TestLogBuffer_Flush(t *testing.T) {
	mock := &mockLogRepo{}

	config := &LogBufferConfig{
		BatchSize:     100,
		FlushInterval: time.Hour,
		MaxSize:       100,
	}

	buffer := NewLogBuffer(mock, config)
	defer buffer.Close()

	// Add some entries
	buffer.AddBatch([]*LogRecord{
		{ID: "1", Message: "test1"},
	})

	// Manual flush
	err := buffer.Flush()
	if err != nil {
		t.Fatalf("Flush failed: %v", err)
	}

	if mock.insertBatchCalls != 1 {
		t.Errorf("expected 1 insertBatch call, got %d", mock.insertBatchCalls)
	}
}

func TestLogBuffer_Backpressure(t *testing.T) {
	mock := &mockLogRepo{
		insertBatchErr: nil,
	}

	config := &LogBufferConfig{
		BatchSize:     10,
		FlushInterval: time.Hour,
		MaxSize:       5, // Small max size to test backpressure
	}

	buffer := NewLogBuffer(mock, config)
	defer buffer.Close()

	// Add more than max size
	entries := make([]*LogRecord, 10)
	for i := 0; i < 10; i++ {
		entries[i] = &LogRecord{ID: string(rune('0' + i)), Message: "test"}
	}

	err := buffer.AddBatch(entries)
	if err != nil {
		t.Fatalf("AddBatch failed: %v", err)
	}

	stats := buffer.Stats()
	if stats.Dropped == 0 {
		t.Error("expected some entries to be dropped")
	}
}

func TestLogBuffer_Stats(t *testing.T) {
	mock := &mockLogRepo{}

	config := &LogBufferConfig{
		BatchSize:     2,
		FlushInterval: time.Hour,
		MaxSize:       100,
	}

	buffer := NewLogBuffer(mock, config)
	defer buffer.Close()

	// Add entries to trigger flush
	buffer.AddBatch([]*LogRecord{
		{ID: "1", Message: "test1"},
		{ID: "2", Message: "test2"},
	})

	stats := buffer.Stats()
	if stats.Flushed != 1 {
		t.Errorf("expected 1 flush, got %d", stats.Flushed)
	}
	if stats.Inserted != 2 {
		t.Errorf("expected 2 inserted, got %d", stats.Inserted)
	}
}

// Mock repository for testing
type mockLogRepo struct {
	insertBatchCalls int
	lastBatchSize    int
	insertBatchErr   error
}

func (m *mockLogRepo) InsertBatch(ctx context.Context, entries []*LogRecord) error {
	m.insertBatchCalls++
	m.lastBatchSize = len(entries)
	return m.insertBatchErr
}

func (m *mockLogRepo) Query(ctx context.Context, filter *LogFilter) (*LogQueryResult, error) {
	return &LogQueryResult{Entries: nil, Total: 0}, nil
}

func (m *mockLogRepo) Count(ctx context.Context, filter *LogFilter) (int64, error) {
	return 0, nil
}

func (m *mockLogRepo) DeleteBefore(ctx context.Context, before time.Time) (int64, error) {
	return 0, nil
}

func (m *mockLogRepo) GetErrorRates(ctx context.Context, filter *AggregationFilter) (*ErrorRateResult, error) {
	return &ErrorRateResult{}, nil
}

func (m *mockLogRepo) GetTopSources(ctx context.Context, filter *AggregationFilter, limit int) ([]*SourceCount, error) {
	return nil, nil
}

func (m *mockLogRepo) GetLogVolume(ctx context.Context, filter *AggregationFilter, interval string) ([]*VolumePoint, error) {
	return nil, nil
}

func (m *mockLogRepo) GetHTTPStats(ctx context.Context, filter *AggregationFilter) (*HTTPStatsResult, error) {
	return &HTTPStatsResult{}, nil
}

func (m *mockLogRepo) GetByID(ctx context.Context, id string) (*LogRecord, error) {
	return nil, nil
}

func (m *mockLogRepo) GetContext(ctx context.Context, filter *ContextFilter) (*ContextResult, error) {
	return &ContextResult{}, nil
}

// Milestone 21: SearchMode tests

func TestSearchMode_Constants(t *testing.T) {
	if SearchModeToken != 0 {
		t.Errorf("expected SearchModeToken = 0, got %d", SearchModeToken)
	}
	if SearchModeSubstring != 1 {
		t.Errorf("expected SearchModeSubstring = 1, got %d", SearchModeSubstring)
	}
	if SearchModePhrase != 2 {
		t.Errorf("expected SearchModePhrase = 2, got %d", SearchModePhrase)
	}
}

func TestLogFilter_SearchMode_Default(t *testing.T) {
	filter := &LogFilter{
		MessageContains: "test",
	}

	// Default should be SearchModeToken (0)
	if filter.SearchMode != SearchModeToken {
		t.Errorf("expected default SearchMode = SearchModeToken, got %d", filter.SearchMode)
	}
}

func TestAggregationFilter_TimeRange(t *testing.T) {
	now := time.Now()
	filter := &AggregationFilter{
		StartTime: now.Add(-time.Hour),
		EndTime:   now,
		AgentID:   "test-agent",
		Type:      "nginx",
	}

	if filter.StartTime.IsZero() {
		t.Error("expected StartTime to be set")
	}
	if filter.EndTime.IsZero() {
		t.Error("expected EndTime to be set")
	}
	if filter.AgentID != "test-agent" {
		t.Errorf("expected AgentID 'test-agent', got %s", filter.AgentID)
	}
}

func TestErrorRateResult_Calculation(t *testing.T) {
	result := &ErrorRateResult{
		TotalLogs:    100,
		ErrorCount:   10,
		FatalCount:   5,
		WarningCount: 20,
	}

	expectedRate := float64(10+5) / float64(100)
	result.ErrorRate = expectedRate

	if result.ErrorRate != 0.15 {
		t.Errorf("expected ErrorRate 0.15, got %f", result.ErrorRate)
	}
}

func TestHTTPStatsResult_Fields(t *testing.T) {
	result := &HTTPStatsResult{
		Total2xx: 100,
		Total3xx: 50,
		Total4xx: 25,
		Total5xx: 10,
		TopURIs: []*URICount{
			{URI: "/api/users", Count: 50},
			{URI: "/api/posts", Count: 30},
		},
	}

	if result.Total2xx != 100 {
		t.Errorf("expected Total2xx 100, got %d", result.Total2xx)
	}
	if len(result.TopURIs) != 2 {
		t.Errorf("expected 2 TopURIs, got %d", len(result.TopURIs))
	}
}

// Integration tests are in clickhouse_integration_test.go
// Run with: go test -tags=integration ./internal/storage/...
