// Package logs provides HTTP handlers for log query and streaming endpoints.
package logs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/good-yellow-bee/blazelog/internal/api/middleware"
	"github.com/good-yellow-bee/blazelog/internal/jsonlist"
	"github.com/good-yellow-bee/blazelog/internal/query"
	"github.com/good-yellow-bee/blazelog/internal/storage"
	"golang.org/x/sync/errgroup"
)

// Response helpers (local to avoid import cycle with api package)

type apiError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	Status  int    `json:"-"`
}

type apiResponse struct {
	Data  interface{} `json:"data,omitempty"`
	Error *apiError   `json:"error,omitempty"`
}

const (
	errCodeBadRequest      = "BAD_REQUEST"
	errCodeForbidden       = "FORBIDDEN"
	errCodeNoProjectAccess = "no_project_access"
	errCodeInternalError   = "INTERNAL_ERROR"
	errCodeTimeout         = "TIMEOUT"
	maxFilterLength        = 1000
	defaultMaxQueryRange   = 7 * 24 * time.Hour
	defaultQueryTimeout    = 10 * time.Second
	defaultStreamMaxDur    = 30 * time.Minute
	defaultStreamPoll      = time.Second
)

func jsonError(w http.ResponseWriter, status int, code, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(apiResponse{Error: &apiError{Code: code, Message: message}}); err != nil {
		log.Printf("json encode error: %v", err)
	}
}

func jsonOK(w http.ResponseWriter, data interface{}) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	if err := json.NewEncoder(w).Encode(apiResponse{Data: data}); err != nil {
		log.Printf("json encode error: %v", err)
	}
}

// Handler handles log query and streaming endpoints.
type Handler struct {
	logStorage         storage.LogStorage
	store              storage.Storage // For project access checks
	maxQueryRange      time.Duration
	queryTimeout       time.Duration
	streamMaxDuration  time.Duration
	streamPollInterval time.Duration
}

// HandlerConfig configures API safety limits for logs handlers.
type HandlerConfig struct {
	MaxQueryRange      time.Duration
	QueryTimeout       time.Duration
	StreamMaxDuration  time.Duration
	StreamPollInterval time.Duration
}

// NewHandler creates a new logs handler.
func NewHandler(logStore storage.LogStorage) *Handler {
	return NewHandlerWithStorageAndConfig(logStore, nil, HandlerConfig{})
}

// NewHandlerWithStorage creates a new logs handler with full storage access for project filtering.
func NewHandlerWithStorage(logStore storage.LogStorage, store storage.Storage) *Handler {
	return NewHandlerWithStorageAndConfig(logStore, store, HandlerConfig{})
}

// NewHandlerWithStorageAndConfig creates a new logs handler with storage and safety limits.
func NewHandlerWithStorageAndConfig(logStore storage.LogStorage, store storage.Storage, cfg HandlerConfig) *Handler {
	if cfg.MaxQueryRange <= 0 {
		cfg.MaxQueryRange = defaultMaxQueryRange
	}
	if cfg.QueryTimeout <= 0 {
		cfg.QueryTimeout = defaultQueryTimeout
	}
	if cfg.StreamMaxDuration <= 0 {
		cfg.StreamMaxDuration = defaultStreamMaxDur
	}
	if cfg.StreamPollInterval <= 0 {
		cfg.StreamPollInterval = defaultStreamPoll
	}
	return &Handler{
		logStorage:         logStore,
		store:              store,
		maxQueryRange:      cfg.MaxQueryRange,
		queryTimeout:       cfg.QueryTimeout,
		streamMaxDuration:  cfg.StreamMaxDuration,
		streamPollInterval: cfg.StreamPollInterval,
	}
}

func (h *Handler) validateRange(startTime, endTime time.Time) error {
	if startTime.IsZero() || endTime.IsZero() {
		return fmt.Errorf("start and end must be nonzero")
	}
	if startTime.After(endTime) {
		return fmt.Errorf("start time must be before end time")
	}
	if h.maxQueryRange > 0 && endTime.Sub(startTime) > h.maxQueryRange {
		return fmt.Errorf("time range too large (max %s)", h.maxQueryRange)
	}
	return nil
}

func (h *Handler) newQueryContext(ctx context.Context) (context.Context, context.CancelFunc) {
	if h.queryTimeout <= 0 {
		return ctx, func() {}
	}
	return context.WithTimeout(ctx, h.queryTimeout)
}

