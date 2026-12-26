package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"sync"
	"time"

	"github.com/good-yellow-bee/blazelog/internal/api/middleware"
	"github.com/good-yellow-bee/blazelog/internal/features"
	"github.com/good-yellow-bee/blazelog/internal/models"
	"github.com/good-yellow-bee/blazelog/internal/storage"
	"github.com/good-yellow-bee/blazelog/internal/web/templates/pages"
	"github.com/gorilla/csrf"
)

// parseTimeRange converts a time range string to start/end times and aggregation interval
func parseTimeRange(rangeStr string) (start, end time.Time, interval string) {
	end = time.Now()
	switch rangeStr {
	case "15m":
		return end.Add(-15 * time.Minute), end, "minute"
	case "1h":
		return end.Add(-time.Hour), end, "minute"
	case "6h":
		return end.Add(-6 * time.Hour), end, "hour"
	case "24h":
		return end.Add(-24 * time.Hour), end, "hour"
	case "7d":
		return end.Add(-7 * 24 * time.Hour), end, "day"
	case "30d":
		return end.Add(-30 * 24 * time.Hour), end, "day"
	default:
		return end.Add(-24 * time.Hour), end, "hour"
	}
}

func (h *Handler) ShowDashboard(w http.ResponseWriter, r *http.Request) {
	sess := GetSession(r)
	if sess == nil {
		http.Redirect(w, r, "/login", http.StatusFound)
		return
	}

	// Fetch real stats for initial page render
	stats := pages.DashboardStats{}
	var access *middleware.ProjectAccess
	if h.storage != nil {
		role := models.ParseRole(sess.Role)
		var err error
		access, err = middleware.GetProjectAccess(r.Context(), sess.UserID, role, h.storage)
		if err != nil {
			serverError(w, "failed to get project access", err)
			return
		}
	}
	stats.Unavailable = h.logStorage == nil
	if h.logStorage != nil {
		ctx := r.Context()
		filter := &storage.AggregationFilter{
			StartTime: time.Now().Add(-24 * time.Hour),
			EndTime:   time.Now(),
		}
		if access != nil {
			if err := access.ApplyToAggregationFilter(filter, ""); err != nil {
				log.Printf("warning: dashboard aggregation filter error: %v", err)
			}
		}
		rates, err := h.logStorage.Logs().GetErrorRates(ctx, filter)
		if err != nil {
			log.Printf("dashboard stats error: %v", err)
			stats.Unavailable = true
		} else if rates != nil {
			stats.TotalLogs = int(rates.TotalLogs)
			stats.ErrorCount = int(rates.ErrorCount)
			stats.WarningCount = int(rates.WarningCount)
		}
	}
	if features.Alerts && h.storage != nil {
		if alerts, err := h.storage.Alerts().ListEnabled(r.Context()); err == nil {
			if access != nil && !access.AllProjects {
				for _, a := range alerts {
					if access.CanAccessProject(a.ProjectID) {
						stats.ActiveAlerts++
					}
				}
			} else {
				stats.ActiveAlerts = len(alerts)
			}
		}
	}

	pages.Dashboard(sess, stats, csrf.Token(r), middleware.GetCSPNonce(r.Context())).Render(r.Context(), w)
}

// DashboardStatsResponse contains JSON response for dashboard stats
type DashboardStatsResponse struct {
	TimeRange    string         `json:"time_range"`
	Interval     string         `json:"interval,omitempty"`
	TotalLogs    int64          `json:"total_logs"`
	ErrorCount   int64          `json:"error_count"`
	WarningCount int64          `json:"warning_count"`
	FatalCount   int64          `json:"fatal_count"`
	ErrorRate    float64        `json:"error_rate"`
	ActiveAlerts int            `json:"active_alerts"`
	Volume       []VolumeData   `json:"volume,omitempty"`
	TopSources   []SourceData   `json:"top_sources,omitempty"`
	HTTPStats    *HTTPStatsData `json:"http_stats,omitempty"`
}

// VolumeData represents a time-series data point for charts
type VolumeData struct {
	Timestamp  string `json:"timestamp"`
	TotalCount int64  `json:"total_count"`
	ErrorCount int64  `json:"error_count"`
}

