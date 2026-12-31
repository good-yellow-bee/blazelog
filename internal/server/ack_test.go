package server

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	blazelogv1 "github.com/good-yellow-bee/blazelog/internal/proto/blazelog/v1"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// fakeBuffer hands every added batch to the test, which decides its result.
type fakeBuffer struct {
	added chan addedBatch
}

type addedBatch struct {
	records []*LogRecord
	result  chan error
}

func (b *fakeBuffer) AddBatch(entries []*LogRecord) <-chan error {
	result := make(chan error, 1)
	b.added <- addedBatch{entries, result}
	return result
}

func (b *fakeBuffer) Close() error { return nil }

func openStream(t *testing.T, buf LogBuffer) blazelogv1.LogService_StreamLogsClient {
	t.Helper()
	client, _, _ := startServer(t, buf)
	stream, err := client.StreamLogs(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return stream
}

func sendEntries(t *testing.T, stream blazelogv1.LogService_StreamLogsClient, seq uint64, n int) {
	t.Helper()
	entries := make([]*blazelogv1.LogEntry, n)
	for i := range entries {
		entries[i] = &blazelogv1.LogEntry{Id: "3d5c1e53-6c1f-4f6e-9d59-3a1c8f2f7e10", Timestamp: timestamppb.Now()}
	}
	if err := stream.Send(&blazelogv1.LogBatch{Sequence: seq, Entries: entries}); err != nil {
		t.Fatal(err)
	}
}

func TestStreamLogs_AcknowledgesAfterStoring(t *testing.T) {
	buf := &fakeBuffer{added: make(chan addedBatch, 10)}
	stream := openStream(t, buf)

	responses := make(chan *blazelogv1.StreamResponse, 10)
	go func() {
		for {
			resp, err := stream.Recv()
			if err != nil {
				return
			}
			responses <- resp
		}
	}()
	next := func() *blazelogv1.StreamResponse {
		select {
		case resp := <-responses:
			return resp
		case <-time.After(5 * time.Second):
			t.Fatal("no response")
			return nil
		}
	}

	sendEntries(t, stream, 1, 2)
	sendEntries(t, stream, 2, 1)
	first, second := <-buf.added, <-buf.added // the second is taken before the first is stored
	second.result <- errors.New("database is away")
	select {
	case resp := <-responses:
		t.Fatalf("response %v before the first batch was stored", resp)
	case <-time.After(50 * time.Millisecond):
	}
	first.result <- nil

	if resp := next(); resp.AckedSequence != 1 || resp.Error != "" {
		t.Errorf("first response %v", resp)
	}
	if resp := next(); resp.AckedSequence != 2 || resp.Error == "" || !resp.Retry {
		t.Errorf("second response %v, want an error with retry", resp)
	}

	sendEntries(t, stream, 3, maxBatchSize+1)
	if resp := next(); resp.AckedSequence != 3 || resp.Error == "" || resp.Retry {
		t.Errorf("response to a batch over the limit %v, want a final error", resp)
	}
	sendEntries(t, stream, 4, maxBatchSize) // the stream goes on
	(<-buf.added).result <- nil
	if resp := next(); resp.AckedSequence != 4 || resp.Error != "" {
		t.Errorf("fourth response %v", resp)
	}
}

func TestStreamLogs_HalfCloseDrainsLastBatchAndReply(t *testing.T) {
	buf := &fakeBuffer{added: make(chan addedBatch, 10)}
	stream := openStream(t, buf)

	sendEntries(t, stream, 1, 1)
	if err := stream.CloseSend(); err != nil {
		t.Fatalf("CloseSend: %v", err)
	}

	var added addedBatch
	select {
	case added = <-buf.added:
	case <-time.After(2 * time.Second):
		t.Fatal("last batch was discarded before reaching buffer")
	}
	added.result <- nil

	resp, err := stream.Recv()
	if err != nil {
		t.Fatalf("expected ack before EOF, got err: %v", err)
	}
	if resp.AckedSequence != 1 || resp.Error != "" {
		t.Fatalf("unexpected response: %+v", resp)
	}
	if _, err := stream.Recv(); !errors.Is(err, io.EOF) {
		t.Fatalf("expected io.EOF after final ack, got: %v", err)
	}
}

func TestStreamLogs_ConfirmsNothingWithoutLogStorage(t *testing.T) {
	var logged bytes.Buffer
	original := log.Writer()
	log.SetOutput(&logged)
	defer log.SetOutput(original)

	stream := openStream(t, nil)
	for seq := uint64(1); seq <= 3; seq++ {
		sendEntries(t, stream, seq, 1)
		resp, err := stream.Recv()
		if err != nil {
			t.Fatal(err)
		}
		if resp.AckedSequence != seq || !resp.Retry || !strings.Contains(resp.Error, "log storage is off") {
			t.Errorf("response %v, want: keep the entries, log storage is off", resp)
		}
	}
	log.SetOutput(original)

	// Once at start and once for the batches.
	if n := strings.Count(logged.String(), "no entries are stored"); n != 2 {
		t.Errorf("logged %d times, want 2:\n%s", n, logged.String())
	}
}

func TestConvertToRecords(t *testing.T) {
	batch := &blazelogv1.LogBatch{AgentId: "agent-1", ProjectId: "shop-a", Entries: []*blazelogv1.LogEntry{
		{Id: "3d5c1e53-6c1f-4f6e-9d59-3a1c8f2f7e10", Timestamp: timestamppb.Now(), Message: strings.Repeat("a", maxMessageLen-1) + "żółw"},
		{Id: "not a UUID", Timestamp: timestamppb.Now()},
		{Timestamp: timestamppb.Now()},
	}}
	p := NewProcessor(false, nil, 30)
	got, again := p.convertToRecords(batch, time.Now()), p.convertToRecords(batch, time.Now())
	batch.AgentId = "agent-2"
	other := p.convertToRecords(batch, time.Now())
	batch.AgentId, batch.ProjectId = "agent-1", "shop-b"
	moved := p.convertToRecords(batch, time.Now())

	for i := range 2 {
		if len(got[i].ID) != 36 || got[i].ID != again[i].ID || got[i].ID == other[i].ID || got[i].ID == moved[i].ID {
			t.Errorf("IDs %q, sent again %q, from another agent %q, in another project %q", got[i].ID, again[i].ID, other[i].ID, moved[i].ID)
		}
	}
	if got[0].ID != "c744df2a-3cff-528b-b8dc-1da0c72e3fb9" {
		t.Errorf("ID %q changed: entries sent again would be stored twice", got[0].ID)
	}
	if got[2].ID != "" {
		t.Errorf("ID %q for an entry without one", got[2].ID)
	}
	if m := got[0].Message; !utf8.ValidString(m) || len(m) != maxMessageLen-1 {
		t.Errorf("message cut to %d bytes, valid UTF-8: %v", len(m), utf8.ValidString(m))
	}
}

func TestKeptDates(t *testing.T) {
	const second = time.Second
	date := func(year int, month time.Month, day int) time.Time {
		return time.Date(year, month, day, 12, 0, 0, 0, time.UTC)
	}
	for name, tc := range map[string]struct {
		now            time.Time
		retention      int
		oldest, latest time.Time
	}{
		"ordinary day":        {date(2026, 6, 15), 30, date(2026, 5, 16), date(2027, 6, 15)},
		"change of the year":  {date(2027, 1, 1), 1, date(2026, 12, 31), date(2028, 1, 1)},
		"last day of a year":  {date(2026, 12, 31), 365, date(2025, 12, 31), date(2027, 12, 31)},
		"after a leap day":    {date(2028, 3, 1), 1, date(2028, 2, 29), date(2029, 3, 1)},
		"on a leap day":       {date(2028, 2, 29), 366, date(2027, 2, 28), date(2029, 3, 1)},
		"local time zone":     {time.Date(2028, 3, 1, 5, 0, 0, 0, time.FixedZone("", 10*3600)), 1, time.Date(2028, 2, 28, 19, 0, 0, 0, time.UTC), time.Date(2029, 3, 1, 19, 0, 0, 0, time.UTC)},
		"retention over 1970": {date(2026, 6, 15), 30000, time.Unix(0, 0), date(2027, 6, 15)},
	} {
		t.Run(name, func(t *testing.T) {
			oldest, latest := keptDates(tc.now, tc.retention)
			if !oldest.Equal(tc.oldest) || !latest.Equal(tc.latest) {
				t.Errorf("kept from %v to %v, want %v to %v", oldest, latest, tc.oldest, tc.latest)
			}
		})
	}

	now := date(2026, 6, 15)
	entries := func(times ...time.Time) *blazelogv1.LogBatch {
		batch := &blazelogv1.LogBatch{AgentId: "agent-1", ProjectId: "shop-a"}
		for _, ts := range times {
			batch.Entries = append(batch.Entries, &blazelogv1.LogEntry{Id: ts.String(), Timestamp: timestamppb.New(ts)})
		}
		return batch
	}
	oldest, latest := date(2026, 5, 16), date(2027, 6, 15)
	batch := entries(oldest, oldest.Add(-second), latest, latest.Add(second), now,
		time.Unix(0, 0), date(1, 1, 1), date(2105, 12, 31), date(9999, 12, 31))
	batch.Entries = append(batch.Entries, &blazelogv1.LogEntry{}) // no date

	var logged bytes.Buffer
	original := log.Writer()
	log.SetOutput(&logged)
	defer log.SetOutput(original)
	got := NewProcessor(false, nil, 30).convertToRecords(batch, now)

	want := []time.Time{oldest, latest, now, now}
	if len(got) != len(want) {
		t.Fatalf("%d entries kept, want %d", len(got), len(want))
	}
	for i := range want {
		if !got[i].Timestamp.Equal(want[i]) {
			t.Errorf("entry %d has the date %v, want %v", i, got[i].Timestamp, want[i])
		}
	}
	const line = "refused 6 of 10 entries from agent agent-1 in project shop-a for their date: 3 older than 30 days, 3 more than a year ahead"
	if n := strings.Count(logged.String(), "\n"); n != 1 || !strings.Contains(logged.String(), line) {
		t.Errorf("logged %q, want one line: %s", logged.String(), line)
	}

	logged.Reset()
	NewProcessor(false, nil, 30).convertToRecords(entries(now), now)
	if logged.Len() > 0 {
		t.Errorf("logged %q for a batch with nothing refused", logged.String())
	}
}

func TestStreamLogs_AcknowledgesEntriesRefusedForTheirDate(t *testing.T) {
	buf := &fakeBuffer{added: make(chan addedBatch, 10)}
	stream := openStream(t, buf)
	batch := &blazelogv1.LogBatch{Sequence: 1, Entries: []*blazelogv1.LogEntry{
		{Id: "old", Timestamp: timestamppb.New(time.Now().AddDate(0, 0, -31))},
		{Id: "new", Timestamp: timestamppb.Now()},
	}}
	if err := stream.Send(batch); err != nil {
		t.Fatal(err)
	}
	added := <-buf.added
	if len(added.records) != 1 || added.records[0].ID != storedID("agent-1", "shop-a", "new") {
		t.Errorf("handed on for storing: %d entries, want only the new one", len(added.records))
	}
	added.result <- nil
	if resp, err := stream.Recv(); err != nil || resp.AckedSequence != 1 || resp.Error != "" {
		t.Errorf("response %v, %v", resp, err)
	}
}