func isTimeoutError(err error) bool {
	return errors.Is(err, context.DeadlineExceeded)
}

func handleStorageError(w http.ResponseWriter, err error, contextMsg string) {
	log.Printf("%s: %v", contextMsg, err)
	if isTimeoutError(err) {
		jsonError(w, http.StatusGatewayTimeout, errCodeTimeout, "request timed out")
		return
	}
	if errors.Is(err, storage.ErrQueryTooLarge) {
		jsonError(w, http.StatusBadRequest, errCodeBadRequest, "query needs too much memory, narrow the time range or filter")
		return
	}
	if msg := badSearch(err); msg != "" {
		jsonError(w, http.StatusBadRequest, errCodeBadRequest, msg)
		return
	}
	jsonError(w, http.StatusInternalServerError, errCodeInternalError, "internal server error")
}

// badSearch returns what is wrong with a search the storage cannot run, or "".
func badSearch(err error) string {
	switch {
	case errors.Is(err, storage.ErrSearchText), errors.Is(err, storage.ErrLogID):
		return err.Error()
	case errors.Is(err, storage.ErrFilter):
		return storage.ErrFilter.Error()
	}
	return ""
}

// LogResponse represents a log entry in API responses.
type LogResponse struct {
	ID         string                 `json:"id"`
	ProjectID  string                 `json:"project_id,omitempty"`
	Timestamp  string                 `json:"timestamp"`
	Level      string                 `json:"level"`
	Message    string                 `json:"message"`
	Source     string                 `json:"source,omitempty"`
	Type       string                 `json:"type,omitempty"`
	AgentID    string                 `json:"agent_id,omitempty"`
	FilePath   string                 `json:"file_path,omitempty"`
	LineNumber int64                  `json:"line_number,omitempty"`
	Fields     map[string]interface{} `json:"fields,omitempty"`
	Labels     map[string]string      `json:"labels,omitempty"`
	HTTPStatus int                    `json:"http_status,omitempty"`
	HTTPMethod string                 `json:"http_method,omitempty"`
	URI        string                 `json:"uri,omitempty"`
}

// ListResponse wraps a paginated list of logs.
type ListResponse struct {
	Items      []*LogResponse `json:"items"`
	Total      int64          `json:"total"`
	Page       int            `json:"page"`
	PerPage    int            `json:"per_page"`
	TotalPages int            `json:"total_pages"`
}

// StatsResponse contains aggregated log statistics.
type StatsResponse struct {
	ErrorRates *ErrorRatesResponse `json:"error_rates"`
	TopSources []*SourceResponse   `json:"top_sources"`
	Volume     []*VolumeResponse   `json:"volume"`
	HTTPStats  *HTTPStatsResponse  `json:"http_stats,omitempty"`
}

// ErrorRatesResponse contains error rate statistics.
type ErrorRatesResponse struct {
	TotalLogs    int64   `json:"total_logs"`
	ErrorCount   int64   `json:"error_count"`
	WarningCount int64   `json:"warning_count"`
	FatalCount   int64   `json:"fatal_count"`
	ErrorRate    float64 `json:"error_rate"`
}

// SourceResponse represents log count per source.
type SourceResponse struct {
	Source     string `json:"source"`
	Count      int64  `json:"count"`
	ErrorCount int64  `json:"error_count"`
}

// VolumeResponse represents a time-series data point.
type VolumeResponse struct {
	Timestamp  string `json:"timestamp"`
	TotalCount int64  `json:"total_count"`
	ErrorCount int64  `json:"error_count"`
}

// HTTPStatsResponse contains HTTP status distribution.
type HTTPStatsResponse struct {
	Total2xx int64          `json:"total_2xx"`
	Total3xx int64          `json:"total_3xx"`
	Total4xx int64          `json:"total_4xx"`
	Total5xx int64          `json:"total_5xx"`
	TopURIs  []*URIResponse `json:"top_uris,omitempty"`
}

// URIResponse represents request count per URI.
type URIResponse struct {
	URI   string `json:"uri"`
	Count int64  `json:"count"`
}

// ContextResponse contains logs surrounding a target log entry.
type ContextResponse struct {
	Target        *LogResponse   `json:"target"`
	Before        []*LogResponse `json:"before"`
	After         []*LogResponse `json:"after"`
	HasMoreBefore bool           `json:"has_more_before"`
	HasMoreAfter  bool           `json:"has_more_after"`
	BeforeCursor  string         `json:"before_cursor,omitempty"`
	AfterCursor   string         `json:"after_cursor,omitempty"`
}

