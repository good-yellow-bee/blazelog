package handlers

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/good-yellow-bee/blazelog/internal/storage"
	"github.com/good-yellow-bee/blazelog/internal/storage/storagetest"
	"github.com/good-yellow-bee/blazelog/internal/web/session"
)

type queryLogStorage struct {
	mockLogStorage
	mockLogRepo
	readErrors []error
	more       bool
	query      func(*storage.LogFilter) []*storage.LogRecord
	err        error
}

func (m *queryLogStorage) Logs() storage.LogRepository { return m }

func (m *queryLogStorage) Query(_ context.Context, filter *storage.LogFilter) (*storage.LogQueryResult, error) {
	if len(m.readErrors) > 0 {
		err := m.readErrors[0]
		m.readErrors = m.readErrors[1:]
		return &storage.LogQueryResult{}, err
	}
	if m.err != nil {
		return nil, m.err
	}
	return &storage.LogQueryResult{HasMore: m.more, Entries: m.query(filter)}, nil
}

func logsRequest(ctx context.Context, path string) *http.Request {
	start := url.QueryEscape(time.Now().Add(-time.Hour).Format(time.RFC3339))
	ctx = context.WithValue(ctx, SessionContextKey, &session.Session{Username: "test", Role: "admin"})
	return httptest.NewRequestWithContext(ctx, "GET", path+"?start="+start, nil)
}

func TestLogs_QueryErrorIsReported(t *testing.T) {
	for _, tt := range []struct {
		err  error
		want int
	}{
		{storage.ErrQueryTooLarge, http.StatusBadRequest},
		{storage.ErrSearchText, http.StatusBadRequest},
		{storage.ErrFilter, http.StatusBadRequest},
		{storage.ErrLogID, http.StatusBadRequest},
		{context.DeadlineExceeded, http.StatusGatewayTimeout},
		{errors.New("connection refused"), http.StatusInternalServerError},
	} {
		h := NewHandler(nil, &queryLogStorage{err: tt.err}, nil, "csrf")
		for name, serve := range map[string]http.HandlerFunc{"data": h.GetLogsData, "export": h.ExportLogs} {
			rec := httptest.NewRecorder()
			serve(rec, logsRequest(context.Background(), "/logs/"+name))
			if rec.Code != tt.want {
				t.Errorf("%s with %q: status = %d, want %d", name, tt.err, rec.Code, tt.want)
			}
		}
	}
}

func TestStreamLogs_RefusesUnsearchableText(t *testing.T) {
	h := NewHandler(nil, &queryLogStorage{}, nil, "csrf")
	req := logsRequest(context.Background(), "/logs/stream")
	req.URL.RawQuery += "&q=" + strings.Repeat("a", 10001)
	rec := httptest.NewRecorder()

	h.StreamLogs(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("status = %d, want %d", rec.Code, http.StatusBadRequest)
	}
}

func TestGetLogsData_RejectsPageOverflow(t *testing.T) {
	h := NewHandler(nil, &queryLogStorage{}, nil, "csrf")
	start := url.QueryEscape(time.Now().Add(-time.Hour).Format(time.RFC3339))
	ctx := context.WithValue(context.Background(), SessionContextKey, &session.Session{Username: "test", Role: "admin"})
	req := httptest.NewRequestWithContext(ctx, "GET", "/logs/data?start="+start+"&page=9223372036854775807&per_page=100", nil)
	rec := httptest.NewRecorder()

	h.GetLogsData(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("status = %d, want %d", rec.Code, http.StatusBadRequest)
	}
}

func TestStreamLogs_StopsOnQueryTooLarge(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	h := NewHandler(nil, &queryLogStorage{err: storage.ErrQueryTooLarge}, nil, "csrf")
	rec := httptest.NewRecorder()
	serveStream(t, h.logStorage, rec, logsRequest(ctx, "/logs/stream"))

	if ctx.Err() != nil {
		t.Fatal("stream did not stop on ErrQueryTooLarge")
	}
	if !strings.Contains(rec.Body.String(), "event: close") {
		t.Errorf("body = %q, want close event", rec.Body.String())
	}
}

