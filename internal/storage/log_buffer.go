package storage

import (
	"context"
	"errors"
	"log"
	"sync"
	"time"

	"github.com/good-yellow-bee/blazelog/internal/metrics"
	"github.com/google/uuid"
)

var (
	// ErrBufferStopped is the result of a batch added to a stopped buffer.
	ErrBufferStopped = errors.New("log buffer is stopped")
	// ErrBufferFull is the result of a batch added while storing cannot keep up.
	ErrBufferFull = errors.New("log buffer is full")
	// ErrStorageFailed is the result sent to waiting agents when a flush to log storage fails.
	ErrStorageFailed = errors.New("log storage failed, see the server log")
)

const (
	// maxInsertRows ends the collecting of batches for one insert.
	maxInsertRows = 10000

	insertTimeout = 30 * time.Second
)

// LogBuffer joins the batches of all agents into larger inserts and tells the
// sender of each batch when it is stored.
//
// A batch that cannot be stored is given back to its sender with the error. Only
// batches without entry IDs, from agents that do not resend, are kept for the
// next attempt; at MaxSize the oldest of these are dropped.
type LogBuffer struct {
	repo          LogRepository
	batchSize     int
	flushInterval time.Duration
	maxSize       int

	mu       sync.Mutex
	queue    []*pendingBatch
	pending  int // entries in queue and in the running insert
	stopped  bool
	dropped  int64
	flushed  int64
	inserted int64

	flushCh chan struct{}
	stopCh  chan struct{}
	doneCh  chan struct{}

	// flushErr holds the error from the final flush on shutdown.
	flushErr error
}

type pendingBatch struct {
	records []*LogRecord
	result  chan error // nil: the sender does not resend, so the batch is kept until stored
}

// LogBufferConfig holds LogBuffer configuration.
type LogBufferConfig struct {
	// BatchSize is the number of entries to trigger a flush, at most 10,000.
	BatchSize int

	// FlushInterval is the time interval to trigger a flush.
	FlushInterval time.Duration

	// MaxSize is the maximum number of entries held.
	MaxSize int
}

// NewLogBuffer creates a new log buffer.
func NewLogBuffer(repo LogRepository, config *LogBufferConfig) *LogBuffer {
	// Apply defaults
	if config.BatchSize == 0 {
		config.BatchSize = 1000
	}
	if config.BatchSize > maxInsertRows {
		log.Printf("warning: clickhouse batch size %d is over the maximum, using %d", config.BatchSize, maxInsertRows)
		config.BatchSize = maxInsertRows
	}
	if config.FlushInterval == 0 {
		config.FlushInterval = 5 * time.Second
	}
	if config.MaxSize == 0 {
		config.MaxSize = 100000
	}

	b := &LogBuffer{
		repo:          repo,
		batchSize:     config.BatchSize,
		flushInterval: config.FlushInterval,
		maxSize:       config.MaxSize,
		flushCh:       make(chan struct{}, 1),
		stopCh:        make(chan struct{}),
		doneCh:        make(chan struct{}),
	}

	go b.flushLoop()
	return b
}

// AddBatch takes entries for storing. The channel gets one result: nil once they
// are stored, or an error if they are not and the sender has to send them again.
// Entries without an ID are accepted at once, as their sender keeps no copy.
func (b *LogBuffer) AddBatch(entries []*LogRecord) <-chan error {
	result := make(chan error, 1)
	if len(entries) == 0 {
		result <- nil
		return result
	}

	batch := &pendingBatch{records: entries, result: result}
	for _, entry := range entries {
		if entry.ID == "" {
			entry.ID = uuid.NewString()
			batch.result = nil
		}
	}

	b.mu.Lock()
	defer b.mu.Unlock()

	switch {
	case b.stopped:
		result <- ErrBufferStopped
		return result
	case b.pending+len(entries) <= b.maxSize:
	case batch.result != nil:
		result <- ErrBufferFull
		return result
	default:
		b.dropOldestKept(b.pending + len(entries) - b.maxSize)
	}
	if batch.result == nil {
		result <- nil
	}

	b.queue = append(b.queue, batch)
	b.setPending(b.pending + len(entries))
	if b.pending >= b.batchSize {
		select {
		case b.flushCh <- struct{}{}:
		default:
		}
	}
	return result
}

// dropOldestKept drops kept batches until excess entries are gone, under b.mu.
func (b *LogBuffer) dropOldestKept(excess int) {
	queue := b.queue[:0]
	dropped := 0
	for _, batch := range b.queue {
		if batch.result == nil && dropped < excess {
			dropped += len(batch.records)
			continue
		}
		queue = append(queue, batch)
	}
	if dropped == 0 {
		return
	}
	b.queue = queue
	b.setPending(b.pending - dropped)
	b.dropped += int64(dropped)
	metrics.BufferDroppedTotal.Add(float64(dropped))
	log.Printf("ERROR: log buffer overflow, dropped %d oldest entries", dropped)
}

