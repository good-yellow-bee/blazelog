package agent

import (
	"context"
	"errors"
	"fmt"
	"log"
	"sync/atomic"
	"time"

	"github.com/good-yellow-bee/blazelog/internal/agent/buffer"
	blazelogv1 "github.com/good-yellow-bee/blazelog/internal/proto/blazelog/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

const (
	// maxBatchSize is the most entries a server takes in one batch.
	maxBatchSize = 100

	// maxBatchBytes keeps a batch under the 4 MB a server takes in one gRPC message.
	maxBatchBytes = 3 * 1024 * 1024

	// The window is what may be sent before the first batch is acknowledged. It has
	// to be larger than the server's insert size, or the server would wait for its
	// flush interval every time.
	windowEntries = 15000
	windowBytes   = 16 * 1024 * 1024

	// ackTimeout is how long a batch may go without a response. The server answers
	// within its flush interval and the time limits of its insert.
	ackTimeout = 2 * time.Minute

	// While the server cannot store, the agent tries again at growing intervals.
	retryInitial = time.Second
	retryMax     = 10 * time.Second
)

// sentBatch is a batch waiting for the server's response.
type sentBatch struct {
	sequence uint64
	entries  int
	last     bool         // the last one sent of the buffer's batch
	batch    buffer.Batch // the buffer's batch, only on the last one
}

// sendEntries sends the buffered entries of a lane until ctx ends, over one connection
// after another.
func (a *Agent) sendEntries(ctx context.Context, l *lane) {
	var broken *Client
	for {
		wait := 100 * time.Millisecond
		client := a.connMgr.Client()
		switch {
		case client == nil:
		case client == broken:
			a.connMgr.TriggerReconnect(client)
		case l.buffer.Len() > 0:
			if err := a.sendOver(ctx, l, client); err != nil && ctx.Err() == nil {
				log.Printf("[agent] connection to the server failed, %d entries of %s wait on disk: %v", l.buffer.Len(), l, err)
				atomic.AddUint64(&a.errorCount, 1)
				broken = client
				a.connMgr.TriggerReconnect(client)
				wait = a.config.ReconnectInitial
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
	}
}

// sendOver sends a lane's entries over one connection until it fails, beginning with the
// first entry that is not acknowledged. Entries leave the buffer only when the server has
// stored them. It returns nil if the server closed the stream because nothing was sent.
func (a *Agent) sendOver(ctx context.Context, l *lane, client *Client) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stream, err := client.OpenStream(ctx)
	if err != nil {
		return err
	}
	responses, errs := stream.Responses(ctx)

	batchSize := a.config.BatchSize
	if limit := client.MaxBatchSize(); limit > 0 && limit < batchSize {
		batchSize = limit
	}

	var (
		sent        []sentBatch
		sentEntries int
		sentBytes   int64
		refusing    bool // the server could not store the last batch it answered
		retry       = NewBackoffWithConfig(retryInitial, retryMax, 2, 0.1)
		pause       <-chan time.Time
	)
	overdue := time.NewTimer(ackTimeout)
	defer overdue.Stop()

	l.buffer.Rewind()
	for {
		room := sentEntries+batchSize <= windowEntries && sentBytes < windowBytes
		if refusing {
			room = len(sent) == 0 // try with one batch
		}

		idle := !room || pause != nil
		if !idle {
			batch, err := l.buffer.Next(batchSize, maxBatchBytes)
			if err != nil {
				return fmt.Errorf("read buffer: %w", err)
			}
			if len(batch.Entries) > 0 {
				if len(sent) == 0 {
					overdue.Reset(ackTimeout)
				}
				for _, part := range a.byProject(l, batch.Entries) {
					sequence, err := stream.Send(part.project, part.entries)
					if err != nil {
						return err
					}
					sent = append(sent, sentBatch{sequence: sequence, entries: len(part.entries)})
					sentEntries += len(part.entries)
				}
				batch.Entries = nil // they are on disk, no need to hold them in memory
				sent[len(sent)-1].last, sent[len(sent)-1].batch = true, batch
				sentBytes += batch.Size
			}
			idle = batch.Size == 0
		}

		// With more to send, only look whether something has come in.
		more := make(chan struct{})
		if !idle {
			close(more)
		}

		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-more:
		case <-l.stored:
		case <-pause:
			pause = nil
		case <-overdue.C:
			if len(sent) > 0 {
				return errors.New("the server does not answer")
			}
		case err := <-errs:
			if len(sent) == 0 && status.Code(err) == codes.DeadlineExceeded {
				return nil
			}
			if err == nil {
				err = errors.New("stream closed")
			}
			return err
		case resp, ok := <-responses:
			if !ok {
				return errors.New("stream closed")
			}
			if resp.Command != nil {
				a.handleCommand(resp.Command)
			}
			if len(sent) == 0 || resp.AckedSequence != sent[0].sequence {
				continue // about a batch given up when the server asked to retry
			}
			overdue.Reset(ackTimeout)

			if resp.Error != "" && resp.Retry {
				if known := l.refusal.Load(); known == nil || *known != resp.Error {
					log.Printf("[agent] the server does not store entries of %s now, %d wait on disk: %s", l, l.buffer.Len(), resp.Error)
				}
				l.refusal.Store(&resp.Error)
				refusing = true
				sent, sentEntries, sentBytes = nil, 0, 0
				l.buffer.Rewind()
				pause = time.After(retry.Next())
				continue
			}

			batch := sent[0]
			sent = sent[1:]
			sentEntries -= batch.entries
			sentBytes -= batch.batch.Size
			if resp.Error != "" {
				total := atomic.AddUint64(&a.entriesRefused, uint64(batch.entries))
				atomic.AddUint64(&a.errorCount, 1)
				log.Printf("[agent] ERROR: the server refused %d entries for good, %d since start: %s", batch.entries, total, resp.Error)
			} else {
				atomic.AddUint64(&a.entriesSent, uint64(batch.entries))
			}
			if !batch.last {
				continue
			}
			if l.refusal.Swap(nil) != nil {
				log.Printf("[agent] the server takes entries of %s again", l)
			}
			if refusing {
				refusing = false
				retry.Reset()
			}
			if err := l.buffer.Ack(batch.batch); err != nil {
				log.Printf("[agent] %v", err)
			}
			notify(l.freed)
		}
	}
}

// notify wakes the receiver of a channel with room for one signal.
func notify(ch chan struct{}) {
	select {
	case ch <- struct{}{}:
	default:
	}
}

// handleCommand handles server commands.
func (a *Agent) handleCommand(cmd *blazelogv1.ServerCommand) {
	switch cmd.Type {
	case blazelogv1.CommandType_COMMAND_TYPE_UNSPECIFIED:
		a.logf("received unspecified command")
	case blazelogv1.CommandType_COMMAND_TYPE_SHUTDOWN:
		a.logf("received shutdown command")
		// TODO: Trigger graceful shutdown
	case blazelogv1.CommandType_COMMAND_TYPE_PAUSE:
		a.logf("received pause command")
		// TODO: Pause collection
	case blazelogv1.CommandType_COMMAND_TYPE_RESUME:
		a.logf("received resume command")
		// TODO: Resume collection
	case blazelogv1.CommandType_COMMAND_TYPE_RELOAD_CONFIG:
		a.logf("received reload config command")
		// TODO: Reload configuration
	default:
		a.logf("received unknown command: %v", cmd.Type)
	}
}
