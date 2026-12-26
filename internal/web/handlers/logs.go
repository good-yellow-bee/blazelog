package handlers

import (
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/good-yellow-bee/blazelog/internal/api/middleware"
	"github.com/good-yellow-bee/blazelog/internal/jsonlist"
	"github.com/good-yellow-bee/blazelog/internal/models"
	"github.com/good-yellow-bee/blazelog/internal/query"
	"github.com/good-yellow-bee/blazelog/internal/storage"
	"github.com/good-yellow-bee/blazelog/internal/web/templates/pages"
	"github.com/gorilla/csrf"
)

const maxFilterLength = 1000
const MaxStreamDuration = 30 * time.Minute

func (h *Handler) ShowLogs(w http.ResponseWriter, r *http.Request) {
	sess := GetSession(r)
	if sess == nil {
		http.Redirect(w, r, "/login", http.StatusFound)
		return
	}

	pages.Logs(sess, csrf.Token(r), middleware.GetCSPNonce(r.Context())).Render(r.Context(), w)
}

// LogItem represents a log entry in web responses
type LogItem struct {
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

// ContextResponse wraps logs surrounding the anchor log.
type ContextResponse struct {
	Target        *LogItem   `json:"target"`
	Before        []*LogItem `json:"before"`
	After         []*LogItem `json:"after"`
	HasMoreBefore bool       `json:"has_more_before"`
	HasMoreAfter  bool       `json:"has_more_after"`
	BeforeCursor  string     `json:"before_cursor,omitempty"`
	AfterCursor   string     `json:"after_cursor,omitempty"`
}

func (h *Handler) GetLogsData(w http.ResponseWriter, r *http.Request) {
	sess := GetSession(r)
	if sess == nil {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}

	ctx := r.Context()
	q := r.URL.Query()

	filter, err := parseLogFilter(q)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	// Parse pagination
	page := 1
	if pageStr := q.Get("page"); pageStr != "" {
		page, _ = strconv.Atoi(pageStr)
		if page < 1 {
			page = 1
		}
	}

	perPage := 50
	if ppStr := q.Get("per_page"); ppStr != "" {
		perPage, _ = strconv.Atoi(ppStr)
		if perPage < 1 || perPage > 1000 {
			perPage = 50
		}
	}
	if page-1 > math.MaxInt/perPage {
		http.Error(w, "invalid page number", http.StatusBadRequest)
		return
	}

	filter.Limit = perPage
	filter.Offset = (page - 1) * perPage

	// Apply project access filtering
	if h.storage != nil {
		role := models.ParseRole(sess.Role)
		access, err := middleware.GetProjectAccess(ctx, sess.UserID, role, h.storage)
		if err != nil {
			serverError(w, "failed to get project access", err)
			return
		}
		if err := access.ApplyToLogFilter(filter, q.Get("project_id")); err != nil {
			if errors.Is(err, middleware.ErrProjectAccessDenied) {
				http.Error(w, "no access to project", http.StatusForbidden)
				return
			}
			serverError(w, "failed to apply project filter", err)
			return
		}
	}

	if h.logStorage == nil {
		logStorageError(w, logStorageNotSetUp)
		return
	}

	hold, err := storage.HoldPage(ctx, filter.Limit)
	if err != nil {
		h.queryError(ctx, w, err)
		return
	}
	defer hold.Release()
	result, err := h.logStorage.Logs().Query(ctx, filter)
	if err != nil {
		h.queryError(ctx, w, err)
		return
	}

	hold.Writing()
	w.Header().Set("Content-Type", "application/json")
	suffix := fmt.Sprintf(`,"total":%d,"page":%d,"per_page":%d,"total_pages":%d}`,
		result.Total, page, perPage, int(math.Ceil(float64(result.Total)/float64(perPage))))
	writeLogItems(w, `{"items":`, result.Entries, suffix)
}

// writeLogItems writes the entries as a JSON array between prefix and suffix, one
// at a time: a page of large entries does not fit in memory twice.
func writeLogItems(w io.Writer, prefix string, entries []*storage.LogRecord, suffix string) {
	err := jsonlist.Write(w, prefix, len(entries), func(i int) any {
		entry := entries[i]
		entries[i] = nil
		return recordToLogItem(entry)
	}, suffix)
	if err != nil {
		log.Printf("json encode error: %v", err)
	}
}

// parseLogFilter reads the time range and filters of the log viewer. Its errors
// can be shown to the user.
func parseLogFilter(q url.Values) (*storage.LogFilter, error) {
	if q.Get("start") == "" {
		return nil, errors.New("start time is required")
	}
	startTime, err := time.Parse(time.RFC3339, q.Get("start"))
	if err != nil || startTime.IsZero() {
		return nil, errors.New("invalid start time format")
	}
	endTime := time.Now()
	if endStr := q.Get("end"); endStr != "" {
		if endTime, err = time.Parse(time.RFC3339, endStr); err != nil || endTime.IsZero() {
			return nil, errors.New("invalid end time format")
		}
	}

	filter := &storage.LogFilter{
		StartTime: startTime,
		EndTime:   endTime,
		OrderBy:   "timestamp",
		OrderDesc: true,
	}

	// A filter expression takes precedence over the single filters.
	if expr := q.Get("filter"); expr != "" {
		return filter, setExpression(filter, expr)
	}

	filter.SearchMode = searchMode(q)
	filter.Level = strings.ToLower(q.Get("level"))
	filter.Type = strings.ToLower(q.Get("type"))
	filter.Source = q.Get("source")
	filter.MessageContains = q.Get("q")
	return filter, nil
}

// setExpression puts the filter expression into the filter. Its errors can be
// shown to the user.
func setExpression(filter *storage.LogFilter, expr string) error {
	if len(expr) > maxFilterLength {
		return fmt.Errorf("filter too long (max %d chars)", maxFilterLength)
	}
	parsed, err := query.NewQueryDSL(query.DefaultFields).Parse(expr)
	if err != nil {
		return fmt.Errorf("invalid filter: %w", err)
	}
	built, err := query.NewSQLBuilder(query.DefaultFields).Build(parsed)
	if err != nil {
		return fmt.Errorf("filter error: %w", err)
	}
	filter.FilterExpr = expr
	filter.FilterSQL = built.SQL
	filter.FilterArgs = built.Args
	return nil
}

// searchMode reads how the search text of a request is to be matched.
func searchMode(q url.Values) storage.SearchMode {
	switch strings.ToLower(q.Get("search_mode")) {
	case "substring":
		return storage.SearchModeSubstring
	case "phrase":
		return storage.SearchModePhrase
	}
	return storage.SearchModeToken
}

func (h *Handler) Context(w http.ResponseWriter, r *http.Request) {
	sess := GetSession(r)
	if sess == nil {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	if h.logStorage == nil {
		logStorageError(w, logStorageNotSetUp)
		return
	}

	ctx := r.Context()
	id := chi.URLParam(r, "id")
	if id == "" {
		http.Error(w, "log id is required", http.StatusBadRequest)
		return
	}

	q := r.URL.Query()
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

	anchor, err := h.logStorage.Logs().GetByID(ctx, id)
	if err != nil {
		h.queryError(ctx, w, err)
		return
	}
	if anchor == nil {
		http.Error(w, "log not found", http.StatusNotFound)
		return
	}

	if h.storage != nil {
		role := models.ParseRole(sess.Role)
		access, err := middleware.GetProjectAccess(ctx, sess.UserID, role, h.storage)
		if err != nil {
			log.Printf("project access error: %v", err)
			http.Error(w, "internal server error", http.StatusInternalServerError)
			return
		}
		if !access.CanAccessProject(anchor.ProjectID) {
			http.Error(w, "log not found", http.StatusNotFound)
			return
		}
	}

	result, err := h.logStorage.Logs().GetContext(ctx, &storage.ContextFilter{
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
		h.queryError(ctx, w, err)
		return
	}
	if result == nil || result.Target == nil {
		http.Error(w, "log not found", http.StatusNotFound)
		return
	}

	resp := &ContextResponse{
		Target:        recordToLogItem(result.Target),
		Before:        make([]*LogItem, len(result.Before)),
		After:         make([]*LogItem, len(result.After)),
		HasMoreBefore: result.HasMoreBefore,
		HasMoreAfter:  result.HasMoreAfter,
		BeforeCursor:  result.BeforeCursor,
		AfterCursor:   result.AfterCursor,
	}

	for i, entry := range result.Before {
		resp.Before[i] = recordToLogItem(entry)
	}
	for i, entry := range result.After {
		resp.After[i] = recordToLogItem(entry)
	}

	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(resp); err != nil {
		log.Printf("json encode error: %v", err)
	}
}

func recordToLogItem(r *storage.LogRecord) *LogItem {
	item := &LogItem{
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
	if r.HTTPStatus > 0 {
		item.HTTPStatus = r.HTTPStatus
	}
	if r.HTTPMethod != "" {
		item.HTTPMethod = r.HTTPMethod
	}
	if r.URI != "" {
		item.URI = r.URI
	}
	return item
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

const (
	logStorageNotSetUp    = "Log storage is not set up on this server. Ask your administrator."
	logStorageUnreachable = "Log storage cannot be reached. Try again later."
)

// serverError answers 500 with the message and logs its cause.
func serverError(w http.ResponseWriter, message string, err error) {
	log.Printf("%s: %v", message, err)
	http.Error(w, message, http.StatusInternalServerError)
}

// logStorageError answers in JSON, because the pages hide the text of a plain 503.
func logStorageError(w http.ResponseWriter, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusServiceUnavailable)
	body := map[string]any{"error": map[string]string{"message": message}}
	if err := json.NewEncoder(w).Encode(body); err != nil {
		log.Printf("json encode error: %v", err)
	}
}

func (h *Handler) queryError(ctx context.Context, w http.ResponseWriter, err error) {
	// The client left: there is nobody to answer and nothing went wrong.
	if errors.Is(ctx.Err(), context.Canceled) {
		return
	}
	log.Printf("log query error: %v", err)
	if errors.Is(err, storage.ErrQueryTooLarge) {
		http.Error(w, "query needs too much memory, choose a shorter time range", http.StatusBadRequest)
		return
	}
	if errors.Is(err, storage.ErrSearchText) || errors.Is(err, storage.ErrLogID) {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if errors.Is(err, storage.ErrFilter) {
		http.Error(w, storage.ErrFilter.Error(), http.StatusBadRequest)
		return
	}
	if !storage.Reachable(ctx, h.logStorage) {
		logStorageError(w, logStorageUnreachable)
		return
	}
	if errors.Is(err, context.DeadlineExceeded) {
		http.Error(w, "The query took too long.", http.StatusGatewayTimeout)
		return
	}
	http.Error(w, "internal server error", http.StatusInternalServerError)
}

func (h *Handler) ExportLogs(w http.ResponseWriter, r *http.Request) {
	sess := GetSession(r)
	if sess == nil {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}

	// Rate limit exports (10 per minute)
	if h.exportLimiter != nil && !h.exportLimiter.Allow() {
		http.Error(w, "export rate limit exceeded, try again later", http.StatusTooManyRequests)
		return
	}

	ctx := r.Context()
	q := r.URL.Query()

	filter, err := parseLogFilter(q)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	// Parse format
	format := q.Get("format")
	if format != "json" && format != "csv" {
		format = "json"
	}

	// Parse limit
	limit := 1000
	if limitStr := q.Get("limit"); limitStr != "" {
		limit, _ = strconv.Atoi(limitStr)
		if limit < 1 || limit > 10000 {
			limit = 1000
		}
	}

	filter.Limit = limit
	filter.SkipTotal = true

	// Apply project access filtering
	if h.storage != nil {
		role := models.ParseRole(sess.Role)
		access, err := middleware.GetProjectAccess(ctx, sess.UserID, role, h.storage)
		if err != nil {
			serverError(w, "failed to get project access", err)
			return
		}
		if err := access.ApplyToLogFilter(filter, q.Get("project_id")); err != nil {
			if errors.Is(err, middleware.ErrProjectAccessDenied) {
				http.Error(w, "no access to project", http.StatusForbidden)
				return
			}
			serverError(w, "failed to apply project filter", err)
			return
		}
	}

	if h.logStorage == nil {
		logStorageError(w, logStorageNotSetUp)
		return
	}

	hold, err := storage.HoldPage(ctx, filter.Limit)
	if err != nil {
		h.queryError(ctx, w, err)
		return
	}
	defer hold.Release()
	var entries []*storage.LogRecord
	result, err := h.logStorage.Logs().Query(ctx, filter)
	if err != nil {
		h.queryError(ctx, w, err)
		return
	}
	if result != nil {
		entries = result.Entries
	}

	hold.Writing()

	// Generate filename
	filename := fmt.Sprintf("logs-export-%s.%s", time.Now().Format("2006-01-02"), format)

	if format == "csv" {
		w.Header().Set("Content-Type", "text/csv")
		w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%s", filename))
		h.writeCSV(w, entries)
	} else {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%s", filename))
		h.writeJSON(w, entries)
	}
}

func (h *Handler) writeJSON(w http.ResponseWriter, entries []*storage.LogRecord) {
	writeLogItems(w, "", entries, "")
}

func (h *Handler) writeCSV(w http.ResponseWriter, entries []*storage.LogRecord) {
	writer := csv.NewWriter(w)
	defer writer.Flush()

	// Header
	if err := writer.Write([]string{"timestamp", "project_id", "level", "source", "type", "message", "file_path", "http_status", "http_method", "uri"}); err != nil {
		log.Printf("csv header write error: %v", err)
		return
	}

	// Rows
	for _, e := range entries {
		if err := writer.Write([]string{
			e.Timestamp.Format(time.RFC3339),
			e.ProjectID,
			e.Level,
			e.Source,
			e.Type,
			e.Message,
			e.FilePath,
			strconv.Itoa(e.HTTPStatus),
			e.HTTPMethod,
			e.URI,
		}); err != nil {
			log.Printf("csv row write error: %v", err)
			return
		}
	}
}

// ProjectListItem represents a project for dropdown selection.
type ProjectListItem struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// GetProjects returns accessible projects for the current user.
func (h *Handler) GetProjects(w http.ResponseWriter, r *http.Request) {
	sess := GetSession(r)
	if sess == nil {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}

	ctx := r.Context()
	var rawProjects []*models.Project

	if h.storage != nil {
		role := models.ParseRole(sess.Role)
		access, err := middleware.GetProjectAccess(ctx, sess.UserID, role, h.storage)
		if err != nil {
			serverError(w, "failed to get project access", err)
			return
		}

		if access.AllProjects {
			rawProjects, err = h.storage.Projects().List(ctx)
		} else {
			rawProjects, err = h.storage.Projects().GetProjectsForUser(ctx, sess.UserID)
		}
		if err != nil {
			serverError(w, "failed to get projects", err)
			return
		}
	}

	projects := make([]*ProjectListItem, len(rawProjects))
	for i, p := range rawProjects {
		projects[i] = &ProjectListItem{ID: p.ID, Name: p.Name}
	}

	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(projects); err != nil {
		log.Printf("json encode error: %v", err)
		return
	}
}

func (h *Handler) StreamLogs(w http.ResponseWriter, r *http.Request) {
	sess := GetSession(r)
	if sess == nil {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}

	// Check SSE support
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming not supported", http.StatusInternalServerError)
		return
	}

	ctx := r.Context()
	q := r.URL.Query()

	// Parse start time (default: last 5 minutes)
	startTime := time.Now().Add(-5 * time.Minute)
	if startStr := q.Get("start"); startStr != "" {
		if parsed, err := time.Parse(time.RFC3339, startStr); err == nil {
			startTime = parsed
		}
	}

	// Build base filter
	projectID := q.Get("project_id")
	baseFilter := &storage.LogFilter{
		Limit:     100,
		SkipTotal: true,
		OrderBy:   "timestamp",
		OrderDesc: false, // ASC for streaming
	}
	if expr := q.Get("filter"); expr != "" {
		if err := setExpression(baseFilter, expr); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
	} else {
		baseFilter.Level = strings.ToLower(q.Get("level"))
		baseFilter.Type = strings.ToLower(q.Get("type"))
		baseFilter.Source = q.Get("source")
		baseFilter.MessageContains = q.Get("q")
		baseFilter.SearchMode = searchMode(q)
	}

	// Apply project access filtering
	if h.storage != nil {
		role := models.ParseRole(sess.Role)
		access, err := middleware.GetProjectAccess(ctx, sess.UserID, role, h.storage)
		if err != nil {
			serverError(w, "failed to get project access", err)
			return
		}
		if err := access.ApplyToLogFilter(baseFilter, projectID); err != nil {
			if errors.Is(err, middleware.ErrProjectAccessDenied) {
				http.Error(w, "no access to project", http.StatusForbidden)
				return
			}
			serverError(w, "failed to apply project filter", err)
			return
		}
	}

	if err := storage.CheckSearchText(baseFilter.MessageContains, baseFilter.SearchMode); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	if h.logStorage == nil {
		logStorageError(w, logStorageNotSetUp)
		return
	}

	// Set SSE headers
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	flusher.Flush()

	// Position of the last sent entry
	position := storage.LogPosition{Timestamp: startTime}
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()

	heartbeatInterval := 15 * time.Second
	lastHeartbeat := time.Now()

	// Max stream duration timeout
	deadline := time.Now().Add(MaxStreamDuration)
	streamTimeout := time.After(MaxStreamDuration)

	const maxPagesPerTick = 5
	failures := 0
	pagesLeft := 0
	for {
		if pagesLeft == 0 {
			select {
			case <-ctx.Done():
				return

			case <-streamTimeout:
			case <-ticker.C:
				pagesLeft = maxPagesPerTick
			}
		}
		if ctx.Err() != nil {
			return
		}
		if !time.Now().Before(deadline) {
			fmt.Fprint(w, "event: timeout\ndata: {\"message\":\"stream max duration reached\"}\n\n")
			flusher.Flush()
			return
		}
		pagesLeft--

		if _, ok := h.sessions.Get(sess.ID); !ok {
			fmt.Fprint(w, "event: close\ndata: {\"reason\":\"unauthorized\"}\n\n")
			flusher.Flush()
			return
		}
		// Query new logs with refreshed account and project access
		filter := *baseFilter
		filter.StartTime = position.Timestamp
		filter.After = &position
		filter.EndTime = time.Now()
		if h.storage != nil {
			role := models.ParseRole(sess.Role)
			if h.storage.Users() != nil {
				user, userErr := h.storage.Users().GetByID(ctx, sess.UserID)
				if userErr != nil {
					if ctx.Err() != nil {
						return
					}
					log.Printf("streaming logs user lookup error: %v", userErr)
					fmt.Fprintf(w, "event: close\ndata: {\"reason\":\"access_error\"}\n\n")
					flusher.Flush()
					return
				}
				if user == nil || user.Role != role || (user.TokenVersion > 0 && sess.TokenVersion != user.TokenVersion) {
					fmt.Fprintf(w, "event: close\ndata: {\"reason\":\"unauthorized\"}\n\n")
					flusher.Flush()
					return
				}
			}
			access, accErr := middleware.GetProjectAccess(ctx, sess.UserID, role, h.storage)
			if accErr != nil {
				if ctx.Err() != nil {
					return
				}
				log.Printf("streaming logs project access error: %v", accErr)
				fmt.Fprintf(w, "event: close\ndata: {\"reason\":\"access_error\"}\n\n")
				flusher.Flush()
				return
			}
			filter.ProjectID = ""
			filter.ProjectIDs = nil
			filter.IncludeUnassigned = false
			if err := access.ApplyToLogFilter(&filter, projectID); err != nil {
				fmt.Fprintf(w, "event: close\ndata: {\"reason\":\"forbidden\"}\n\n")
				flusher.Flush()
				return
			}
		}

		result, err := h.logStorage.Logs().Query(ctx, &filter)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			pagesLeft = 0
			failures++
			log.Printf("streaming logs query error: %v", err)
			if errors.Is(err, storage.ErrQueryTooLarge) {
				fmt.Fprintf(w, "event: close\ndata: {\"message\":\"query needs too much memory, choose a shorter time range\"}\n\n")
				flusher.Flush()
				return
			}
			// The same filter would be refused again every second.
			if errors.Is(err, storage.ErrFilter) {
				fmt.Fprintf(w, "event: close\ndata: {\"message\":\"%s\"}\n\n", storage.ErrFilter)
				flusher.Flush()
				return
			}
			if failures >= 3 || !storage.Reachable(ctx, h.logStorage) {
				if ctx.Err() != nil { // the ping was cut off, not refused
					return
				}
				fmt.Fprintf(w, "event: close\ndata: {\"message\":\"%s\"}\n\n", logStorageUnreachable)
				flusher.Flush()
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
			position = storage.LogPosition{Timestamp: entry.Timestamp, ID: entry.ID}

			item := recordToLogItem(entry)
			data, err := json.Marshal(item)
			if err != nil {
				log.Printf("streaming logs marshal error: %v", err)
				continue
			}
			if _, err := fmt.Fprintf(w, "event: log\ndata: %s\n\n", data); err != nil {
				return
			}
			flusher.Flush()
		}

		// Heartbeat
		if time.Since(lastHeartbeat) >= heartbeatInterval {
			if _, err := fmt.Fprintf(w, "event: heartbeat\ndata: {\"timestamp\":\"%s\"}\n\n", time.Now().Format(time.RFC3339)); err != nil {
				return
			}
			flusher.Flush()
			lastHeartbeat = time.Now()
		}
	}
}