// dropKept counts what is lost when the buffer stops without having stored it.
func (b *LogBuffer) dropKept() {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.pending == 0 {
		return
	}
	log.Printf("ERROR: %d entries of agents that do not resend are lost at shutdown", b.pending)
	b.dropped += int64(b.pending)
	metrics.BufferDroppedTotal.Add(float64(b.pending))
	b.queue = nil
	b.setPending(0)
}

func (b *LogBuffer) setPending(n int) {
	b.pending = n
	metrics.BufferPending.Set(float64(n))
}

// flushLoop stores the queue at every interval and whenever a full batch is waiting.
func (b *LogBuffer) flushLoop() {
	defer close(b.doneCh)
	ticker := time.NewTicker(b.flushInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ticker.C:
			_ = b.flush(1) // logged there
		case <-b.flushCh:
			_ = b.flush(b.batchSize)
		case <-b.stopCh:
			b.flushErr = b.flush(1)
			b.dropKept()
			return
		}
	}
}

// flush inserts until fewer than atLeast entries are waiting.
func (b *LogBuffer) flush(atLeast int) error {
	for {
		b.mu.Lock()
		if b.pending < atLeast || len(b.queue) == 0 {
			b.mu.Unlock()
			return nil
		}
		var records []*LogRecord
		n := 0
		for n < len(b.queue) && len(records) < maxInsertRows {
			records = append(records, b.queue[n].records...)
			n++
		}
		batches := b.queue[:n:n]
		b.queue = b.queue[n:]
		b.mu.Unlock()

		ctx, cancel := context.WithTimeout(context.Background(), insertTimeout)
		err := b.repo.InsertBatch(ctx, records)
		cancel()
		if err != nil {
			b.giveBack(batches, err)
			return err
		}

		b.mu.Lock()
		b.setPending(b.pending - len(records))
		b.flushed++
		b.inserted += int64(len(records))
		b.mu.Unlock()
		metrics.BufferFlushesTotal.Inc()
		metrics.BufferInsertedTotal.Add(float64(len(records)))
		for _, batch := range batches {
			if batch.result != nil {
				batch.result <- nil
			}
		}
	}
}

// giveBack returns the failed batches and everything queued behind them to their
// senders, and queues again those whose sender keeps no copy.
func (b *LogBuffer) giveBack(failed []*pendingBatch, err error) {
	b.mu.Lock()
	defer b.mu.Unlock()

	var kept []*pendingBatch
	pending, returned := 0, 0
	for _, batch := range append(failed, b.queue...) {
		if batch.result == nil {
			kept = append(kept, batch)
			pending += len(batch.records)
			continue
		}
		batch.result <- ErrStorageFailed
		returned += len(batch.records)
	}
	b.queue = kept
	b.setPending(pending)
	metrics.BufferFlushErrors.Inc()
	// At a stop the kept entries may have no next attempt: dropKept reports them as lost.
	outcome, keptAs := "nothing is lost: ", "kept to be stored again"
	if b.stopped && pending > 0 {
		outcome, keptAs = "", "not stored while the server stops"
	}
	log.Printf("log buffer flush error, %s%d entries given back to their agents to be sent again, %d %s: %v",
		outcome, returned, pending, keptAs, err)
}

// Close stops the buffer and flushes remaining entries.
// Returns an error if the final flush fails, indicating potential data loss.
func (b *LogBuffer) Close() error {
	b.mu.Lock()
	if b.stopped {
		b.mu.Unlock()
		return nil // Already stopped
	}
	b.stopped = true
	b.mu.Unlock()

	close(b.stopCh)
	<-b.doneCh
	return b.flushErr
}

// Stats returns buffer statistics.
func (b *LogBuffer) Stats() LogBufferStats {
	b.mu.Lock()
	defer b.mu.Unlock()

	return LogBufferStats{
		Pending:  b.pending,
		Dropped:  b.dropped,
		Flushed:  b.flushed,
		Inserted: b.inserted,
	}
}

// LogBufferStats contains buffer statistics.
type LogBufferStats struct {
	// Pending is the number of entries not stored yet.
	Pending int

	// Dropped is the total number of entries lost: the buffer was full, or stopped.
	Dropped int64

	// Flushed is the total number of flush operations.
	Flushed int64

	// Inserted is the total number of entries stored, repeated ones included.
	Inserted int64
}
