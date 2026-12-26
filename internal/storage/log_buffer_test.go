package storage

import (
	"bytes"
	"context"
	"errors"
	"log"
	"os"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeRepo records inserted entries; it fails or blocks when told to.
type fakeRepo struct {
	LogRepository

	mu     sync.Mutex
	err    error
	calls  int
	stored []string
	gate   chan struct{} // if set, every insert waits for a value
}

func (r *fakeRepo) InsertBatch(_ context.Context, entries []*LogRecord) error {
	if r.gate != nil {
		<-r.gate
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls++
	if r.err != nil {
		return r.err
	}
	for _, e := range entries {
		r.stored = append(r.stored, e.ID)
	}
	return nil
}

func (r *fakeRepo) setErr(err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.err = err
}

func (r *fakeRepo) ids() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.stored...)
}

func batchOf(ids ...string) []*LogRecord {
	records := make([]*LogRecord, len(ids))
	for i, id := range ids {
		records[i] = &LogRecord{ID: id}
	}
	return records
}

func result(t *testing.T, ch <-chan error) error {
	t.Helper()
	select {
	case err := <-ch:
		return err
	case <-time.After(5 * time.Second):
		t.Fatal("no result for the batch")
		return nil
	}
}

func pendingResult(t *testing.T, ch <-chan error) {
	t.Helper()
	select {
	case err := <-ch:
		t.Fatalf("batch got a result (%v) before it was stored", err)
	case <-time.After(50 * time.Millisecond):
	}
}

func TestLogBuffer_ResultComesAfterInsert(t *testing.T) {
	repo := &fakeRepo{gate: make(chan struct{})}
	b := NewLogBuffer(repo, &LogBufferConfig{BatchSize: 3, FlushInterval: time.Hour})

	first := b.AddBatch(batchOf("1", "2"))
	pendingResult(t, first)
	second := b.AddBatch(batchOf("3")) // reaches the batch size
	pendingResult(t, first)

	repo.gate <- struct{}{}
	if err := errors.Join(result(t, first), result(t, second)); err != nil {
		t.Fatal(err)
	}
	if got := repo.ids(); len(got) != 3 {
		t.Errorf("stored %v", got)
	}
	if s := b.Stats(); s.Pending != 0 || s.Inserted != 3 || s.Flushed != 1 {
		t.Errorf("stats %+v", s)
	}
	b.Close()
}

func TestLogBuffer_IntervalStoresSmallBatch(t *testing.T) {
	repo := &fakeRepo{}
	b := NewLogBuffer(repo, &LogBufferConfig{FlushInterval: 10 * time.Millisecond})
	defer b.Close()
	if err := result(t, b.AddBatch(batchOf("1"))); err != nil {
		t.Fatal(err)
	}
}

func TestLogBuffer_FailedInsertGivesEntriesBack(t *testing.T) {
	down := errors.New("database is away")
	repo := &fakeRepo{err: down, gate: make(chan struct{})}
	b := NewLogBuffer(repo, &LogBufferConfig{BatchSize: 1, FlushInterval: time.Hour})

	inserting := b.AddBatch(batchOf("1"))
	for queued := 1; queued > 0; time.Sleep(time.Millisecond) { // until the insert has begun
		b.mu.Lock()
		queued = len(b.queue)
		b.mu.Unlock()
	}
	waiting := b.AddBatch(batchOf("2"))
	repo.gate <- struct{}{}

	for _, ch := range []<-chan error{inserting, waiting} {
		if err := result(t, ch); !errors.Is(err, ErrStorageFailed) {
			t.Errorf("result = %v, want ErrStorageFailed", err)
		}
	}
	if s := b.Stats(); s.Pending != 0 {
		t.Errorf("%d entries still held after they were given back", s.Pending)
	}
	close(repo.gate)
	b.Close()
}

func TestLogBuffer_KeepsEntriesWithoutID(t *testing.T) {
	repo := &fakeRepo{err: errors.New("database is away")}
	b := NewLogBuffer(repo, &LogBufferConfig{FlushInterval: 10 * time.Millisecond, MaxSize: 3})
	defer b.Close()

	for i := 0; i < 5; i++ {
		if err := result(t, b.AddBatch([]*LogRecord{{Message: "old agent"}})); err != nil {
			t.Fatalf("entry without ID refused: %v", err)
		}
	}
	if s := b.Stats(); s.Pending != 3 || s.Dropped != 2 {
		t.Errorf("stats %+v, want 3 pending and 2 dropped", s)
	}

	repo.setErr(nil)
	deadline := time.Now().Add(5 * time.Second)
	for len(repo.ids()) < 3 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	got := repo.ids()
	if len(got) != 3 || got[0] == "" || got[0] == got[1] {
		t.Errorf("stored IDs %q, want 3 different ones", got)
	}
}