// Query handles GET /api/v1/logs - query logs with filters and pagination.
func (h *Handler) Query(w http.ResponseWriter, r *http.Request) {
	if h.logStorage == nil {
		jsonError(w, http.StatusServiceUnavailable, errCodeInternalError, "log storage not configured")
		return
	}

	ctx := r.Context()
	q := r.URL.Query()

	// Parse required start time
	startStr := q.Get("start")
	if startStr == "" {
		jsonError(w, http.StatusBadRequest, errCodeBadRequest, "start time is required")
		return
	}
	startTime, err := time.Parse(time.RFC3339, startStr)
	if err != nil {
		jsonError(w, http.StatusBadRequest, errCodeBadRequest, "invalid start time format (use RFC3339)")
		return
	}

	// Parse end time (default: now)
	endTime := time.Now()
	if endStr := q.Get("end"); endStr != "" {
		endTime, err = time.Parse(time.RFC3339, endStr)
		if err != nil {
			jsonError(w, http.StatusBadRequest, errCodeBadRequest, "invalid end time format (use RFC3339)")
			return
		}
	}

	// Validate time range
	if err := h.validateRange(startTime, endTime); err != nil {
		jsonError(w, http.StatusBadRequest, errCodeBadRequest, err.Error())
		return
	}

	// Parse pagination
	page := 1
	if pageStr := q.Get("page"); pageStr != "" {
		page, err = strconv.Atoi(pageStr)
		if err != nil || page < 1 {
			jsonError(w, http.StatusBadRequest, errCodeBadRequest, "invalid page number")
			return
		}
	}

	perPage := 50
	if perPageStr := q.Get("per_page"); perPageStr != "" {
		perPage, err = strconv.Atoi(perPageStr)
		if err != nil || perPage < 1 || perPage > 1000 {
			jsonError(w, http.StatusBadRequest, errCodeBadRequest, "per_page must be between 1 and 1000")
			return
		}
	}
	if page-1 > math.MaxInt/perPage {
		jsonError(w, http.StatusBadRequest, errCodeBadRequest, "invalid page number")
		return
	}

	// Parse search mode
	searchMode := storage.SearchModeToken
	if modeStr := q.Get("search_mode"); modeStr != "" {
		switch strings.ToLower(modeStr) {
		case "token":
			searchMode = storage.SearchModeToken
		case "substring":
			searchMode = storage.SearchModeSubstring
		case "phrase":
			searchMode = storage.SearchModePhrase
		default:
			jsonError(w, http.StatusBadRequest, errCodeBadRequest, "search_mode must be token, substring, or phrase")
			return
		}
	}

	// Parse order
	orderBy := "timestamp"
	if ob := q.Get("order"); ob != "" {
		if ob != "timestamp" && ob != "level" {
			jsonError(w, http.StatusBadRequest, errCodeBadRequest, "order must be timestamp or level")
			return
		}
		orderBy = ob
	}

	orderDesc := true
	if od := q.Get("order_dir"); od != "" {
		switch strings.ToLower(od) {
		case "desc":
			orderDesc = true
		case "asc":
			orderDesc = false
		default:
			jsonError(w, http.StatusBadRequest, errCodeBadRequest, "order_dir must be asc or desc")
			return
		}
	}

	// Parse levels
	var levels []string
	if levelsStr := q.Get("levels"); levelsStr != "" {
		levels = strings.Split(levelsStr, ",")
		for i := range levels {
			levels[i] = strings.TrimSpace(strings.ToLower(levels[i]))
		}
	}

	// Parse DSL filter expression (takes precedence over flat filters)
	var filterSQL string
	var filterArgs []any
	filterExpr := q.Get("filter")
	if len(filterExpr) > maxFilterLength {
		jsonError(w, http.StatusBadRequest, errCodeBadRequest, fmt.Sprintf("filter expression too long (max %d chars)", maxFilterLength))
		return
	}
	if filterExpr != "" {
		dsl := query.NewQueryDSL(query.DefaultFields)
		parsed, err := dsl.Parse(filterExpr)
		if err != nil {
			jsonError(w, http.StatusBadRequest, errCodeBadRequest, fmt.Sprintf("invalid filter expression: %v", err))
			return
		}

		builder := query.NewSQLBuilder(query.DefaultFields)
		result, err := builder.Build(parsed)
		if err != nil {
			jsonError(w, http.StatusBadRequest, errCodeBadRequest, fmt.Sprintf("filter conversion error: %v", err))
			return
		}
		filterSQL = result.SQL
		filterArgs = result.Args
	}

	// Build filter - DSL takes precedence over flat filters
	agentID := q.Get("agent_id")
	level := strings.ToLower(q.Get("level"))
	fileType := strings.ToLower(q.Get("type"))
	source := q.Get("source")
	filePath := q.Get("file_path")
	messageContains := q.Get("q")

	if filterExpr != "" {
		agentID = ""
		level = ""
		levels = nil
		fileType = ""
		source = ""
		filePath = ""
		messageContains = ""
	}

	filter := &storage.LogFilter{
		StartTime:       startTime,
		EndTime:         endTime,
		AgentID:         agentID,
		Level:           level,
		Levels:          levels,
		Type:            fileType,
		Source:          source,
		FilePath:        filePath,
		MessageContains: messageContains,
		SearchMode:      searchMode,
		Limit:           perPage,
		Offset:          (page - 1) * perPage,
		OrderBy:         orderBy,
		OrderDesc:       orderDesc,
		FilterExpr:      filterExpr,
		FilterSQL:       filterSQL,
		FilterArgs:      filterArgs,
	}

	// Apply project access filtering
	projectID := q.Get("project_id")
	if h.store != nil {
		userID := middleware.GetUserID(ctx)
		role := middleware.GetRole(ctx)
		access, err := middleware.GetProjectAccess(ctx, userID, role, h.store)
		if err != nil {
			log.Printf("project access error: %v", err)
			jsonError(w, http.StatusInternalServerError, errCodeInternalError, "internal server error")
			return
		}
		if projectID == "" && !access.AllProjects && len(access.ProjectIDs) == 0 {
			jsonError(w, http.StatusForbidden, errCodeNoProjectAccess, "account has no project access")
			return
		}
		if err := access.ApplyToLogFilter(filter, projectID); err != nil {
			if errors.Is(err, middleware.ErrProjectAccessDenied) {
				jsonError(w, http.StatusForbidden, errCodeForbidden, "no access to project")
				return
			}
			log.Printf("project filter error: %v", err)
			jsonError(w, http.StatusInternalServerError, errCodeInternalError, "internal server error")
			return
		}
	} else if projectID != "" {
		// Legacy mode: just apply the filter without access check
		filter.ProjectID = projectID
	}

	// The wait for a large page has its own time, so that the query keeps all of its.
	waitCtx, cancelWait := h.newQueryContext(ctx)
	defer cancelWait()
	hold, err := storage.HoldPage(waitCtx, perPage)
	if err != nil {
		handleStorageError(w, err, "log query error")
		return
	}
	defer hold.Release()

	// Execute query
	queryCtx, cancel := h.newQueryContext(ctx)
	defer cancel()
	result, err := h.logStorage.Logs().Query(queryCtx, filter)
	if err != nil {
		handleStorageError(w, err, "log query error")
		return
	}

	// Calculate total pages
	totalPages := 0
	if result.Total > 0 {
		totalPages = int(math.Ceil(float64(result.Total) / float64(perPage)))
	}

	hold.Writing()
	writeList(w, result.Entries, &ListResponse{
		Total:      result.Total,
		Page:       page,
		PerPage:    perPage,
		TotalPages: totalPages,
	})
}