func TestListAndExport_UseTheSameFilters(t *testing.T) {
	query := url.Values{
		"q": {"timeout"}, "level": {"Error"}, "type": {"nginx"}, "source": {"web"}, "search_mode": {"phrase"},
	}
	filtered := func(path string, q url.Values) *http.Request {
		req := logsRequest(context.Background(), path)
		req.URL.RawQuery += "&" + q.Encode()
		return req
	}
	expression := url.Values{"filter": {`level == "error"`}, "q": {"timeout"}, "level": {"info"}, "source": {"web"}}

	for _, q := range []url.Values{query, expression} {
		var got []storage.LogFilter
		store := &queryLogStorage{query: func(filter *storage.LogFilter) []*storage.LogRecord {
			if filter.SkipTotal != (len(got) == 1) {
				t.Error("only export should skip totals")
			}
			f := *filter
			f.SkipTotal = false
			f.StartTime, f.EndTime, f.Limit = time.Time{}, time.Time{}, 0
			got = append(got, f)
			return nil
		}}
		h := NewHandler(nil, store, nil, "csrf")
		h.GetLogsData(httptest.NewRecorder(), filtered("/logs/data", q))
		h.ExportLogs(httptest.NewRecorder(), filtered("/logs/export", q))

		if len(got) != 2 || !reflect.DeepEqual(got[0], got[1]) {
			t.Fatalf("filters differ: %+v", got)
		}
		if q.Has("filter") {
			if f := got[1]; f.FilterSQL == "" || f.MessageContains != "" || f.Level != "" || f.Source != "" {
				t.Errorf("filter = %+v, want only the expression", f)
			}
		} else if f := got[1]; f.MessageContains != "timeout" || f.Level != "error" || f.Type != "nginx" ||
			f.Source != "web" || f.SearchMode != storage.SearchModePhrase {
			t.Errorf("filter = %+v", f)
		}
	}
}

type failingStats struct {
	storage.LogRepository
}

func (failingStats) GetHTTPStats(context.Context, *storage.AggregationFilter) (*storage.HTTPStatsResult, error) {
	return nil, storage.ErrQueryTooLarge
}

type failingStatsStorage struct {
	mockLogStorage
}

func (s *failingStatsStorage) Logs() storage.LogRepository {
	return failingStats{s.mockLogStorage.Logs()}
}

func TestDashboardStats_AFailedQueryIsAnError(t *testing.T) {
	h := NewHandler(nil, &failingStatsStorage{}, nil, "csrf")
	rec := httptest.NewRecorder()
	h.GetDashboardStats(rec, logsRequest(t.Context(), "/dashboard/stats"))
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "choose a shorter time range") {
		t.Errorf("status = %d, body = %q, want the error of the query", rec.Code, rec.Body.String())
	}
}

type downLogStorage struct{ queryLogStorage }

func (*downLogStorage) Ping(context.Context) error    { return errors.New("connection refused") }
func (s *downLogStorage) Logs() storage.LogRepository { return s }

func TestLogs_SayWhyTheStorageGivesNothing(t *testing.T) {
	for name, tt := range map[string]struct {
		store storage.LogStorage
		want  string
	}{
		"no log storage": {nil, "Log storage is not set up on this server."},
		"storage down": {
			&downLogStorage{queryLogStorage{err: errors.New("connection refused")}},
			"Log storage cannot be reached.",
		},
		"storage not answering": {
			&downLogStorage{queryLogStorage{err: context.DeadlineExceeded}},
			"Log storage cannot be reached.",
		},
	} {
		h := NewHandler(nil, tt.store, nil, "csrf")
		for path, serve := range map[string]http.HandlerFunc{"/logs/data": h.GetLogsData, "/logs/export": h.ExportLogs} {
			rec := httptest.NewRecorder()
			serve(rec, logsRequest(t.Context(), path))
			if rec.Code != http.StatusServiceUnavailable || rec.Header().Get("Content-Type") != "application/json" ||
				!strings.Contains(rec.Body.String(), tt.want) {
				t.Errorf("%s, %s: status = %d, body = %q", name, path, rec.Code, rec.Body.String())
			}
		}
	}
}

func TestStreamLogsSessionEnds(t *testing.T) {
	for _, ttl := range []time.Duration{time.Hour, 1500 * time.Millisecond} {
		synctest.Test(t, func(t *testing.T) {
			sessions := session.NewStore(ttl)
			defer sessions.Close()
			sess, err := sessions.Create("u", "test", "admin")
			if err != nil {
				t.Fatal(err)
			}
			calls := 0
			store := &queryLogStorage{more: ttl == time.Hour, query: func(*storage.LogFilter) []*storage.LogRecord {
				calls++
				if ttl == time.Hour {
					sessions.Delete(sess.ID)
					return []*storage.LogRecord{{ID: "first", Timestamp: time.Now()}}
				}
				return nil
			}}
			ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
			defer cancel()
			ctx = context.WithValue(ctx, SessionContextKey, sess)
			rec := httptest.NewRecorder()
			(&Handler{logStorage: store, sessions: sessions}).StreamLogs(rec, httptest.NewRequestWithContext(ctx, "GET", "/logs/stream", nil))
			if calls != 1 || !strings.Contains(rec.Body.String(), "unauthorized") {
				t.Fatalf("ttl %s, calls %d, body %s", ttl, calls, rec.Body)
			}
		})
	}
}