func TestLogBuffer_FullRefusesEntriesWithID(t *testing.T) {
	repo := &fakeRepo{}
	b := NewLogBuffer(repo, &LogBufferConfig{BatchSize: 100, FlushInterval: time.Hour, MaxSize: 2})
	kept := b.AddBatch(batchOf("1", "2"))
	if err := result(t, b.AddBatch(batchOf("3"))); !errors.Is(err, ErrBufferFull) {
		t.Errorf("result = %v, want ErrBufferFull", err)
	}
	if err := b.Close(); err != nil {
		t.Fatal(err)
	}
	if err := result(t, kept); err != nil {
		t.Errorf("Close did not store the waiting batch: %v", err)
	}
	if err := result(t, b.AddBatch(batchOf("4"))); !errors.Is(err, ErrBufferStopped) {
		t.Errorf("result after Close = %v, want ErrBufferStopped", err)
	}
}

func TestLogBuffer_LimitsBatchSize(t *testing.T) {
	b := NewLogBuffer(&fakeRepo{}, &LogBufferConfig{BatchSize: 50000})
	defer b.Close()
	if b.batchSize != maxInsertRows {
		t.Errorf("batch size %d, want %d", b.batchSize, maxInsertRows)
	}
}

func TestLogBuffer_CountsWhatIsLostAtShutdown(t *testing.T) {
	repo := &fakeRepo{err: errors.New("database is away")}
	b := NewLogBuffer(repo, &LogBufferConfig{FlushInterval: time.Hour})
	if err := result(t, b.AddBatch([]*LogRecord{{Message: "old agent"}, {Message: "old agent"}})); err != nil {
		t.Fatal(err)
	}
	if err := b.Close(); err == nil {
		t.Error("Close hides the failed flush")
	}
	if s := b.Stats(); s.Dropped != 2 || s.Pending != 0 {
		t.Errorf("stats %+v, want 2 dropped", s)
	}
}

func TestLogBuffer_FailedFlushSaysWhetherEntriesAreLost(t *testing.T) {
	var logged bytes.Buffer
	log.SetOutput(&logged)
	defer log.SetOutput(os.Stderr)

	run := func(entries []*LogRecord) string {
		logged.Reset()
		b := NewLogBuffer(&fakeRepo{err: context.DeadlineExceeded}, &LogBufferConfig{FlushInterval: time.Hour})
		b.AddBatch(entries)
		_ = b.Close() // fails, and waits for the flush that logs
		return logged.String()
	}
	if got := run(batchOf("1")); !strings.Contains(got, "nothing is lost") || strings.Contains(got, "ERROR") {
		t.Errorf("entries of an agent that resends: %s", got)
	}
	if got := run([]*LogRecord{{Message: "old agent"}}); strings.Contains(got, "nothing is lost") || strings.Contains(got, "stored again") || !strings.Contains(got, "ERROR: 1 entries") {
		t.Errorf("entries lost at the stop: %s", got)
	}
}

func TestLogBuffer_FailedInsertHidesDriverErrorFromAgents(t *testing.T) {
	const secretDetail = "dial tcp 10.99.0.5:9000: internal-marker"
	var logged bytes.Buffer
	log.SetOutput(&logged)
	defer log.SetOutput(os.Stderr)

	repo := &fakeRepo{err: errors.New(secretDetail), gate: make(chan struct{})}
	b := NewLogBuffer(repo, &LogBufferConfig{BatchSize: 1, FlushInterval: time.Hour})

	inFlight := b.AddBatch(batchOf("agent-a-1"))
	for queued := 1; queued > 0; time.Sleep(time.Millisecond) {
		b.mu.Lock()
		queued = len(b.queue)
		b.mu.Unlock()
	}
	queuedOther := b.AddBatch(batchOf("agent-b-1"))
	repo.gate <- struct{}{}

	for name, ch := range map[string]<-chan error{"inFlight": inFlight, "queuedOther": queuedOther} {
		err := result(t, ch)
		if !errors.Is(err, ErrStorageFailed) {
			t.Fatalf("%s: result = %v, want ErrStorageFailed", name, err)
		}
		if strings.Contains(err.Error(), secretDetail) {
			t.Errorf("%s: agent received raw driver error: %v", name, err)
		}
	}
	close(repo.gate)
	b.Close()
	if !strings.Contains(logged.String(), secretDetail) {
		t.Errorf("server log missing underlying error detail: %s", logged.String())
	}
}