// writeList answers like jsonOK with list, its items made of the entries one at a
// time: a page of large entries does not fit in memory twice.
func writeList(w http.ResponseWriter, entries []*storage.LogRecord, list *ListResponse) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	suffix := fmt.Sprintf(`,"total":%d,"page":%d,"per_page":%d,"total_pages":%d}}`,
		list.Total, list.Page, list.PerPage, list.TotalPages)
	err := jsonlist.Write(w, `{"data":{"items":`, len(entries), func(i int) any {
		entry := entries[i]
		entries[i] = nil
		return recordToResponse(entry)
	}, suffix)
	if err != nil {
		log.Printf("json encode error: %v", err)
	}
}

// Stats handles GET /api/v1/logs/stats - aggregated statistics.
func (h *Handler) Stats(w http.ResponseWriter, r *http.Request) {
	if h.logStorage == nil {
		jsonError(w, http.StatusServiceUnavailable, errCodeInternalError, "log storage not configured")
		return
	}

	ctx := r.Context()
	q := r.URL.Query()

	// Parse required start time
	startStr := q.Get("start")
	if startStr == "" {
		jsonError(w, http.StatusBadRequest, errCodeBadRequest, "start time is required")
		return
	}
	startTime, err := time.Parse(time.RFC3339, startStr)
	if err != nil {
		jsonError(w, http.StatusBadRequest, errCodeBadRequest, "invalid start time format (use RFC3339)")
		return
	}

	// Parse end time (default: now)
	endTime := time.Now()
	if endStr := q.Get("end"); endStr != "" {
		endTime, err = time.Parse(time.RFC3339, endStr)
		if err != nil {
			jsonError(w, http.StatusBadRequest, errCodeBadRequest, "invalid end time format (use RFC3339)")
			return
		}
	}
	if err := h.validateRange(startTime, endTime); err != nil {
		jsonError(w, http.StatusBadRequest, errCodeBadRequest, err.Error())
		return
	}

	// Parse interval
	interval := "hour"
	if iv := q.Get("interval"); iv != "" {
		if iv != "minute" && iv != "hour" && iv != "day" {
			jsonError(w, http.StatusBadRequest, errCodeBadRequest, "interval must be minute, hour, or day")
			return
		}
		interval = iv
	}

	// Build aggregation filter
	aggFilter := &storage.AggregationFilter{
		StartTime: startTime,
		EndTime:   endTime,
		AgentID:   q.Get("agent_id"),
		Type:      q.Get("type"),
	}

	// Apply project access filtering
	projectID := q.Get("project_id")
	if h.store != nil {
		userID := middleware.GetUserID(ctx)
		role := middleware.GetRole(ctx)
		access, err := middleware.GetProjectAccess(ctx, userID, role, h.store)
		if err != nil {
			log.Printf("project access error: %v", err)
			jsonError(w, http.StatusInternalServerError, errCodeInternalError, "internal server error")
			return
		}
		if err := access.ApplyToAggregationFilter(aggFilter, projectID); err != nil {
			if errors.Is(err, middleware.ErrProjectAccessDenied) {
				jsonError(w, http.StatusForbidden, errCodeForbidden, "no access to project")
				return
			}
			log.Printf("project filter error: %v", err)
			jsonError(w, http.StatusInternalServerError, errCodeInternalError, "internal server error")
			return
		}
	} else if projectID != "" {
		aggFilter.ProjectID = projectID
	}

	// Execute all 4 queries in parallel for ~4x latency improvement
	var (
		errorRates *storage.ErrorRateResult
		topSources []*storage.SourceCount
		volume     []*storage.VolumePoint
		httpStats  *storage.HTTPStatsResult
	)

	queryCtx, cancel := h.newQueryContext(ctx)
	defer cancel()
	g, gCtx := errgroup.WithContext(queryCtx)

	g.Go(func() error {
		var err error
		errorRates, err = h.logStorage.Logs().GetErrorRates(gCtx, aggFilter)
		if err != nil {
			log.Printf("error rates query error: %v", err)
		}
		return err
	})

	g.Go(func() error {
		var err error
		topSources, err = h.logStorage.Logs().GetTopSources(gCtx, aggFilter, 10)
		if err != nil {
			log.Printf("top sources query error: %v", err)
		}
		return err
	})

	g.Go(func() error {
		var err error
		volume, err = h.logStorage.Logs().GetLogVolume(gCtx, aggFilter, interval)
		if err != nil {
			log.Printf("log volume query error: %v", err)
		}
		return err
	})

	g.Go(func() error {
		var err error
		httpStats, err = h.logStorage.Logs().GetHTTPStats(gCtx, aggFilter)
		if err != nil {
			log.Printf("http stats query error: %v", err)
		}
		return err
	})

	if err := g.Wait(); err != nil {
		handleStorageError(w, err, "stats query error")
		return
	}

	// Build response
	resp := &StatsResponse{
		ErrorRates: &ErrorRatesResponse{
			TotalLogs:    errorRates.TotalLogs,
			ErrorCount:   errorRates.ErrorCount,
			WarningCount: errorRates.WarningCount,
			FatalCount:   errorRates.FatalCount,
			ErrorRate:    errorRates.ErrorRate,
		},
		TopSources: make([]*SourceResponse, len(topSources)),
		Volume:     make([]*VolumeResponse, len(volume)),
	}

	for i, src := range topSources {
		resp.TopSources[i] = &SourceResponse{
			Source:     src.Source,
			Count:      src.Count,
			ErrorCount: src.ErrorCount,
		}
	}

	for i, vol := range volume {
		resp.Volume[i] = &VolumeResponse{
			Timestamp:  vol.Timestamp.Format(time.RFC3339),
			TotalCount: vol.TotalCount,
			ErrorCount: vol.ErrorCount,
		}
	}

	// Add HTTP stats if available
	if httpStats != nil {
		resp.HTTPStats = &HTTPStatsResponse{
			Total2xx: httpStats.Total2xx,
			Total3xx: httpStats.Total3xx,
			Total4xx: httpStats.Total4xx,
			Total5xx: httpStats.Total5xx,
		}
		if len(httpStats.TopURIs) > 0 {
			resp.HTTPStats.TopURIs = make([]*URIResponse, len(httpStats.TopURIs))
			for i, uri := range httpStats.TopURIs {
				resp.HTTPStats.TopURIs[i] = &URIResponse{
					URI:   uri.URI,
					Count: uri.Count,
				}
			}
		}
	}

	jsonOK(w, resp)
}

