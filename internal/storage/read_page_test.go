package storage

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"fmt"
	"io"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/good-yellow-bee/blazelog/internal/query"
	"github.com/google/uuid"
)

type pageSource struct {
	driver.Connector
	driver.Conn
	keys, missing int
	times         []int64
}

func (s *pageSource) Connect(context.Context) (driver.Conn, error) { return s, nil }
func (*pageSource) Close() error                                   { return nil }
func (s *pageSource) QueryContext(_ context.Context, q string, args []driver.NamedValue) (driver.Rows, error) {
	ts := time.Unix(42, 0)
	if strings.Contains(q, "fromUnixTimestamp64Milli") && len(args) > 0 {
		for _, arg := range args {
			s.times = append(s.times, arg.Value.(int64))
		}
		time.Sleep(time.Second)
	}
	switch {
	case strings.HasPrefix(q, "SELECT count()") && len(s.times) > 0:
		return &pageRows{1, [][]driver.Value{{int64(2)}}}, nil
	case strings.HasPrefix(q, "SELECT timestamp, id"):
		s.keys++
		return &pageRows{2, [][]driver.Value{{ts, uuid.Nil.String()}, {ts, uuid.NewString()}}}, nil
	case strings.HasPrefix(q, "SELECT id, project_id"):
		if s.keys <= s.missing {
			return &pageRows{15, nil}, nil
		}
		return &pageRows{15, [][]driver.Value{{uuid.Nil.String(), "", ts, "info", "", "", "", "", "", int64(0), "", "", int64(0), "", ""}}}, nil
	case strings.Contains(q, "countIf("):
		return &pageRows{4, [][]driver.Value{{int64(1), int64(2), int64(3), int64(4)}}}, nil
	default:
		return nil, fmt.Errorf("unexpected query %s", q)
	}
}

type pageRows struct {
	n    int
	rows [][]driver.Value
}

func (r *pageRows) Columns() []string { return make([]string, r.n) }
func (*pageRows) Close() error        { return nil }
func (r *pageRows) Next(dst []driver.Value) error {
	if len(r.rows) == 0 {
		return io.EOF
	}
	copy(dst, r.rows[0])
	r.rows = r.rows[1:]
	return nil
}
func (s *pageSource) repo(t *testing.T) *clickhouseLogRepo {
	db := sql.OpenDB(s)
	t.Cleanup(func() { db.Close() })
	return &clickhouseLogRepo{db: db, readSlots: make(chan struct{}, 1)}
}

func TestReadWithoutTotal(t *testing.T) {
	repo := new(pageSource).repo(t)
	page, err := repo.Query(t.Context(), &LogFilter{Limit: 1, SkipTotal: true})
	if err != nil || len(page.Entries) != 1 || !page.HasMore || page.Total != 0 {
		t.Fatalf("page %v, error %v", page, err)
	}
}

func TestReadContextWithTarget(t *testing.T) {
	repo := new(pageSource).repo(t)
	target := &LogRecord{ID: uuid.NewString()}
	result, err := repo.GetContext(t.Context(), &ContextFilter{Target: target, TargetID: target.ID})
	if err != nil || result.Target != target {
		t.Fatalf("context %v, error %v", result, err)
	}
}

func TestReadHTTPStatusCounts(t *testing.T) {
	repo := new(pageSource).repo(t)
	stats, err := repo.GetHTTPStats(t.Context(), &AggregationFilter{SkipTopURIs: true})
	if err != nil || stats.Total2xx != 1 || stats.Total5xx != 4 || len(stats.TopURIs) != 0 {
		t.Fatalf("stats %v, error %v", stats, err)
	}
}

func TestReadClock(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		parsed, err := query.NewQueryDSL(query.DefaultFields).Parse("timestamp > now() or timestamp < now()")
		if err != nil {
			t.Fatal(err)
		}
		built, err := query.NewSQLBuilder(query.DefaultFields).Build(parsed)
		if err != nil {
			t.Fatal(err)
		}
		f := &LogFilter{Limit: 1, FilterSQL: built.SQL, FilterArgs: built.Args}
		src := new(pageSource)
		repo := src.repo(t)
		time.Sleep(123 * time.Millisecond)
		for range 2 {
			now := time.Now().UnixMilli()
			src.times = nil
			if _, err := repo.Query(t.Context(), f); err != nil {
				t.Fatal(err)
			}
			if len(src.times) != 4 {
				t.Fatalf("times %v", src.times)
			}
			for _, ms := range src.times {
				if ms != now {
					t.Fatalf("got %d want %d", ms, now)
				}
			}
		}
	})
}
func TestReadMissingRow(t *testing.T) {
	for _, missing := range []int{1, 2} {
		src := &pageSource{missing: missing}
		page, err := src.repo(t).Query(t.Context(), &LogFilter{Limit: 1, SkipTotal: true})
		if err != nil || src.keys != 2 || len(page.Entries) != 2-missing {
			t.Errorf("keys %d page %v error %v", src.keys, page, err)
		}
	}
}
