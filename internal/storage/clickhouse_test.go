package storage

import (
	"slices"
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

func TestSplitByMonths(t *testing.T) {
	december := time.Date(2026, 12, 31, 23, 59, 59, 0, time.UTC)
	monthly := func(n int) []*LogRecord {
		records := make([]*LogRecord, n)
		for i := range records {
			records[i] = &LogRecord{Timestamp: time.Date(2010, time.Month(1+i), 1, 0, 0, 0, 0, time.UTC)}
		}
		return records
	}
	for name, tc := range map[string]struct {
		entries []*LogRecord
		want    []int // entries in each part
	}{
		"no entries":                     {nil, nil},
		"many entries of one month":      {[]*LogRecord{{Timestamp: december}, {Timestamp: december}}, []int{2}},
		"100 months":                     {monthly(100), []int{100}},
		"101 months":                     {monthly(101), []int{100, 1}},
		"250 months, each of them twice": {append(monthly(250), monthly(250)...), []int{200, 200, 100}},
	} {
		t.Run(name, func(t *testing.T) {
			var got []int
			for _, part := range splitByMonths(tc.entries) {
				got = append(got, len(part))
				months := make(map[string]bool)
				for _, entry := range part {
					months[entry.Timestamp.Format("2006-01")] = true
				}
				if len(months) > maxInsertMonths {
					t.Errorf("a part has %d months", len(months))
				}
			}
			if !slices.Equal(got, tc.want) {
				t.Errorf("parts of %v entries, want %v", got, tc.want)
			}
		})
	}
}