// Stream handles GET /api/v1/logs/stream - SSE streaming of logs.
func (h *Handler) Stream(w http.ResponseWriter, r *http.Request) {
	if h.logStorage == nil {
		jsonError(w, http.StatusServiceUnavailable, errCodeInternalError, "log storage not configured")
		return
	}

	// Check for SSE support
	flusher, ok := w.(http.Flusher)
	if !ok {
		jsonError(w, http.StatusInternalServerError, errCodeInternalError, "streaming not supported")
		return
	}

	ctx := r.Context()
	q := r.URL.Query()

	// Parse start time (default: last 5 minutes)
	startTime := time.Now().Add(-5 * time.Minute)
	if startStr := q.Get("start"); startStr != "" {
		var err error
		startTime, err = time.Parse(time.RFC3339, startStr)
		if err != nil {
			jsonError(w, http.StatusBadRequest, errCodeBadRequest, "invalid start time format (use RFC3339)")
			return
		}
	}
	if h.maxQueryRange > 0 && time.Since(startTime) > h.maxQueryRange {
		jsonError(w, http.StatusBadRequest, errCodeBadRequest, fmt.Sprintf("start time too old (max lookback %s)", h.maxQueryRange))
		return
	}

	// Parse search mode
	searchMode := storage.SearchModeToken
	if modeStr := q.Get("search_mode"); modeStr != "" {
		switch strings.ToLower(modeStr) {
		case "token":
			searchMode = storage.SearchModeToken
		case "substring":
			searchMode = storage.SearchModeSubstring
		case "phrase":
			searchMode = storage.SearchModePhrase
		default:
			jsonError(w, http.StatusBadRequest, errCodeBadRequest, "search_mode must be token, substring, or phrase")
			return
		}
	}

	// Parse levels
	var levels []string
	if levelsStr := q.Get("levels"); levelsStr != "" {
		levels = strings.Split(levelsStr, ",")
		for i := range levels {
			levels[i] = strings.TrimSpace(strings.ToLower(levels[i]))
		}
	}

	// Build base filter
	baseFilter := &storage.LogFilter{
		AgentID:         q.Get("agent_id"),
		Level:           strings.ToLower(q.Get("level")),
		Levels:          levels,
		Type:            strings.ToLower(q.Get("type")),
		Source:          q.Get("source"),
		MessageContains: q.Get("q"),
		SearchMode:      searchMode,
		Limit:           100,
		SkipTotal:       true,
		OrderBy:         "timestamp",
		OrderDesc:       false, // ASC for streaming
	}

	// Apply project access filtering
	projectID := q.Get("project_id")
	userID := middleware.GetUserID(ctx)
	if h.store != nil {
		role := middleware.GetRole(ctx)
		access, err := middleware.GetProjectAccess(ctx, userID, role, h.store)
		if err != nil {
			log.Printf("project access error: %v", err)
			jsonError(w, http.StatusInternalServerError, errCodeInternalError, "internal server error")
			return
		}
		if err := access.ApplyToLogFilter(baseFilter, projectID); err != nil {
			if errors.Is(err, middleware.ErrProjectAccessDenied) {
				jsonError(w, http.StatusForbidden, errCodeForbidden, "no access to project")
				return
			}
			log.Printf("project filter error: %v", err)
			jsonError(w, http.StatusInternalServerError, errCodeInternalError, "internal server error")
			return
		}
	} else if projectID != "" {
		baseFilter.ProjectID = projectID
	}

	if err := storage.CheckSearchText(baseFilter.MessageContains, baseFilter.SearchMode); err != nil {
		jsonError(w, http.StatusBadRequest, errCodeBadRequest, err.Error())
		return
	}

	// Set SSE headers
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	flusher.Flush()

	// Create SSE writer
	sse := NewSSEWriter(w, flusher)

	// Position of the last sent entry
	position := storage.LogPosition{Timestamp: startTime}

	// Heartbeat interval
	heartbeatInterval := 15 * time.Second
	lastHeartbeat := time.Now()

	// Stream timeout
	deadline := time.Now().Add(h.streamMaxDuration)

	// Main loop
	ticker := time.NewTicker(h.streamPollInterval)
	defer ticker.Stop()

	const maxPagesPerTick = 5
	failures := 0
	pagesLeft := 0
	for {
		if pagesLeft == 0 {
			select {
			case <-ctx.Done():
				// Client disconnected
				return

			case <-ticker.C:
				pagesLeft = maxPagesPerTick
			}
		}
		if ctx.Err() != nil {
			return
		}
		pagesLeft--

		// Check timeout
		if time.Now().After(deadline) {
			sse.SendEvent("close", `{"reason":"timeout"}`)
			return
		}

		// Build filter with time range and refresh account/project access
		filter := *baseFilter
		filter.StartTime = position.Timestamp
		filter.After = &position
		filter.EndTime = time.Now()
		if h.store != nil && userID != "" {
			role := middleware.GetRole(ctx)
			if h.store.Users() != nil {
				user, userErr := h.store.Users().GetByID(ctx, userID)
				if userErr != nil {
					if ctx.Err() != nil {
						return
					}
					log.Printf("stream user lookup error: %v", userErr)
					sse.SendEvent("close", `{"reason":"access_error"}`)
					return
				}
				tokenVersion := middleware.GetTokenVersion(ctx)
				isSession := middleware.GetClaims(ctx) == nil
				if user == nil || (tokenVersion > 0 && user.TokenVersion > 0 && tokenVersion != user.TokenVersion) || (isSession && user.Role != role) {
					sse.SendEvent("close", `{"reason":"unauthorized"}`)
					return
				}
				role = user.Role
			}
			access, accErr := middleware.GetProjectAccess(ctx, userID, role, h.store)
			if accErr != nil {
				if ctx.Err() != nil {
					return
				}
				log.Printf("stream project access error: %v", accErr)
				sse.SendEvent("close", `{"reason":"access_error"}`)
				return
			}
			filter.ProjectID = ""
			filter.ProjectIDs = nil
			filter.IncludeUnassigned = false
			if err := access.ApplyToLogFilter(&filter, projectID); err != nil {
				sse.SendEvent("close", `{"reason":"forbidden"}`)
				return
			}
		}

		// Query for new logs
		queryCtx, cancel := h.newQueryContext(ctx)
		result, err := h.logStorage.Logs().Query(queryCtx, &filter)
		cancel()
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			pagesLeft = 0
			failures++
			log.Printf("stream query error: %v", err)
			if !errors.Is(err, storage.ErrQueryTooLarge) && (failures >= 3 || !storage.Reachable(ctx, h.logStorage)) {
				if ctx.Err() != nil { // the ping was cut off, not refused
					return
				}
				sse.SendEvent("close", `{"reason":"storage_unreachable"}`)
				return
			}
			if isTimeoutError(err) {
				sse.SendEvent("error", `{"code":"TIMEOUT","message":"stream query timed out"}`)
			} else if errors.Is(err, storage.ErrQueryTooLarge) {
				sse.SendEvent("error", `{"code":"BAD_REQUEST","message":"query needs too much memory, narrow the time range or filter"}`)
				return
			}
			continue
		}

		failures = 0
		if !result.HasMore || len(result.Entries) == 0 {
			pagesLeft = 0
		}
		// Send new logs
		for _, entry := range result.Entries {
			resp := recordToResponse(entry)
			data, _ := json.Marshal(resp)
			if err := sse.SendEvent("log", string(data)); err != nil {
				return // Client disconnected
			}

			position = storage.LogPosition{Timestamp: entry.Timestamp, ID: entry.ID}
		}

		// Send heartbeat if needed
		if time.Since(lastHeartbeat) >= heartbeatInterval {
			if err := sse.SendEvent("heartbeat", `{"timestamp":"`+time.Now().Format(time.RFC3339)+`"}`); err != nil {
				return
			}
			lastHeartbeat = time.Now()
		}
	}
}