// SourceData represents log count per source
type SourceData struct {
	Source     string `json:"source"`
	Count      int64  `json:"count"`
	ErrorCount int64  `json:"error_count"`
}

// HTTPStatsData contains HTTP status code distribution
type HTTPStatsData struct {
	Total2xx int64 `json:"total_2xx"`
	Total3xx int64 `json:"total_3xx"`
	Total4xx int64 `json:"total_4xx"`
	Total5xx int64 `json:"total_5xx"`
}

// GetDashboardStats returns dashboard statistics as JSON
func (h *Handler) GetDashboardStats(w http.ResponseWriter, r *http.Request) {
	sess := GetSession(r)
	if sess == nil {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}

	timeRange := r.URL.Query().Get("range")
	if timeRange == "" {
		timeRange = "24h"
	}
	projectID := r.URL.Query().Get("project_id")

	// Get project access
	var access *middleware.ProjectAccess
	if h.storage != nil {
		role := models.ParseRole(sess.Role)
		var err error
		access, err = middleware.GetProjectAccess(r.Context(), sess.UserID, role, h.storage)
		if err != nil {
			serverError(w, "failed to get project access", err)
			return
		}
		// Validate requested project access
		if projectID != "" && !access.CanAccessProject(projectID) {
			http.Error(w, "no access to project", http.StatusForbidden)
			return
		}
	}

	if h.logStorage == nil {
		logStorageError(w, logStorageNotSetUp)
		return
	}

	h.renderStatsJSON(w, r, timeRange, projectID, access)
}