func TestStreamPageLimit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 1500*time.Millisecond)
		defer cancel()
		calls := 0
		store := &queryLogStorage{more: true}
		store.query = func(f *storage.LogFilter) []*storage.LogRecord {
			calls++
			if calls > 6 {
				t.Fatal("unbounded pages")
			}
			return []*storage.LogRecord{{ID: strings.Repeat("x", calls), Timestamp: time.Now()}}
		}
		rec := httptest.NewRecorder()
		serveStream(t, store, rec, logsRequest(ctx, "/logs/stream"))
		if calls != 5 || strings.Count(rec.Body.String(), "event: log") != 5 {
			t.Fatalf("pages %d, body %s", calls, rec.Body)
		}
	})
}

func TestStreamReadFailures(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
		defer cancel()
		err := errors.New("read failed")
		store := &queryLogStorage{readErrors: []error{err, err, nil, err, err, err}, query: func(*storage.LogFilter) []*storage.LogRecord { return nil }}
		start := time.Now()
		rec := httptest.NewRecorder()
		serveStream(t, store, rec, logsRequest(ctx, "/logs/stream"))
		if time.Since(start) != 6*time.Second || !strings.Contains(rec.Body.String(), "event: close") || !strings.Contains(rec.Body.String(), logStorageUnreachable) {
			t.Fatalf("stream did not close: %s", rec.Body)
		}
	})
}

type failedStreamWriter struct{ *httptest.ResponseRecorder }

func (failedStreamWriter) Write([]byte) (int, error) { return 0, errors.New("write failed") }
func TestStreamLogsWriteFailure(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 3500*time.Millisecond)
		defer cancel()
		calls := 0
		store := &queryLogStorage{query: func(*storage.LogFilter) []*storage.LogRecord { calls++; return []*storage.LogRecord{{ID: "a"}} }}
		serveStream(t, store, failedStreamWriter{httptest.NewRecorder()}, logsRequest(ctx, "/logs/stream"))
		if calls != 1 {
			t.Errorf("queries %d", calls)
		}
	})
}

func serveStream(t *testing.T, logs storage.LogStorage, w http.ResponseWriter, r *http.Request) {
	t.Helper()
	sessions := session.NewStore(time.Hour)
	defer sessions.Close()
	sess, err := sessions.Create("u", "test", "admin")
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.WithValue(r.Context(), SessionContextKey, sess)
	(&Handler{logStorage: logs, sessions: sessions, logFlushInterval: 30 * time.Second}).StreamLogs(w, r.WithContext(ctx))
}

func TestZeroRange(t *testing.T) {
	if _, err := parseLogFilter(url.Values{"start": {"0001-01-01T00:00:00Z"}}); err == nil {
		t.Error("accepted zero start")
	}
	if _, err := parseLogFilter(url.Values{"start": {"2025-01-01T00:00:00Z"}, "end": {"0001-01-01T00:00:00Z"}}); err == nil {
		t.Error("accepted zero end")
	}
}

func TestStreamLogs_SendsLaterBatchOfTheSameSecond(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
		defer cancel()
		began := time.Now()
		stored := storagetest.Entries{{ID: "00000000-0000-4000-8000-00000000000b", Timestamp: began}}
		late := []*storage.LogRecord{
			{ID: "00000000-0000-4000-8000-00000000000a", Timestamp: began},
			{ID: "00000000-0000-4000-8000-00000000000c", Timestamp: began.Add(-20 * time.Second)}, // in reach of a 30 s flush interval
		}
		store := &queryLogStorage{query: func(filter *storage.LogFilter) []*storage.LogRecord {
			if !filter.SkipTotal {
				t.Error("stream requested a total")
			}
			if filter.OrderBy != "timestamp" || filter.OrderDesc {
				t.Errorf("order = %s desc=%v, want oldest first", filter.OrderBy, filter.OrderDesc)
			}
			if len(stored) == 1 && time.Since(began) > 5*time.Second {
				stored = append(stored, late...)
			}
			return stored.Page(filter).Entries
		}}
		rec := httptest.NewRecorder()
		serveStream(t, store, rec, logsRequest(ctx, "/logs/stream"))

		for _, entry := range stored {
			if got := strings.Count(rec.Body.String(), entry.ID); got != 1 {
				t.Errorf("entry %s was sent %d times, want 1", entry.ID, got)
			}
		}
		if len(stored) != 3 {
			t.Error("the second batch never came")
		}
	})
}
