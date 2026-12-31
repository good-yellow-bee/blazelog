package storage

import (
	"bytes"
	"context"
	"errors"
	"log"
	"os"
	"runtime"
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

func TestLogBuffer_EmptyBatchIsAnsweredAtOnce(t *testing.T) {
	repo := &fakeRepo{}
	b := NewLogBuffer(repo, &LogBufferConfig{BatchSize: 1, FlushInterval: time.Hour})
	if err := result(t, b.AddBatch(nil)); err != nil {
		t.Errorf("result = %v, want nil", err)
	}
	if err := b.Close(); err != nil || repo.calls != 0 {
		t.Errorf("Close: %v, %d inserts, want none", err, repo.calls)
	}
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

func TestLogBuffer_FailedFlushNamesTheAgentsOfTheInsert(t *testing.T) {
	var logged bytes.Buffer
	log.SetOutput(&logged)
	defer log.SetOutput(os.Stderr)

	repo := &fakeRepo{err: errors.New("database is away"), gate: make(chan struct{})}
	b := NewLogBuffer(repo, &LogBufferConfig{BatchSize: 4, FlushInterval: time.Hour})
	from := func(agentID, id string) <-chan error {
		return b.AddBatch([]*LogRecord{{ID: id, AgentID: agentID}})
	}
	from("shop-b", "1")
	from("shop-a", "2")
	from("shop-b", "3")
	from("shop-c", "")
	for queued := 1; queued > 0; time.Sleep(time.Millisecond) { // until the insert has begun
		b.mu.Lock()
		queued = len(b.queue)
		b.mu.Unlock()
	}
	waiting := from("shop-d", "5")
	repo.gate <- struct{}{}
	if err := result(t, waiting); !errors.Is(err, ErrStorageFailed) {
		t.Errorf("result = %v, want ErrStorageFailed", err)
	}
	close(repo.gate)
	_ = b.Close()

	first, _, _ := strings.Cut(logged.String(), "\n")
	if !strings.Contains(first, "batches of agents shop-a, shop-b, shop-c: database is away") {
		t.Errorf("logged %q, want the agents of the insert named once each", first)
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

func TestLogBuffer_ByteBudgetLimitsRetainedMemory(t *testing.T) {
	repo := &fakeRepo{gate: make(chan struct{})}
	b := NewLogBuffer(repo, &LogBufferConfig{BatchSize: 10000, FlushInterval: time.Hour, MaxSize: 100000})

	// 2,000 entries x 120 KiB (~234 MiB total) is well under MaxSize=100,000,
	// so only the byte budget bounds retained memory while inserts are blocked.
	accepted := 0
	rejected := 0
	for i := 0; i < 2000; i++ {
		msg := strings.Repeat("m", 60<<10)
		raw := strings.Repeat("r", 60<<10)
		ch := b.AddBatch([]*LogRecord{{ID: "id", Message: msg, Raw: raw}})
		select {
		case err := <-ch:
			if !errors.Is(err, ErrBufferFull) {
				t.Fatalf("unexpected immediate error: %v", err)
			}
			rejected++
		default:
			accepted++
		}
	}

	runtime.GC()
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	t.Logf("accepted=%d rejected=%d heap_alloc_mib=%.1f", accepted, rejected, float64(ms.HeapAlloc)/(1024*1024))

	close(repo.gate)
	if err := b.Close(); err != nil {
		t.Fatal(err)
	}
	if rejected == 0 {
		t.Fatalf("all %d large entries accepted without byte-budget backpressure (heap=%.1f MiB)", accepted, float64(ms.HeapAlloc)/(1024*1024))
	}
	b.mu.Lock()
	leftBytes := b.pendingBytes
	b.mu.Unlock()
	if leftBytes != 0 {
		t.Errorf("pendingBytes = %d after Close, want 0", leftBytes)
	}
}

func sizedBatch(id string, payloadBytes int) []*LogRecord {
	return []*LogRecord{{
		ID:      id,
		Message: strings.Repeat("x", payloadBytes),
	}}
}

func TestLogBuffer_ByteBudgetInFlightChargedAndReleased(t *testing.T) {
	repo := &fakeRepo{gate: make(chan struct{})}
	b := NewLogBuffer(repo, &LogBufferConfig{BatchSize: 100, FlushInterval: time.Hour, MaxSize: 1000})
	b.mu.Lock()
	b.maxBytes = 10 << 10
	b.flushBytes = 4 << 10
	b.mu.Unlock()

	// 6 KiB triggers flushBytes (4 KiB) and moves in-flight into InsertBatch.
	first := b.AddBatch(sizedBatch("1", 6<<10))
	deadline := time.Now().Add(5 * time.Second)
	for {
		b.mu.Lock()
		qlen := len(b.queue)
		b.mu.Unlock()
		if qlen == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("first batch never started flushing")
		}
		time.Sleep(time.Millisecond)
	}

	// In-flight 6 KiB + 6 KiB exceeds 10 KiB -> ErrBufferFull.
	if err := result(t, b.AddBatch(sizedBatch("2", 6<<10))); !errors.Is(err, ErrBufferFull) {
		t.Fatalf("result while in-flight = %v, want ErrBufferFull", err)
	}

	// Release success -> budget freed.
	repo.gate <- struct{}{}
	if err := result(t, first); err != nil {
		t.Fatalf("first batch failed: %v", err)
	}
	b.mu.Lock()
	afterSuccess := b.pendingBytes
	b.mu.Unlock()
	if afterSuccess != 0 {
		t.Fatalf("pendingBytes after success = %d, want 0", afterSuccess)
	}

	// Now test release on failure with both in-flight and queued batches.
	down := errors.New("storage unavailable")
	repo.setErr(down)
	third := b.AddBatch(sizedBatch("3", 6<<10))
	deadline = time.Now().Add(5 * time.Second)
	for {
		b.mu.Lock()
		qlen := len(b.queue)
		b.mu.Unlock()
		if qlen == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("third batch never started flushing")
		}
		time.Sleep(time.Millisecond)
	}
	fourth := b.AddBatch(sizedBatch("4", 2<<10))
	repo.gate <- struct{}{}

	for _, ch := range []<-chan error{third, fourth} {
		if err := result(t, ch); !errors.Is(err, ErrStorageFailed) {
			t.Errorf("failed batch result = %v, want ErrStorageFailed", err)
		}
	}
	b.mu.Lock()
	afterFail := b.pendingBytes
	b.mu.Unlock()
	if afterFail != 0 {
		t.Fatalf("pendingBytes after failure = %d, want 0", afterFail)
	}

	close(repo.gate)
	if err := b.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestLogBuffer_EmptyBufferAcceptsOversizedBatch(t *testing.T) {
	repo := &fakeRepo{gate: make(chan struct{})}
	b := NewLogBuffer(repo, &LogBufferConfig{BatchSize: 100, FlushInterval: time.Hour, MaxSize: 1000})
	b.mu.Lock()
	b.maxBytes = 1 << 10
	b.flushBytes = 100 << 10
	b.mu.Unlock()

	oversized := b.AddBatch(sizedBatch("1", 10<<10))
	pendingResult(t, oversized)

	if err := result(t, b.AddBatch(sizedBatch("2", 512))); !errors.Is(err, ErrBufferFull) {
		t.Fatalf("second batch result = %v, want ErrBufferFull", err)
	}

	close(repo.gate)
	if err := b.Close(); err != nil {
		t.Fatal(err)
	}
	if err := result(t, oversized); err != nil {
		t.Fatalf("oversized batch failed on close: %v", err)
	}
}

func TestLogBuffer_LegacyEntriesBypassByteBudget(t *testing.T) {
	repo := &fakeRepo{err: errors.New("database is away")}
	b := NewLogBuffer(repo, &LogBufferConfig{BatchSize: 100, FlushInterval: time.Hour, MaxSize: 2})
	b.mu.Lock()
	b.maxBytes = 1 << 10
	b.flushBytes = 100 << 10
	b.mu.Unlock()

	for i := 0; i < 3; i++ {
		if err := result(t, b.AddBatch([]*LogRecord{{Message: strings.Repeat("a", 4<<10)}})); err != nil {
			t.Fatalf("legacy entry %d refused: %v", i, err)
		}
	}
	b.mu.Lock()
	pending, pendingBytes := b.pending, b.pendingBytes
	b.mu.Unlock()
	if pending != 2 {
		t.Fatalf("pending = %d, want 2", pending)
	}
	wantBytes := 2 * recordBytes(&LogRecord{ID: strings.Repeat("0", 36), Message: strings.Repeat("a", 4<<10)})
	if pendingBytes != wantBytes {
		t.Fatalf("pendingBytes = %d, want %d", pendingBytes, wantBytes)
	}

	repo.setErr(nil)
	if err := b.Close(); err != nil {
		t.Fatal(err)
	}
	b.mu.Lock()
	leftBytes := b.pendingBytes
	b.mu.Unlock()
	if leftBytes != 0 {
		t.Fatalf("pendingBytes after close = %d, want 0", leftBytes)
	}
}

func TestLogBuffer_ByteBudgetCountsDeeplyNestedFields(t *testing.T) {
	repo := &fakeRepo{gate: make(chan struct{})}
	b := NewLogBuffer(repo, &LogBufferConfig{BatchSize: 100, FlushInterval: time.Hour, MaxSize: 1000})
	b.mu.Lock()
	b.maxBytes = 16 << 10
	b.flushBytes = 100 << 10
	b.mu.Unlock()

	nested := func(id string) []*LogRecord {
		var leaf any = strings.Repeat("z", 10<<10)
		for i := 0; i < 12; i++ {
			leaf = map[string]any{"nested": leaf}
		}
		return []*LogRecord{{ID: id, Fields: map[string]any{"root": leaf}}}
	}

	first := b.AddBatch(nested("1"))
	pendingResult(t, first)
	if err := result(t, b.AddBatch(nested("2"))); !errors.Is(err, ErrBufferFull) {
		t.Fatalf("second deeply nested batch = %v, want ErrBufferFull", err)
	}

	close(repo.gate)
	if err := b.Close(); err != nil {
		t.Fatal(err)
	}
	if err := result(t, first); err != nil {
		t.Fatalf("first batch failed: %v", err)
	}
}

func TestValueBytesOfAWideListAllocatesNothing(t *testing.T) {
	list := make([]any, 10_000)
	for i := range list {
		list[i] = "ab"
	}
	value := any(map[string]any{"list": list, "n": 1.5})
	got := 0
	if allocs := testing.AllocsPerRun(10, func() { got = valueBytes(value) }); allocs != 0 {
		t.Errorf("%v allocations", allocs)
	}
	if want := 32 + (4 + 32) + (24 + 10_000*(16+2)) + (1 + 32 + 16); got != want {
		t.Errorf("valueBytes = %d, want %d", got, want)
	}
}