func (h *Handler) renderStatsJSON(w http.ResponseWriter, r *http.Request, timeRange, projectID string, access *middleware.ProjectAccess) {
	stats, err := h.fetchDashboardStats(r.Context(), timeRange, projectID, access)
	if err != nil {
		h.queryError(r.Context(), w, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(stats); err != nil {
		log.Printf("json encode error: %v", err)
	}
}

func (h *Handler) fetchDashboardStats(ctx context.Context, timeRange, projectID string, access *middleware.ProjectAccess) (*DashboardStatsResponse, error) {
	startTime, endTime, interval := parseTimeRange(timeRange)
	filter := &storage.AggregationFilter{
		StartTime:   startTime,
		EndTime:     endTime,
		SkipTopURIs: true,
	}

	// Apply project access filtering (error already validated in handler)
	if access != nil {
		if err := access.ApplyToAggregationFilter(filter, projectID); err != nil {
			log.Printf("warning: aggregation filter error: %v", err)
		}
	}

	response := &DashboardStatsResponse{TimeRange: timeRange, Interval: interval}

	logs := h.logStorage.Logs()

	// Fetch all stats in parallel to reduce dashboard latency
	var wg sync.WaitGroup
	var (
		rates     *storage.ErrorRateResult
		vol       []*storage.VolumePoint
		src       []*storage.SourceCount
		httpStats *storage.HTTPStatsResult
	)

	var errs [4]error
	wg.Add(4)
	go func() {
		defer wg.Done()
		rates, errs[0] = logs.GetErrorRates(ctx, filter)
	}()
	go func() {
		defer wg.Done()
		vol, errs[1] = logs.GetLogVolume(ctx, filter, interval)
	}()
	go func() {
		defer wg.Done()
		src, errs[2] = logs.GetTopSources(ctx, filter, 5)
	}()
	go func() {
		defer wg.Done()
		httpStats, errs[3] = logs.GetHTTPStats(ctx, filter)
	}()
	wg.Wait()
	if err := errors.Join(errs[:]...); err != nil {
		return nil, err
	}

	if rates != nil {
		response.TotalLogs = rates.TotalLogs
		response.ErrorCount = rates.ErrorCount
		response.WarningCount = rates.WarningCount
		response.FatalCount = rates.FatalCount
		response.ErrorRate = rates.ErrorRate
	}
	if vol != nil {
		response.Volume = convertVolume(vol, startTime, endTime, interval)
	}
	if src != nil {
		response.TopSources = convertSources(src)
	}
	if httpStats != nil {
		response.HTTPStats = convertHTTPStats(httpStats)
	}

	// Fetch active alerts count
	if features.Alerts && h.storage != nil {
		alertsRepo := h.storage.Alerts()
		if projectID != "" {
			if alerts, err := alertsRepo.ListByProject(ctx, projectID); err == nil {
				for _, a := range alerts {
					if a.Enabled {
						response.ActiveAlerts++
					}
				}
			}
		} else if alerts, err := alertsRepo.ListEnabled(ctx); err == nil {
			if access != nil && !access.AllProjects {
				for _, a := range alerts {
					if access.CanAccessProject(a.ProjectID) {
						response.ActiveAlerts++
					}
				}
			} else {
				response.ActiveAlerts = len(alerts)
			}
		}
	}

	return response, nil
}

func truncateBucket(t time.Time, interval string) time.Time {
	u := t.UTC()
	switch interval {
	case "minute":
		return u.Truncate(time.Minute)
	case "day":
		return time.Date(u.Year(), u.Month(), u.Day(), 0, 0, 0, 0, time.UTC)
	default:
		return u.Truncate(time.Hour)
	}
}

func bucketStep(interval string) time.Duration {
	switch interval {
	case "minute":
		return time.Minute
	case "day":
		return 24 * time.Hour
	default:
		return time.Hour
	}
}

const maxVolumeBuckets = 1000

func convertVolume(vol []*storage.VolumePoint, start, end time.Time, interval string) []VolumeData {
	if vol == nil {
		return nil
	}
	if len(vol) == 0 {
		return []VolumeData{}
	}

	counts := make(map[int64]VolumeData, len(vol))
	var volFirst, volLast time.Time
	hasPoints := false
	for _, v := range vol {
		if v == nil {
			continue
		}
		bucket := truncateBucket(v.Timestamp, interval)
		key := bucket.Unix()
		cur := counts[key]
		cur.TotalCount += v.TotalCount
		cur.ErrorCount += v.ErrorCount
		counts[key] = cur
		if !hasPoints || bucket.Before(volFirst) {
			volFirst = bucket
		}
		if !hasPoints || bucket.After(volLast) {
			volLast = bucket
		}
		hasPoints = true
	}
	if !hasPoints {
		return []VolumeData{}
	}

	first := truncateBucket(start, interval)
	last := truncateBucket(end, interval)
	if volLast.Before(first) || volFirst.After(last) {
		first, last = volFirst, volLast
	} else {
		if volFirst.Before(first) {
			first = volFirst
		}
		if volLast.After(last) {
			last = volLast
		}
	}

	step := bucketStep(interval)
	stepSec := int64(step / time.Second)
	spanBuckets := (last.Unix()-first.Unix())/stepSec + 1
	if spanBuckets <= 0 || spanBuckets > maxVolumeBuckets {
		result := make([]VolumeData, 0, len(vol))
		for _, v := range vol {
			if v == nil {
				continue
			}
			result = append(result, VolumeData{
				Timestamp:  truncateBucket(v.Timestamp, interval).Format(time.RFC3339),
				TotalCount: v.TotalCount,
				ErrorCount: v.ErrorCount,
			})
		}
		return result
	}

	result := make([]VolumeData, 0, int(spanBuckets))
	for t := first; !t.After(last); t = t.Add(step) {
		c := counts[t.Unix()]
		result = append(result, VolumeData{
			Timestamp:  t.Format(time.RFC3339),
			TotalCount: c.TotalCount,
			ErrorCount: c.ErrorCount,
		})
	}
	return result
}

func convertSources(src []*storage.SourceCount) []SourceData {
	if src == nil {
		return nil
	}
	result := make([]SourceData, len(src))
	for i, s := range src {
		result[i] = SourceData{
			Source:     s.Source,
			Count:      s.Count,
			ErrorCount: s.ErrorCount,
		}
	}
	return result
}

func convertHTTPStats(stats *storage.HTTPStatsResult) *HTTPStatsData {
	if stats == nil {
		return nil
	}
	return &HTTPStatsData{
		Total2xx: stats.Total2xx,
		Total3xx: stats.Total3xx,
		Total4xx: stats.Total4xx,
		Total5xx: stats.Total5xx,
	}
}
