package storage_test

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"github.com/good-yellow-bee/blazelog/internal/storage"
	"github.com/good-yellow-bee/blazelog/internal/storage/storagetest"
	"github.com/google/uuid"
)

type tailRepo struct {
	storage.LogRepository
	table   storagetest.Entries
	maxSkip int
}

func (r *tailRepo) Query(_ context.Context, filter *storage.LogFilter) (*storage.LogQueryResult, error) {
	r.maxSkip = max(r.maxSkip, len(filter.Skip))
	return r.table.Page(filter), nil
}

func (r *tailRepo) store(agent string, at time.Time, count int) {
	for range count {
		r.table = append(r.table, &storage.LogRecord{ID: uuid.NewString(), AgentID: agent, Timestamp: at.Truncate(time.Second)})
	}
}

// tick reads up to five pages, as a stream does every second.
func tick(t *testing.T, tail *storage.LogTail, repo *tailRepo, got map[string]int) (read int) {
	t.Helper()
	for range 5 {
		entries, more, err := tail.Next(t.Context(), repo, &storage.LogFilter{Limit: 100})
		if err != nil {
			t.Fatal(err)
		}
		for _, entry := range entries {
			got[entry.ID]++
		}
		read += len(entries)
		if !more {
			break
		}
	}
	return read
}

func assertSentOnce(t *testing.T, table storagetest.Entries, got map[string]int) {
	t.Helper()
	missing, repeated := 0, 0
	for _, entry := range table {
		switch n := got[entry.ID]; {
		case n == 0:
			missing++
		case n > 1:
			repeated++
		}
	}
	if missing > 0 || repeated > 0 {
		t.Errorf("of %d entries %d missing, %d repeated", len(table), missing, repeated)
	}
}

func TestLogTail_SendsLateEntriesOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		repo := &tailRepo{}
		tail := storage.NewLogTail(time.Now(), 5*time.Second)
		got := make(map[string]int)
		for second := range 180 {
			time.Sleep(time.Second)
			if second < 160 {
				repo.store("quick", time.Now(), 5)
				if second >= 10 && second%5 == 0 {
					repo.store("slow", time.Now().Add(-9*time.Second), 5)
				}
			}
			tick(t, tail, repo, got)
		}
		assertSentOnce(t, repo.table, got)
	})
}

func TestLogTail_AdvancesUnderHeavyTraffic(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		repo := &tailRepo{}
		began := time.Now()
		tail := storage.NewLogTail(began, 0)
		got := make(map[string]int)
		for second := range 10 {
			repo.store("busy", began.Add(time.Duration(second)*time.Second), 2000)
		}
		time.Sleep(10 * time.Second)
		for sent := 0; sent < len(repo.table); {
			read := tick(t, tail, repo, got)
			if read != 500 {
				t.Fatalf("a tick after %d entries sent %d, want 500", sent, read)
			}
			sent += read
		}
		assertSentOnce(t, repo.table, got)
		if repo.maxSkip > 5000 {
			t.Errorf("remembered %d entries, want at most 5000", repo.maxSkip)
		}
	})
}

func TestLogTail_LooksBackFurtherWithLongerFlushInterval(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		for flush, want := range map[time.Duration]int{5 * time.Second: 0, 30 * time.Second: 1} {
			repo := &tailRepo{}
			tail := storage.NewLogTail(time.Now(), flush)
			got := make(map[string]int)
			time.Sleep(time.Minute)
			repo.store("quick", time.Now(), 1)
			tick(t, tail, repo, got)
			repo.store("slow", time.Now().Add(-30*time.Second), 1)
			tick(t, tail, repo, got)
			if n := got[repo.table[1].ID]; n != want {
				t.Errorf("flush interval %s: late entry sent %d times, want %d", flush, n, want)
			}
		}
	})
}

func TestLogTail_KeepsPlaceWithinMillisecond(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		repo := &tailRepo{}
		began := time.Now()
		tail := storage.NewLogTail(began.Add(-time.Second), 4999500*time.Microsecond)
		got := make(map[string]int)
		repo.store("busy", began, 5200)
		repo.store("busy", began.Add(10*time.Second), 1)
		time.Sleep(20 * time.Second)
		for range 15 {
			tick(t, tail, repo, got)
		}
		assertSentOnce(t, repo.table, got)
	})
}