// Context handles GET /api/v1/logs/{id}/context - surrounding logs.
func (h *Handler) Context(w http.ResponseWriter, r *http.Request) {
	if h.logStorage == nil {
		jsonError(w, http.StatusServiceUnavailable, errCodeInternalError, "log storage not configured")
		return
	}

	ctx := r.Context()
	id := chi.URLParam(r, "id")
	if id == "" {
		jsonError(w, http.StatusBadRequest, errCodeBadRequest, "log id is required")
		return
	}

	q := r.URL.Query()

	// Parse before/after counts
	before := parseIntDefault(q.Get("before"), 10)
	if before > 50 {
		before = 50
	}
	after := parseIntDefault(q.Get("after"), 10)
	if after > 50 {
		after = 50
	}

	beforeCursor := q.Get("before_cursor")
	afterCursor := q.Get("after_cursor")

	// Get anchor log first
	queryCtx, cancel := h.newQueryContext(ctx)
	defer cancel()
	anchor, err := h.logStorage.Logs().GetByID(queryCtx, id)
	if err != nil {
		handleStorageError(w, err, "get log by id error")
		return
	}
	if anchor == nil {
		jsonError(w, http.StatusNotFound, "NOT_FOUND", "log not found")
		return
	}

	// Check project access
	if h.store != nil {
		userID := middleware.GetUserID(ctx)
		role := middleware.GetRole(ctx)
		access, err := middleware.GetProjectAccess(ctx, userID, role, h.store)
		if err != nil {
			log.Printf("project access error: %v", err)
			jsonError(w, http.StatusInternalServerError, errCodeInternalError, "internal server error")
			return
		}
		if !access.CanAccessProject(anchor.ProjectID) {
			// Don't leak existence - return 404
			jsonError(w, http.StatusNotFound, "NOT_FOUND", "log not found")
			return
		}
	}

	// Fetch context
	result, err := h.logStorage.Logs().GetContext(queryCtx, &storage.ContextFilter{
		Target:       anchor,
		TargetID:     id,
		ProjectID:    anchor.ProjectID,
		AgentID:      anchor.AgentID,
		Timestamp:    anchor.Timestamp,
		Before:       before,
		After:        after,
		BeforeCursor: beforeCursor,
		AfterCursor:  afterCursor,
	})
	if err != nil {
		handleStorageError(w, err, "get context error")
		return
	}
	if result == nil || result.Target == nil {
		jsonError(w, http.StatusNotFound, "NOT_FOUND", "log not found")
		return
	}

	// Convert to response
	resp := &ContextResponse{
		Target:        recordToResponse(result.Target),
		Before:        make([]*LogResponse, len(result.Before)),
		After:         make([]*LogResponse, len(result.After)),
		HasMoreBefore: result.HasMoreBefore,
		HasMoreAfter:  result.HasMoreAfter,
		BeforeCursor:  result.BeforeCursor,
		AfterCursor:   result.AfterCursor,
	}

	for i, entry := range result.Before {
		resp.Before[i] = recordToResponse(entry)
	}
	for i, entry := range result.After {
		resp.After[i] = recordToResponse(entry)
	}

	jsonOK(w, resp)
}

// parseIntDefault parses an int from string, returning default if empty/invalid.
func parseIntDefault(s string, def int) int {
	if s == "" {
		return def
	}
	v, err := strconv.Atoi(s)
	if err != nil || v < 0 {
		return def
	}
	return v
}

// recordToResponse converts a LogRecord to LogResponse.
func recordToResponse(r *storage.LogRecord) *LogResponse {
	resp := &LogResponse{
		ID:         r.ID,
		ProjectID:  r.ProjectID,
		Timestamp:  r.Timestamp.Format(time.RFC3339),
		Level:      r.Level,
		Message:    r.Message,
		Source:     r.Source,
		Type:       r.Type,
		AgentID:    r.AgentID,
		FilePath:   r.FilePath,
		LineNumber: r.LineNumber,
		Fields:     r.Fields,
		Labels:     r.Labels,
	}

	// Only include HTTP fields if they have values
	if r.HTTPStatus > 0 {
		resp.HTTPStatus = r.HTTPStatus
	}
	if r.HTTPMethod != "" {
		resp.HTTPMethod = r.HTTPMethod
	}
	if r.URI != "" {
		resp.URI = r.URI
	}

	return resp
}
