package buffer

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	blazelogv1 "github.com/good-yellow-bee/blazelog/internal/proto/blazelog/v1"
	"google.golang.org/protobuf/proto"
)

func open(t *testing.T, cfg Config) *DiskBuffer {
	t.Helper()
	b, err := NewDiskBuffer(cfg)
	if err != nil {
		t.Fatalf("NewDiskBuffer: %v", err)
	}
	t.Cleanup(func() { b.Close() })
	return b
}

// numbered returns the entries from..to-1.
func numbered(from, to int) []*blazelogv1.LogEntry {
	var entries []*blazelogv1.LogEntry
	for i := from; i < to; i++ {
		entries = append(entries, &blazelogv1.LogEntry{Id: fmt.Sprintf("id-%d", i), Message: fmt.Sprintf("entry %d", i)})
	}
	return entries
}

// size is what an entry takes in the file.
func size(entry *blazelogv1.LogEntry) int64 { return recordHeaderSize + int64(proto.Size(entry)) }

// reopen opens the buffer again as after a crash: Close writes nothing.
func reopen(t *testing.T, b *DiskBuffer) *DiskBuffer {
	t.Helper()
	b.Close()
	return open(t, b.config)
}

func marshal(t *testing.T, entries ...*blazelogv1.LogEntry) [][]byte {
	t.Helper()
	var out [][]byte
	for _, entry := range entries {
		data, err := proto.Marshal(entry)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, data)
	}
	return out
}

func unmarshal(t *testing.T, batch Batch) []*blazelogv1.LogEntry {
	t.Helper()
	var out []*blazelogv1.LogEntry
	for _, data := range batch.Entries {
		entry := &blazelogv1.LogEntry{}
		if err := proto.Unmarshal(data, entry); err != nil {
			t.Fatal(err)
		}
		out = append(out, entry)
	}
	return out
}

func write(t *testing.T, b *DiskBuffer, from, to int) {
	t.Helper()
	if err := b.Write(marshal(t, numbered(from, to)...), nil); err != nil {
		t.Fatalf("Write: %v", err)
	}
	b.Release()
}

// expect reads the entries from..to-1 with Next.
func expect(t *testing.T, b *DiskBuffer, from, to int) Batch {
	t.Helper()
	batch, err := b.Next(to-from, 1<<30)
	if err != nil {
		t.Fatalf("Next: %v", err)
	}
	if len(batch.Entries) != to-from {
		t.Fatalf("Next returned %d entries, want %d", len(batch.Entries), to-from)
	}
	for i, entry := range unmarshal(t, batch) {
		if want := fmt.Sprintf("entry %d", from+i); entry.Message != want {
			t.Fatalf("got %q, want %q", entry.Message, want)
		}
	}
	return batch
}

func ack(t *testing.T, b *DiskBuffer, batch Batch) {
	t.Helper()
	if err := b.Ack(batch); err != nil {
		t.Fatalf("Ack: %v", err)
	}
}

func TestDiskBuffer_WritesBetweenReadsKeepEveryEntry(t *testing.T) {
	b := open(t, Config{Dir: t.TempDir()})
	write(t, b, 0, 500)
	first := expect(t, b, 0, 100)
	write(t, b, 500, 600)
	second := expect(t, b, 100, 300)
	ack(t, b, first)
	write(t, b, 600, 700)
	ack(t, b, second)
	ack(t, b, expect(t, b, 300, 700))
	if b.Len() != 0 || b.Size() != 0 {
		t.Errorf("Len %d, Size %d after everything was acknowledged", b.Len(), b.Size())
	}
	write(t, b, 700, 710)
	expect(t, b, 700, 710)
}

func TestDiskBuffer_RestartGoesOnAfterAcknowledged(t *testing.T) {
	cfg := Config{Dir: t.TempDir()}
	b := open(t, cfg)
	write(t, b, 0, 1000)
	ack(t, b, expect(t, b, 0, 400))
	expect(t, b, 400, 600) // sent, not acknowledged

	b = reopen(t, b)
	if b.Len() != 600 {
		t.Errorf("Len = %d after restart, want 600", b.Len())
	}
	ack(t, b, expect(t, b, 400, 1000))
	if b = reopen(t, b); b.Len() != 0 {
		t.Errorf("Len = %d after restart, want 0", b.Len())
	}
}

func TestDiskBuffer_Rewind(t *testing.T) {
	b := open(t, Config{Dir: t.TempDir()})
	write(t, b, 0, 10)
	ack(t, b, expect(t, b, 0, 3))
	expect(t, b, 3, 10)
	b.Rewind()
	expect(t, b, 3, 10)
}

func TestDiskBuffer_NextWaitsForRelease(t *testing.T) {
	cfg := Config{Dir: t.TempDir()}
	b := open(t, cfg)
	write(t, b, 0, 5)
	if err := b.Write(marshal(t, numbered(5, 10)...), nil); err != nil {
		t.Fatal(err)
	}
	batch, err := b.Next(100, 1<<20)
	if err != nil || len(batch.Entries) != 5 {
		t.Fatalf("Next returned %d entries, error %v; want the 5 released", len(batch.Entries), err)
	}
	ack(t, b, batch)
	b = reopen(t, b)
	expect(t, b, 5, 10)
}

func TestDiskBuffer_KeepsNotesWithTheirEntries(t *testing.T) {
	b := open(t, Config{Dir: t.TempDir()})
	for i, note := range []string{"first", "second", "torn"} {
		if err := b.Write(marshal(t, numbered(10*i, 10*i+10)...), []byte(note)); err != nil {
			t.Fatal(err)
		}
	}
	b.Release()
	path := b.path
	b.Close()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(path, info.Size()-1); err != nil {
		t.Fatal(err)
	}

	b = open(t, b.config)
	if got := string(bytes.Join(b.Notes(), []byte(","))); got != "first,second" {
		t.Errorf("notes %q", got)
	}
	expect(t, b, 0, 20) // the last write is not whole: none of it may stay
	if b.Len() != 20 {
		t.Errorf("Len %d, want 20", b.Len())
	}
}

// A power failure can leave any page of an unsynced write out, not only the last.
func TestDiskBuffer_DamagedLastWriteIsReadAgain(t *testing.T) {
	first := size(numbered(10, 11)[0])
	for name, tt := range map[string]struct {
		fromEnd int64
		left    int
	}{
		"entry": {recordHeaderSize + int64(len("last")) + first/2, 19},
		"note":  {2, 20},
	} {
		t.Run(name, func(t *testing.T) {
			b := open(t, Config{Dir: t.TempDir()})
			for i, note := range []string{"first", "last"} {
				if err := b.Write(marshal(t, numbered(10*i, 10*i+10)...), []byte(note)); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := b.file.WriteAt([]byte{0}, b.end-tt.fromEnd); err != nil {
				t.Fatal(err)
			}
			b = reopen(t, b)
			if got := string(bytes.Join(b.Notes(), []byte(","))); got != "first" || b.Damaged() != 1 {
				t.Errorf("notes %q, %d damaged", got, b.Damaged())
			}
			expect(t, b, 0, tt.left)
			if b.Len() != tt.left {
				t.Errorf("Len %d, want %d", b.Len(), tt.left)
			}

			// The same after the next start, also with the damaged entry behind it.
			b.Rewind()
			batch, err := b.Next(15, 1<<20)
			if err != nil {
				t.Fatal(err)
			}
			ack(t, b, batch)
			if err := b.Write(marshal(t, numbered(20, 30)...), []byte("next")); err != nil {
				t.Fatal(err)
			}
			if got := string(bytes.Join(reopen(t, b).Notes(), []byte(","))); got != "next" {
				t.Errorf("notes %q after the next start", got)
			}
		})
	}
}

func TestDiskBuffer_DamagedRecordsDoNotFillIt(t *testing.T) {
	b := open(t, Config{Dir: t.TempDir(), MaxSize: 1000})
	write(t, b, 0, 20)
	for pos := int64(headerSize); pos < b.end; pos += size(numbered(10, 11)[0]) - 1 {
		if _, err := b.file.WriteAt([]byte{0xff, 0xff, 0xff}, pos+recordHeaderSize); err != nil {
			t.Fatal(err)
		}
	}
	for b.Len() > 0 {
		before := b.Len()
		batch, err := b.Next(100, 1<<20)
		if err != nil {
			t.Fatal(err)
		}
		if len(batch.Entries) > 0 {
			ack(t, b, batch)
		}
		if b.Len() == before {
			t.Fatalf("%d entries never leave the buffer", before)
		}
	}
	if b.Size() != 0 {
		t.Errorf("%d bytes are still used", b.Size())
	}
}

func TestDiskBuffer_DamageFoundTwiceCountsOnce(t *testing.T) {
	b := open(t, Config{Dir: t.TempDir()})
	write(t, b, 0, 4)
	if _, err := b.file.WriteAt([]byte{0xff, 0xff}, headerSize+recordHeaderSize); err != nil {
		t.Fatal(err)
	}
	for range 3 {
		if _, err := b.Next(4, 1<<20); err != nil {
			t.Fatal(err)
		}
		b.Rewind()
	}
	ack(t, b, expect(t, b, 1, 2))
	expect(t, b, 2, 4)
	if b.Len() != 2 || b.Damaged() != 1 {
		t.Errorf("Len %d, Damaged %d, want 2 and 1", b.Len(), b.Damaged())
	}
}

func TestDiskBuffer_DamagedHeaderKeepsEntries(t *testing.T) {
	for name, damage := range map[string]struct {
		offset int64
		data   []byte
	}{
		"first byte": {0, []byte{0}},
		"format":     {2, []byte{0}},
		"position":   {15, []byte{0xff}},
		"all":        {0, make([]byte, headerSize)},
	} {
		t.Run(name, func(t *testing.T) {
			b := open(t, Config{Dir: t.TempDir()})
			write(t, b, 0, 4)
			ack(t, b, expect(t, b, 0, 2))
			if _, err := b.file.WriteAt(damage.data, damage.offset); err != nil {
				t.Fatal(err)
			}
			expect(t, reopen(t, b), 0, 4)
		})
	}
}

func TestDiskBuffer_OneAgentPerDirectory(t *testing.T) {
	b := open(t, Config{Dir: t.TempDir()})
	if second, err := NewDiskBuffer(b.config); err == nil {
		second.Close()
		t.Fatal("a second agent opened the same directory")
	}
	reopen(t, b)
}

func TestDiskBuffer_NextLimitsBytes(t *testing.T) {
	b := open(t, Config{Dir: t.TempDir()})
	big := func(n int) *blazelogv1.LogEntry { return &blazelogv1.LogEntry{Message: strings.Repeat("x", n)} }
	if err := b.Write(marshal(t, big(400), big(400), big(400), big(5000), big(10)), nil); err != nil {
		t.Fatal(err)
	}
	b.Release()
	for i, want := range []int{2, 1, 1, 1, 0} {
		batch, err := b.Next(100, 1000)
		if err != nil {
			t.Fatal(err)
		}
		if len(batch.Entries) != want {
			t.Errorf("batch %d has %d entries, want %d", i, len(batch.Entries), want)
		}
	}
}

func TestDiskBuffer_FullTakesNothingAndDropsNothing(t *testing.T) {
	b := open(t, Config{Dir: t.TempDir(), MaxSize: 2000})
	written := 0
	for {
		err := b.Write(marshal(t, numbered(written, written+10)...), nil)
		if errors.Is(err, ErrBufferFull) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		written += 10
	}
	b.Release()
	if b.Len() != written || b.Size() > 2000 {
		t.Errorf("Len %d, Size %d, want %d entries in at most 2000 bytes", b.Len(), b.Size(), written)
	}
	ack(t, b, expect(t, b, 0, 10))
	write(t, b, written, written+10)
	expect(t, b, 10, written+10)
}

func TestDiskBuffer_CompactsWhileReading(t *testing.T) {
	cfg := Config{Dir: t.TempDir()}
	b := open(t, cfg)
	entries := numbered(0, 3000)
	for _, entry := range entries {
		entry.Raw = strings.Repeat("r", 10000)
	}
	if err := b.Write(marshal(t, entries...), nil); err != nil {
		t.Fatal(err)
	}
	b.Release()
	full := b.Size()
	for i := 0; i < 2500; i += 100 {
		ahead := expect(t, b, i, i+100)
		ack(t, b, ahead)
	}
	info, err := os.Stat(b.path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Size() > full/2 {
		t.Errorf("file has %d of %d bytes, acknowledged entries were not removed", info.Size(), full)
	}
	write(t, b, 3000, 3010)
	expect(t, b, 2500, 3010)
	b = reopen(t, b)
	expect(t, b, 2500, 3010)
}

func TestDiskBuffer_FailedCompactKeepsAcknowledged(t *testing.T) {
	b := open(t, Config{Dir: t.TempDir()})
	entries := numbered(0, 30)
	for _, entry := range entries {
		entry.Raw = strings.Repeat("r", 1024*1024)
	}
	if err := b.Write(marshal(t, entries...), nil); err != nil {
		t.Fatal(err)
	}
	b.Release()
	if err := os.Mkdir(b.path+".tmp", 0700); err != nil { // no new file can be made
		t.Fatal(err)
	}
	failed := 0
	for i := range 25 {
		if err := b.Ack(expect(t, b, i, i+1)); err != nil {
			failed++
		}
	}
	if failed != 1 {
		t.Errorf("compacting failed %d times, want one try", failed)
	}
	if err := os.Remove(b.path + ".tmp"); err != nil {
		t.Fatal(err)
	}
	expect(t, reopen(t, b), 25, 30)
}

func TestDiskBuffer_SkipsDamagedRecords(t *testing.T) {
	tests := map[string]struct {
		damage func(t *testing.T, f *os.File, length int64)
		want   []string
	}{
		"last record cut in its data": {
			func(t *testing.T, f *os.File, length int64) { truncate(t, f, length-3) },
			[]string{"entry 0", "entry 1", "entry 2"},
		},
		"last record cut in its length": {
			func(t *testing.T, f *os.File, length int64) {
				truncate(t, f, length-recordHeaderSize-size(numbered(3, 4)[0])+2)
			},
			[]string{"entry 0", "entry 1", "entry 2"},
		},
		"zeros at the end": {
			func(t *testing.T, f *os.File, length int64) { truncate(t, f, length+100) },
			[]string{"entry 0", "entry 1", "entry 2", "entry 3"},
		},
		"changed byte in the middle": {
			func(t *testing.T, f *os.File, _ int64) {
				if _, err := f.WriteAt([]byte{0xff}, headerSize+size(numbered(0, 1)[0])+recordHeaderSize+recordHeaderSize+4); err != nil {
					t.Fatal(err)
				}
			},
			[]string{"entry 0", "entry 2", "entry 3"},
		},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			cfg := Config{Dir: t.TempDir()}
			b := open(t, cfg)
			for i := 0; i < 4; i++ {
				write(t, b, i, i+1)
			}
			b.Close()

			f, err := os.OpenFile(b.path, os.O_RDWR, 0)
			if err != nil {
				t.Fatal(err)
			}
			info, err := f.Stat()
			if err != nil {
				t.Fatal(err)
			}
			tt.damage(t, f, info.Size())
			f.Close()

			b = open(t, cfg)
			if b.Damaged() != 1 || b.Len() != len(tt.want) {
				t.Errorf("Damaged %d, Len %d, want 1 and %d", b.Damaged(), b.Len(), len(tt.want))
			}
			write(t, b, 9, 10) // the buffer still works
			batch, err := b.Next(100, 1<<20)
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, entry := range unmarshal(t, batch) {
				got = append(got, entry.Message)
			}
			if want := append(tt.want, "entry 9"); strings.Join(got, ",") != strings.Join(want, ",") {
				t.Errorf("read %q, want %q", got, want)
			}
			ack(t, b, batch)
			if b.Len() != 0 {
				t.Errorf("Len %d after everything was acknowledged", b.Len())
			}
		})
	}
}

func truncate(t *testing.T, f *os.File, size int64) {
	t.Helper()
	if err := f.Truncate(size); err != nil {
		t.Fatal(err)
	}
}

func TestDiskBuffer_ConvertsFirstFormat(t *testing.T) {
	cfg := Config{Dir: t.TempDir()}
	path := filepath.Join(cfg.Dir, "buffer.dat")
	var data []byte
	for i := 0; i < 20; i++ {
		record, err := proto.Marshal(&blazelogv1.LogEntry{Message: fmt.Sprintf("entry %d", i)})
		if err != nil {
			t.Fatal(err)
		}
		data = append(binary.BigEndian.AppendUint32(data, uint32(len(record))), record...)
	}
	if err := os.WriteFile(path, data[:len(data)-2], 0644); err != nil {
		t.Fatal(err)
	}

	b := open(t, cfg)
	if b.Damaged() != 1 {
		t.Errorf("Damaged = %d, want the cut last record", b.Damaged())
	}
	ids := unmarshal(t, expect(t, b, 0, 19))
	if ids[0].Id == "" || ids[0].Id == ids[1].Id {
		t.Errorf("IDs %q and %q, want two different ones", ids[0].Id, ids[1].Id)
	}
	again := unmarshal(t, expect(t, reopen(t, b), 0, 19))
	if again[0].Id != ids[0].Id {
		t.Error("the entry has another ID after a restart")
	}
}

func TestDiskBuffer_FileMode(t *testing.T) {
	cfg := Config{Dir: t.TempDir()}
	path := filepath.Join(cfg.Dir, "buffer.dat")
	if err := os.WriteFile(path, nil, 0644); err != nil {
		t.Fatal(err)
	}
	open(t, cfg)
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0600 {
		t.Errorf("mode %o, want 600", info.Mode().Perm())
	}
}

func TestDiskBuffer_Closed(t *testing.T) {
	b := open(t, Config{Dir: t.TempDir()})
	b.Close()
	if err := b.Write(marshal(t, numbered(0, 1)...), nil); !errors.Is(err, ErrBufferClosed) {
		t.Errorf("Write after Close: %v", err)
	}
	if _, err := b.Next(1, 1); !errors.Is(err, ErrBufferClosed) {
		t.Errorf("Next after Close: %v", err)
	}
	if err := b.Close(); err != nil {
		t.Errorf("second Close: %v", err)
	}
}

func TestDiskBuffer_KeepNoteShrinksAndSurvivesReopen(t *testing.T) {
	cfg := Config{Dir: t.TempDir()}
	b := open(t, cfg)
	big := make([][]byte, 20)
	for i := range big {
		big[i] = []byte(strings.Repeat("x", 2048))
	}
	if err := b.Write(big, []byte("pos-100")); err != nil {
		t.Fatal(err)
	}
	b.Release()
	beforeInfo, err := os.Stat(b.path)
	if err != nil {
		t.Fatal(err)
	}

	b.KeepNote([]byte("pos-100"))
	batch, err := b.Next(100, 1024*1024)
	if err != nil {
		t.Fatal(err)
	}
	if len(batch.Entries) != 20 {
		t.Fatalf("got %d entries, want 20", len(batch.Entries))
	}
	if err := b.Ack(batch); err != nil {
		t.Fatal(err)
	}
	if b.Len() != 0 {
		t.Fatalf("Len = %d, want 0", b.Len())
	}
	afterInfo, err := os.Stat(b.path)
	if err != nil {
		t.Fatal(err)
	}
	if afterInfo.Size() >= beforeInfo.Size()/2 || afterInfo.Size() > 256 {
		t.Fatalf("buffer file did not shrink: before=%d after=%d", beforeInfo.Size(), afterInfo.Size())
	}

	b = reopen(t, b)
	if b.Len() != 0 {
		t.Fatalf("reopened Len = %d, want 0", b.Len())
	}
	if got := string(bytes.Join(b.Notes(), []byte(","))); got != "pos-100" {
		t.Fatalf("reopened Notes = %q, want %q", got, "pos-100")
	}

	if err := b.ClearKeepNote(); err != nil {
		t.Fatal(err)
	}
	resetInfo, err := os.Stat(b.path)
	if err != nil {
		t.Fatal(err)
	}
	if resetInfo.Size() != headerSize {
		t.Fatalf("after ClearKeepNote size = %d, want %d", resetInfo.Size(), headerSize)
	}
	b = reopen(t, b)
	if notes := b.Notes(); len(notes) != 0 {
		t.Fatalf("reopened after ClearKeepNote got notes %q, want none", notes)
	}
}

func TestDiskBuffer_KeepNoteSmallWriteAndPartialAck(t *testing.T) {
	// Small single entry shorter than its note: final Ack must still persist ack and keep note.
	b := open(t, Config{Dir: t.TempDir()})
	note := []byte(strings.Repeat("n", 200))
	if err := b.Write([][]byte{[]byte("tiny")}, note); err != nil {
		t.Fatal(err)
	}
	b.Release()
	b.KeepNote(note)
	batch, err := b.Next(10, 1024)
	if err != nil {
		t.Fatal(err)
	}
	if err := b.Ack(batch); err != nil {
		t.Fatal(err)
	}
	b = reopen(t, b)
	if b.Len() != 0 {
		t.Fatalf("small write reopened Len = %d, want 0", b.Len())
	}
	if got := string(bytes.Join(b.Notes(), []byte(","))); got != string(note) {
		t.Fatalf("small write reopened Notes len = %d, want %d", len(got), len(note))
	}

	// Two separate writes with distinct notes: partial ack of write 1 must keep both notes on reopen.
	b2 := open(t, Config{Dir: t.TempDir()})
	if err := b2.Write([][]byte{[]byte("entry-a")}, []byte("note-a")); err != nil {
		t.Fatal(err)
	}
	if err := b2.Write([][]byte{[]byte("entry-b")}, []byte("note-b")); err != nil {
		t.Fatal(err)
	}
	b2.Release()
	b2.KeepNote([]byte("note-a+b"))
	batch1, err := b2.Next(1, 1024)
	if err != nil {
		t.Fatal(err)
	}
	if err := b2.Ack(batch1); err != nil {
		t.Fatal(err)
	}
	b2 = reopen(t, b2)
	if got := string(bytes.Join(b2.Notes(), []byte(","))); got != "note-a,note-b" {
		t.Fatalf("partial ack reopened Notes = %q, want %q", got, "note-a,note-b")
	}

	// Small first write followed by a large second write: acknowledging both must shrink the file and leave zero entries.
	b3 := open(t, Config{Dir: t.TempDir()})
	if err := b3.Write([][]byte{[]byte("tiny")}, note); err != nil {
		t.Fatal(err)
	}
	big := make([][]byte, 20)
	for i := range big {
		big[i] = []byte(strings.Repeat("y", 2048))
	}
	if err := b3.Write(big, []byte("note-big")); err != nil {
		t.Fatal(err)
	}
	b3.Release()
	beforeInfo, err := os.Stat(b3.path)
	if err != nil {
		t.Fatal(err)
	}
	b3.KeepNote(note)
	batch3, err := b3.Next(100, 1024*1024)
	if err != nil {
		t.Fatal(err)
	}
	if err := b3.Ack(batch3); err != nil {
		t.Fatal(err)
	}
	afterInfo, err := os.Stat(b3.path)
	if err != nil {
		t.Fatal(err)
	}
	if afterInfo.Size() >= beforeInfo.Size()/2 {
		t.Fatalf("multi-write buffer did not shrink: before=%d after=%d", beforeInfo.Size(), afterInfo.Size())
	}
	b3 = reopen(t, b3)
	if b3.Len() != 0 {
		t.Fatalf("multi-write reopened Len = %d, want 0", b3.Len())
	}
	if got := string(bytes.Join(b3.Notes(), []byte(","))); got != string(note) {
		t.Fatalf("multi-write reopened Notes len = %d, want %d", len(got), len(note))
	}
}

func TestDiskBuffer_FailedCompactBoundsPhysicalFile(t *testing.T) {
	const maxSize = 8 * 1024 * 1024
	b := open(t, Config{Dir: t.TempDir(), MaxSize: maxSize})
	payload := []byte(strings.Repeat("a", 1024*1024))
	for range 5 {
		if err := b.Write([][]byte{payload}, nil); err != nil {
			t.Fatal(err)
		}
	}
	b.Release()
	if err := os.Mkdir(b.path+".tmp", 0700); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Remove(b.path + ".tmp") })

	hitFull := false
	for range 60 {
		err := b.Write([][]byte{payload}, nil)
		if errors.Is(err, ErrBufferFull) {
			hitFull = true
			break
		}
		if err != nil {
			t.Fatalf("unexpected Write error: %v", err)
		}
		b.Release()
		batch, err := b.Next(1, 2*1024*1024)
		if err != nil {
			t.Fatal(err)
		}
		_ = b.Ack(batch)
	}
	if !hitFull {
		info, _ := os.Stat(b.path)
		t.Fatalf("Write never returned ErrBufferFull while compaction failed (physical size=%d, logical=%d)", info.Size(), b.Size())
	}
	info, err := os.Stat(b.path)
	if err != nil {
		t.Fatal(err)
	}
	if limit := int64(2*maxSize + 2*compactMin); info.Size() > limit {
		t.Fatalf("physical size %d exceeded limit %d", info.Size(), limit)
	}
}

// failGrowth makes shrinking fail as on a full disk when it writes past size.
func failGrowth(b *DiskBuffer, size int64) {
	b.failShrinkWrite = func(off int64, data []byte) error {
		if off+int64(len(data)) > size {
			return syscall.ENOSPC
		}
		return nil
	}
}

func TestDiskBuffer_ShrinkToNoteCrashAtEveryStep(t *testing.T) {
	type diskOp struct {
		truncate bool
		off      int64
		data     []byte
		size     int64
	}

	note1 := []byte("pos-a:" + strings.Repeat("a", 120))
	note2 := []byte("pos-b:" + strings.Repeat("b", 120))
	combined := append(append([]byte(nil), note1...), append([]byte("|"), note2...)...)
	bigEntries := func(n int) [][]byte {
		entries := make([][]byte, n)
		for i := range entries {
			entries[i] = []byte(strings.Repeat("y", 2048))
		}
		return entries
	}

	cases := []struct {
		name       string
		setup      func(t *testing.T, b *DiskBuffer)
		keepNotes  [][]byte
		partialAck bool
		diskFull   bool // the file cannot grow
		wantTokens []string
	}{
		{
			name: "non_overlapping",
			setup: func(t *testing.T, b *DiskBuffer) {
				if err := b.Write(bigEntries(10), note1); err != nil {
					t.Fatal(err)
				}
			},
			keepNotes:  [][]byte{note1},
			wantTokens: []string{string(note1)},
		},
		{
			name: "overlapping_after_partial_ack",
			setup: func(t *testing.T, b *DiskBuffer) {
				if err := b.Write([][]byte{[]byte("tiny")}, note1); err != nil {
					t.Fatal(err)
				}
				if err := b.Write(bigEntries(20), note2); err != nil {
					t.Fatal(err)
				}
			},
			keepNotes:  [][]byte{combined},
			partialAck: true,
			wantTokens: []string{string(note1), string(note2)},
		},
		{
			name: "overlapping_single_ack",
			setup: func(t *testing.T, b *DiskBuffer) {
				if err := b.Write([][]byte{[]byte("tiny")}, note1); err != nil {
					t.Fatal(err)
				}
				if err := b.Write(bigEntries(20), note2); err != nil {
					t.Fatal(err)
				}
			},
			keepNotes:  [][]byte{combined},
			wantTokens: []string{string(note1), string(note2)},
		},
		{
			name: "small_file_larger_kept_note",
			setup: func(t *testing.T, b *DiskBuffer) {
				if err := b.Write([][]byte{[]byte("x")}, note1); err != nil {
					t.Fatal(err)
				}
			},
			keepNotes:  [][]byte{combined},
			wantTokens: []string{string(note1)},
		},
		{
			name: "file_end_inside_kept_end_plus_4",
			setup: func(t *testing.T, b *DiskBuffer) {
				// fileEnd = headerSize + (8 + 2) + (8 + len(note1)) = keptEnd + 2 (between keptEnd and keptEnd+4).
				if err := b.Write([][]byte{[]byte("ab")}, note1); err != nil {
					t.Fatal(err)
				}
			},
			keepNotes:  [][]byte{append(append([]byte(nil), note1...), []byte("01234567")...)},
			wantTokens: []string{string(note1)},
		},
		{
			name: "multi_note_overlapping",
			setup: func(t *testing.T, b *DiskBuffer) {
				if err := b.Write([][]byte{[]byte("tiny")}, note1); err != nil {
					t.Fatal(err)
				}
				if err := b.Write(bigEntries(20), note2); err != nil {
					t.Fatal(err)
				}
			},
			keepNotes:  [][]byte{note1, note2},
			partialAck: true,
			wantTokens: []string{string(note1), string(note2)},
		},
		{
			name: "trailing_noteless_space_reused_in_place",
			setup: func(t *testing.T, b *DiskBuffer) {
				if err := b.Write([][]byte{[]byte("tiny")}, note1); err != nil {
					t.Fatal(err)
				}
				if err := b.Write(bigEntries(10), nil); err != nil {
					t.Fatal(err)
				}
			},
			keepNotes:  [][]byte{combined},
			wantTokens: []string{string(note1)},
		},
		{
			name: "disk_full_one_large_entry",
			setup: func(t *testing.T, b *DiskBuffer) {
				if err := b.Write([][]byte{[]byte("tiny")}, note1); err != nil {
					t.Fatal(err)
				}
				if err := b.Write(bigEntries(1), note2); err != nil {
					t.Fatal(err)
				}
			},
			keepNotes:  [][]byte{combined},
			diskFull:   true,
			wantTokens: []string{string(note1), string(note2)},
		},
		{
			name: "disk_full_after_partial_ack",
			setup: func(t *testing.T, b *DiskBuffer) {
				if err := b.Write([][]byte{[]byte("tiny")}, note1); err != nil {
					t.Fatal(err)
				}
				if err := b.Write(bigEntries(3), note2); err != nil {
					t.Fatal(err)
				}
			},
			keepNotes:  [][]byte{note1, note2},
			partialAck: true,
			diskFull:   true,
			wantTokens: []string{string(note1), string(note2)},
		},
		{
			name: "disk_full_many_small_writes",
			setup: func(t *testing.T, b *DiskBuffer) {
				if err := b.Write([][]byte{[]byte("tiny")}, note1); err != nil {
					t.Fatal(err)
				}
				for range 12 {
					if err := b.Write([][]byte{[]byte(strings.Repeat("s", 40)), []byte("t")}, note2); err != nil {
						t.Fatal(err)
					}
				}
			},
			keepNotes:  [][]byte{combined},
			diskFull:   true,
			wantTokens: []string{string(note1), string(note2)},
		},
	}

	// The large entry starts anywhere around the end of the kept note.
	for extra := 2; extra <= 22; extra++ {
		small := []byte("B!")
		tc := cases[0]
		tc.name = fmt.Sprintf("disk_full_kept_note_%d_longer", extra)
		tc.setup = func(t *testing.T, b *DiskBuffer) {
			if err := b.Write([][]byte{[]byte("tiny")}, note1); err != nil {
				t.Fatal(err)
			}
			if err := b.Write(bigEntries(1), small); err != nil {
				t.Fatal(err)
			}
		}
		tc.keepNotes = [][]byte{append(append(append([]byte(nil), note1...), small...), make([]byte, extra-2)...)}
		tc.diskFull = true
		tc.wantTokens = []string{string(note1), string(small)}
		cases = append(cases, tc)
	}

	assertRecovers := func(t *testing.T, label string, raw []byte, wantTokens []string) {
		t.Helper()
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "buffer.dat"), raw, 0600); err != nil {
			t.Fatal(err)
		}
		reopened, err := NewDiskBuffer(Config{Dir: dir})
		if err != nil {
			t.Fatalf("%s: NewDiskBuffer failed: %v", label, err)
		}
		defer reopened.Close()
		joined := string(bytes.Join(reopened.Notes(), []byte("\n")))
		for _, tok := range wantTokens {
			if !strings.Contains(joined, tok) {
				t.Fatalf("%s: reopened notes missing %q (got len=%d, damaged=%d, entries=%d)", label, tok[:min(len(tok), 24)], len(joined), reopened.Damaged(), reopened.Len())
			}
		}
	}

	applyWrite := func(base []byte, off int64, data []byte) []byte {
		end := int(off) + len(data)
		out := make([]byte, max(len(base), end))
		copy(out, base)
		copy(out[off:], data)
		return out
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			b := open(t, Config{Dir: t.TempDir()})
			tc.setup(t, b)
			b.Release()
			if err := b.KeepNotes(tc.keepNotes); err != nil {
				t.Fatal(err)
			}
			if tc.partialAck {
				batch1, err := b.Next(1, 1024)
				if err != nil {
					t.Fatal(err)
				}
				if err := b.Ack(batch1); err != nil {
					t.Fatal(err)
				}
				if err := b.Sync(); err != nil {
					t.Fatal(err)
				}
			}

			preShrink, err := os.ReadFile(b.path)
			if err != nil {
				t.Fatal(err)
			}

			if tc.diskFull {
				failGrowth(b, int64(len(preShrink)))
			}
			var ops []diskOp
			b.onShrinkWrite = func(off int64, data []byte) {
				ops = append(ops, diskOp{off: off, data: append([]byte(nil), data...)})
			}
			b.onShrinkTruncate = func(size int64) {
				ops = append(ops, diskOp{truncate: true, size: size})
			}

			for b.Len() > 0 {
				before := b.Len()
				batch, err := b.Next(100, 1024*1024)
				if err != nil {
					t.Fatal(err)
				}
				if err := b.Ack(batch); err != nil {
					t.Fatal(err)
				}
				if b.Len() >= before {
					t.Fatalf("buffer did not drain: Len stayed at %d", b.Len())
				}
			}
			if len(ops) == 0 {
				t.Fatalf("expected shrinkToNote to perform disk operations")
			}

			if tc.name == "trailing_noteless_space_reused_in_place" {
				for i, op := range ops {
					if !op.truncate && op.off+int64(len(op.data)) > int64(len(preShrink)) {
						t.Fatalf("step %d extended file past %d (off=%d len=%d)", i, len(preShrink), op.off, len(op.data))
					}
				}
			}

			// Replay each recorded write (complete and torn prefixes) and truncate.
			state := append([]byte(nil), preShrink...)
			assertRecovers(t, "before_shrink", state, tc.wantTokens)
			for i, op := range ops {
				if op.truncate {
					if int(op.size) < len(state) {
						state = append([]byte(nil), state[:op.size]...)
					}
					assertRecovers(t, fmt.Sprintf("step_%d_truncate_%d", i, op.size), state, tc.wantTokens)
					continue
				}
				seenLens := make(map[int]bool)
				for _, tornLen := range []int{1, 4, 8, 12, 16, len(op.data) / 4, len(op.data) / 2, len(op.data) - 1} {
					if tornLen <= 0 || tornLen >= len(op.data) || seenLens[tornLen] {
						continue
					}
					seenLens[tornLen] = true
					torn := applyWrite(state, op.off, op.data[:tornLen])
					assertRecovers(t, fmt.Sprintf("step_%d_torn_%d_of_%d_at_%d", i, tornLen, len(op.data), op.off), torn, tc.wantTokens)
				}
				state = applyWrite(state, op.off, op.data)
				assertRecovers(t, fmt.Sprintf("step_%d_write_%d_at_%d", i, len(op.data), op.off), state, tc.wantTokens)
			}

			// Verify final shrunk buffer contains exact kept notes and zero entries.
			finalBuf := reopen(t, b)
			if finalBuf.Len() != 0 {
				t.Fatalf("final reopened Len = %d, want 0", finalBuf.Len())
			}
			gotNotes := finalBuf.Notes()
			if len(gotNotes) != len(tc.keepNotes) {
				t.Fatalf("final reopened notes count = %d, want %d", len(gotNotes), len(tc.keepNotes))
			}
			for i := range tc.keepNotes {
				if !bytes.Equal(gotNotes[i], tc.keepNotes[i]) {
					t.Fatalf("final reopened note[%d] mismatch", i)
				}
			}
		})
	}
}

func TestDiskBuffer_KeepNotesFinishesShrinkAfterBackupHeaderCrash(t *testing.T) {
	b := open(t, Config{Dir: t.TempDir()})
	note1 := []byte(strings.Repeat("a", 120))
	note2 := []byte(strings.Repeat("b", 120))
	if err := b.Write([][]byte{[]byte("tiny")}, note1); err != nil {
		t.Fatal(err)
	}
	big := make([][]byte, 20)
	for i := range big {
		big[i] = []byte(strings.Repeat("y", 2048))
	}
	if err := b.Write(big, note2); err != nil {
		t.Fatal(err)
	}
	b.Release()
	combined := append(append([]byte(nil), note1...), note2...)
	if err := b.KeepNotes([][]byte{combined}); err != nil {
		t.Fatal(err)
	}

	preShrink, err := os.ReadFile(b.path)
	if err != nil {
		t.Fatal(err)
	}
	type diskOp struct {
		off  int64
		data []byte
	}
	var writes []diskOp
	b.onShrinkWrite = func(off int64, data []byte) {
		writes = append(writes, diskOp{off: off, data: append([]byte(nil), data...)})
	}
	batch, err := b.Next(100, 1024*1024)
	if err != nil {
		t.Fatal(err)
	}
	if err := b.Ack(batch); err != nil {
		t.Fatal(err)
	}
	if len(writes) < 3 {
		t.Fatalf("expected backup stage writes, got %d", len(writes))
	}

	// Reconstruct state right after writing backup note and switching header to backupOff.
	crashed := append([]byte(nil), preShrink...)
	for _, w := range writes[:3] {
		end := int(w.off) + len(w.data)
		if end > len(crashed) {
			grown := make([]byte, end)
			copy(grown, crashed)
			crashed = grown
		}
		copy(crashed[w.off:], w.data)
	}

	crashDir := t.TempDir()
	crashPath := filepath.Join(crashDir, "buffer.dat")
	if err := os.WriteFile(crashPath, crashed, 0600); err != nil {
		t.Fatal(err)
	}
	recovered := open(t, Config{Dir: crashDir})
	if recovered.Len() != 0 {
		t.Fatalf("recovered Len = %d, want 0", recovered.Len())
	}
	notes := recovered.Notes()
	if len(notes) != 1 || !bytes.Equal(notes[0], combined) {
		t.Fatalf("recovered Notes mismatch: got %d notes", len(notes))
	}
	// Calling KeepNotes + Shrink on the already-drained buffer finishes shrinking it.
	if err := recovered.KeepNotes(notes); err != nil {
		t.Fatal(err)
	}
	if err := recovered.Shrink(); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(crashPath)
	if err != nil {
		t.Fatal(err)
	}
	wantSize := int64(headerSize + recordHeaderSize + len(combined))
	if info.Size() != wantSize {
		t.Fatalf("after recovery Shrink size = %d, want %d", info.Size(), wantSize)
	}
	again := reopen(t, recovered)
	againNotes := again.Notes()
	if len(againNotes) != 1 || !bytes.Equal(againNotes[0], combined) {
		t.Fatalf("reopened after recovery shrink lost notes")
	}

	// Reopened already-shrunk buffer with matching notes must do zero disk writes on Shrink.
	writeCount := 0
	again.onShrinkWrite = func(int64, []byte) { writeCount++ }
	if err := again.KeepNotes(againNotes); err != nil {
		t.Fatal(err)
	}
	if err := again.Shrink(); err != nil {
		t.Fatal(err)
	}
	if writeCount != 0 {
		t.Fatalf("Shrink on already-shrunk buffer performed %d writes, want 0", writeCount)
	}
}

func TestDiskBuffer_NeedNotesAvoidsBackupGrowth(t *testing.T) {
	b := open(t, Config{Dir: t.TempDir()})
	note1 := []byte(strings.Repeat("a", 120))
	note2 := []byte(strings.Repeat("b", 120))
	if err := b.Write([][]byte{[]byte("tiny")}, note1); err != nil {
		t.Fatal(err)
	}
	big := make([][]byte, 10)
	for i := range big {
		big[i] = []byte(strings.Repeat("y", 2048))
	}
	if err := b.Write(big, note2); err != nil {
		t.Fatal(err)
	}
	b = reopen(t, b)
	notes := b.Notes()
	if len(notes) != 2 {
		t.Fatalf("Notes() = %d, want 2", len(notes))
	}
	b.NeedNotes([]bool{false, true})
	if err := b.KeepNotes([][]byte{note2}); err != nil {
		t.Fatal(err)
	}
	preInfo, err := os.Stat(b.path)
	if err != nil {
		t.Fatal(err)
	}
	b.onShrinkWrite = func(off int64, data []byte) {
		if off+int64(len(data)) > preInfo.Size() {
			t.Errorf("shrink extended file past %d (off=%d len=%d)", preInfo.Size(), off, len(data))
		}
	}
	batch, err := b.Next(100, 1024*1024)
	if err != nil {
		t.Fatal(err)
	}
	if err := b.Ack(batch); err != nil {
		t.Fatal(err)
	}
	reopened := reopen(t, b)
	if got := reopened.Notes(); len(got) != 1 || !bytes.Equal(got[0], note2) {
		t.Fatalf("reopened Notes mismatch after NeedNotes shrink")
	}
}

func TestDiskBuffer_KeepNotesRejectsAndPreservesOnOversizedNote(t *testing.T) {
	b := open(t, Config{Dir: t.TempDir(), MaxSize: 128 * 1024 * 1024})
	big := make([][]byte, 70)
	for i := range big {
		big[i] = bytes.Repeat([]byte("x"), 1024*1024)
	}
	if err := b.Write(big[:35], []byte("note-1")); err != nil {
		t.Fatal(err)
	}
	if err := b.Write(big[35:], []byte("note-2")); err != nil {
		t.Fatal(err)
	}
	b.Release()

	oversized := bytes.Repeat([]byte("n"), maxRecordSize+1)
	if err := b.KeepNotes([][]byte{oversized}); err == nil {
		t.Fatalf("KeepNotes accepted oversized note of %d bytes, want error", len(oversized))
	}

	// Even if KeepNote receives an oversized note, shrinkToNote must reject it
	// without overwriting or losing the original valid notes on disk.
	b.KeepNote(oversized)
	var ackErr error
	for b.Len() > 0 {
		before := b.Len()
		batch, err := b.Next(100, 128*1024*1024)
		if err != nil {
			t.Fatal(err)
		}
		ackErr = b.Ack(batch)
		if b.Len() >= before {
			t.Fatalf("buffer did not drain: Len stayed at %d", b.Len())
		}
	}
	if ackErr == nil {
		t.Fatalf("Ack succeeded with oversized KeepNote, want error")
	}

	reopened := reopen(t, b)
	got := string(bytes.Join(reopened.Notes(), []byte(",")))
	if got != "note-1,note-2" {
		t.Fatalf("reopened Notes = %q, want %q", got, "note-1,note-2")
	}
}

// drained returns a buffer with a small first write and then the given ones, all
// acknowledged, that is to shrink to kept without growing.
func drained(t *testing.T, kept []byte, needed []bool, writes func(b *DiskBuffer)) *DiskBuffer {
	t.Helper()
	b := open(t, Config{Dir: t.TempDir()})
	if err := b.Write([][]byte{[]byte("tiny")}, []byte("first")); err != nil {
		t.Fatal(err)
	}
	writes(b)
	b = reopen(t, b)
	b.Notes()
	b.NeedNotes(needed)
	batch, err := b.Next(1000, 1024*1024)
	if err != nil {
		t.Fatal(err)
	}
	b.KeepNote([]byte("not yet"))
	b.count++ // leaves the shrinking to the test
	if err := b.Ack(batch); err != nil {
		t.Fatal(err)
	}
	b.count--
	b.KeepNote(kept)
	failGrowth(b, b.end-b.base)
	return b
}

func expectOnlyNote(t *testing.T, b *DiskBuffer, note []byte) {
	t.Helper()
	b = reopen(t, b)
	defer b.Close()
	if got := b.Notes(); len(got) != 1 || !bytes.Equal(got[0], note) || b.Len() != 0 {
		t.Fatalf("got notes %q and %d entries, want only %q", got, b.Len(), note)
	}
	if info, err := os.Stat(b.path); err != nil || info.Size() != headerSize+recordHeaderSize+int64(len(note)) {
		t.Fatalf("file is %d bytes, %v", info.Size(), err)
	}
}

func expectBothNotes(t *testing.T, b *DiskBuffer, when string) {
	t.Helper()
	notes := string(bytes.Join(b.Notes(), []byte("|")))
	if !strings.Contains(notes, "first") || !strings.Contains(notes, "later") {
		t.Fatalf("%s: got notes %q, want first and later", when, notes)
	}
}

func TestDiskBuffer_FullDiskShrinkGoesOnAfterCrash(t *testing.T) {
	kept := []byte("first|later|" + strings.Repeat("k", 200))
	b := drained(t, kept, nil, func(b *DiskBuffer) {
		for range 12 {
			if err := b.Write([][]byte{[]byte(strings.Repeat("s", 40))}, []byte("later")); err != nil {
				t.Fatal(err)
			}
		}
	})
	var states [][]byte
	snapshot := func() {
		raw, err := os.ReadFile(b.path)
		if err != nil {
			t.Fatal(err)
		}
		states = append(states, raw)
	}
	b.onShrinkWrite = func(int64, []byte) { snapshot() }
	b.onShrinkTruncate = func(int64) { snapshot() }
	if err := b.Shrink(); err != nil {
		t.Fatal(err)
	}
	expectOnlyNote(t, b, kept)

	for i, raw := range states {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "buffer.dat"), raw, 0600); err != nil {
			t.Fatal(err)
		}
		b := open(t, Config{Dir: dir})
		expectBothNotes(t, b, fmt.Sprintf("step %d", i))
		b.KeepNote(kept)
		failGrowth(b, int64(len(raw)))
		for b.Len() > 0 {
			before := b.Len()
			batch, err := b.Next(3, 1024)
			if err != nil {
				t.Fatal(err)
			}
			if err := b.Ack(batch); err != nil {
				t.Fatalf("step %d: %v", i, err)
			}
			if b.Len() >= before {
				t.Fatalf("step %d: buffer did not drain: Len stayed at %d", i, b.Len())
			}
		}
		if err := b.Shrink(); err != nil {
			t.Fatalf("step %d: %v", i, err)
		}
		expectOnlyNote(t, b, kept)
	}
}

func TestDiskBuffer_FullDiskShrinkGoesOnAfterError(t *testing.T) {
	kept := []byte("first|" + strings.Repeat("k", 200))
	for failAt := 0; ; failAt++ {
		if failAt > 50 {
			t.Fatal("shrinking never succeeds")
		}
		b := drained(t, kept, nil, func(b *DiskBuffer) {
			if err := b.Write([][]byte{[]byte(strings.Repeat("s", 1000))}, []byte("later")); err != nil {
				t.Fatal(err)
			}
		})
		noGrowth := b.failShrinkWrite
		n := 0
		b.failShrinkWrite = func(off int64, data []byte) error {
			if err := noGrowth(off, data); err != nil {
				return err
			}
			n++
			if n > failAt {
				return syscall.EIO
			}
			return nil
		}
		err := b.Shrink()
		if err == nil {
			if failAt < 4 {
				t.Fatalf("shrinking took only %d writes", failAt)
			}
			b.Close()
			return
		}

		// An entry written now must be there after a restart, whatever the header leads to.
		pending := b.staged != nil
		b.failShrinkWrite = noGrowth
		if err := b.Write([][]byte{[]byte("new")}, []byte("newest")); err != nil {
			t.Fatal(err)
		}
		b = reopen(t, b)
		notes := string(bytes.Join(b.Notes(), []byte(",")))
		if !strings.Contains(notes, "first") || !strings.HasSuffix(notes, "newest") {
			t.Fatalf("failed at write %d: got notes %q", failAt, notes)
		}
		var last []byte
		for batch, err := b.Next(1, 1024); batch.Size > 0; batch, err = b.Next(1, 1024) {
			if err != nil {
				t.Fatal(err)
			}
			last = batch.Entries[0]
		}
		if string(last) != "new" {
			t.Fatalf("failed at write %d (pending %v): last entry is %q", failAt, pending, last)
		}
		b.Close()
	}
}

func TestDiskBuffer_FullDiskShrinkUsesRepeatedNotes(t *testing.T) {
	kept := []byte("first|" + strings.Repeat("k", 300))
	writes := func(b *DiskBuffer) {
		for range 4 {
			if err := b.Write([][]byte{[]byte("s")}, []byte(strings.Repeat("n", 250))); err != nil {
				t.Fatal(err)
			}
		}
	}
	b := drained(t, kept, []bool{true, false, false, false, true}, writes)
	if err := b.Shrink(); err != nil {
		t.Fatal(err)
	}
	expectOnlyNote(t, b, kept)

	// Without room for a copy everything stays as it was.
	b = drained(t, kept, nil, writes)
	if err := b.Shrink(); !errors.Is(err, syscall.ENOSPC) {
		t.Fatalf("shrinking without room for a copy: %v", err)
	}
	b = reopen(t, b)
	if got := b.Notes(); len(got) != 5 || string(got[0]) != "first" {
		t.Fatalf("got notes %q, want all 5", got)
	}
}

func TestDiskBuffer_FullDiskShrinkTakesNewerNoteAfterError(t *testing.T) {
	b := drained(t, []byte("first|"+strings.Repeat("k", 200)), nil, func(b *DiskBuffer) {
		if err := b.Write([][]byte{[]byte(strings.Repeat("s", 1000))}, []byte("later")); err != nil {
			t.Fatal(err)
		}
	})
	noGrowth := b.failShrinkWrite
	b.failShrinkWrite = func(off int64, data []byte) error {
		if b.staged != nil {
			return syscall.EIO
		}
		return noGrowth(off, data)
	}
	if err := b.Shrink(); !errors.Is(err, syscall.EIO) {
		t.Fatalf("Shrink: %v, want EIO", err)
	}
	b.failShrinkWrite = noGrowth
	newer := []byte("first|" + strings.Repeat("K", 200))
	b.KeepNote(newer)
	if err := b.Shrink(); err != nil {
		t.Fatal(err)
	}
	expectOnlyNote(t, b, newer)
}

func TestDiskBuffer_DamagedEntryBeforeStagedNoteCountsOnce(t *testing.T) {
	b := open(t, Config{Dir: t.TempDir()})
	if err := b.Write([][]byte{[]byte("damaged")}, []byte("repeated")); err != nil {
		t.Fatal(err)
	}
	noteOff := b.end - recordHeaderSize - int64(len("repeated"))
	if err := b.Write([][]byte{[]byte("whole")}, []byte("last")); err != nil {
		t.Fatal(err)
	}
	for off, c := range map[int64]byte{headerSize + recordHeaderSize: 'X', noteOff: (noteFlag | stagedFlag) >> 24} {
		if _, err := b.file.WriteAt([]byte{c}, off); err != nil {
			t.Fatal(err)
		}
	}
	b = reopen(t, b)
	batch, err := b.Next(10, 1024)
	if err != nil {
		t.Fatal(err)
	}
	if len(batch.Entries) != 1 || b.Len() != 1 || b.Damaged() != 1 {
		t.Fatalf("read %d entries, %d waiting, %d damaged, want 1 of each", len(batch.Entries), b.Len(), b.Damaged())
	}
}

func TestDiskBuffer_RetriedBackupLeadsHeaderBackFirst(t *testing.T) {
	kept := []byte("first|" + strings.Repeat("k", 200))
	b := drained(t, kept, nil, func(b *DiskBuffer) {
		if err := b.Write([][]byte{[]byte(strings.Repeat("s", 1000))}, []byte("later")); err != nil {
			t.Fatal(err)
		}
	})
	past := header(b.end - b.base) // as left by a sync that failed
	if _, err := b.file.WriteAt(past, 0); err != nil {
		t.Fatal(err)
	}
	noGrowth := b.failShrinkWrite
	b.failShrinkWrite = func(off int64, data []byte) error {
		if off > 0 && b.diskMatches(0, past) {
			t.Errorf("wrote at %d while the header led to the earlier backup", off)
		}
		return noGrowth(off, data)
	}
	if err := b.Shrink(); err != nil {
		t.Fatal(err)
	}
	expectOnlyNote(t, b, kept)
}

func TestDiskBuffer_FullDiskShrinkRetryKeepsNotesReachable(t *testing.T) {
	kept := []byte("first|later|" + strings.Repeat("k", 200))
	for failAt := 0; ; failAt++ {
		if failAt > 50 {
			t.Fatal("shrinking never succeeds")
		}
		b := drained(t, kept, nil, func(b *DiskBuffer) {
			if err := b.Write([][]byte{[]byte(strings.Repeat("s", 1000))}, []byte("later")); err != nil {
				t.Fatal(err)
			}
		})
		noGrowth := b.failShrinkWrite
		n := 0
		b.failShrinkWrite = func(off int64, data []byte) error {
			if err := noGrowth(off, data); err != nil {
				return err
			}
			n++
			if n > failAt {
				return syscall.EIO
			}
			return nil
		}
		if err := b.Shrink(); err == nil {
			b.Close()
			return
		}

		b.failShrinkWrite = noGrowth
		var states [][]byte
		snapshot := func() {
			raw, err := os.ReadFile(b.path)
			if err != nil {
				t.Fatal(err)
			}
			states = append(states, raw)
		}
		b.onShrinkWrite = func(int64, []byte) { snapshot() }
		b.onShrinkTruncate = func(int64) { snapshot() }
		if err := b.Shrink(); err != nil {
			t.Fatalf("failed at write %d: retry: %v", failAt, err)
		}
		expectOnlyNote(t, b, kept)
		for i, raw := range states {
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "buffer.dat"), raw, 0600); err != nil {
				t.Fatal(err)
			}
			crashed := open(t, Config{Dir: dir})
			expectBothNotes(t, crashed, fmt.Sprintf("failed at write %d, step %d of the retry", failAt, i))
			crashed.Close()
		}
	}
}

func TestDiskBuffer_DamagedStagedNoteDoesNotStopOpening(t *testing.T) {
	b := drained(t, []byte("first|"+strings.Repeat("k", 200)), nil, func(b *DiskBuffer) {
		if err := b.Write([][]byte{[]byte(strings.Repeat("s", 1000))}, []byte("later")); err != nil {
			t.Fatal(err)
		}
	})
	var raw []byte
	b.onShrinkWrite = func(off int64, _ []byte) {
		if b.staged != nil && off == 0 && raw == nil {
			var err error
			if raw, err = os.ReadFile(b.path); err != nil {
				t.Fatal(err)
			}
			raw[b.stagedOff+recordHeaderSize+20] ^= 1
		}
	}
	if err := b.Shrink(); err != nil {
		t.Fatal(err)
	}
	b.Close()

	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "buffer.dat"), raw, 0600); err != nil {
		t.Fatal(err)
	}
	b = open(t, Config{Dir: dir})
	if b.Damaged() == 0 {
		t.Error("the damage was not counted")
	}
	// The originals are still there, before the start was rewritten.
	expectBothNotes(t, b, "damaged copy")
	write(t, b, 1, 3)
}

// failSyncAt fails the nth sync from now, once.
func failSyncAt(b *DiskBuffer, n int) (failed *bool) {
	failed = new(bool)
	syncs := 0
	b.failSync = func() error {
		if syncs++; syncs == n {
			*failed = true
			return syscall.EIO
		}
		return nil
	}
	return failed
}

// expectWritten writes one more entry and finds it after a reopen, with a note that
// holds want, the old one or the one kept instead.
func expectWritten(t *testing.T, b *DiskBuffer, want, when string) {
	t.Helper()
	if err := b.Write([][]byte{[]byte("new")}, []byte("newer")); err != nil {
		t.Fatalf("%s: Write: %v", when, err)
	}
	b = reopen(t, b)
	defer b.Close()
	batch, err := b.Next(1000, 1<<20)
	if err != nil {
		t.Fatalf("%s: Next: %v", when, err)
	}
	notes := bytes.Join(b.Notes(), []byte("|"))
	if len(batch.Entries) == 0 || string(batch.Entries[len(batch.Entries)-1]) != "new" || b.Damaged() != 0 {
		t.Fatalf("%s: got entries %q and %d damaged, want the new one last", when, batch.Entries, b.Damaged())
	}
	if !bytes.Contains(notes, []byte(want)) || !bytes.HasSuffix(notes, []byte("newer")) {
		t.Fatalf("%s: got notes %q, want %q and then the new one", when, notes, want)
	}
}

// shrinkLayouts are drained buffers that shrink in different ways.
var shrinkLayouts = []struct {
	name   string
	needed []bool
	note   string // a part of the notes that must stay
	writes func(t *testing.T, b *DiskBuffer)
}{
	{"backup past the end", nil, "first", func(*testing.T, *DiskBuffer) {}},
	{"backup in trailing space", nil, "first", func(t *testing.T, b *DiskBuffer) {
		for range 30 {
			if err := b.Write([][]byte{[]byte(strings.Repeat("s", 40))}, nil); err != nil {
				t.Fatal(err)
			}
		}
	}},
	{"note far from the start", []bool{false, true}, "later", func(t *testing.T, b *DiskBuffer) {
		if err := b.Write([][]byte{[]byte(strings.Repeat("s", 600))}, []byte("later")); err != nil {
			t.Fatal(err)
		}
	}},
}

func TestDiskBuffer_WriteAfterFailedShrinkSync(t *testing.T) {
	kept := []byte("first|later|" + strings.Repeat("k", 200))
	for _, layout := range shrinkLayouts {
		t.Run(layout.name, func(t *testing.T) {
			for n := 1; ; n++ {
				b := drained(t, kept, layout.needed, func(b *DiskBuffer) { layout.writes(t, b) })
				b.failShrinkWrite = nil
				failed := failSyncAt(b, n)
				err := b.Shrink()
				if !*failed {
					if n == 1 || err != nil {
						t.Fatalf("shrinking synced %d times, err %v", n-1, err)
					}
					return
				}
				if err == nil {
					t.Fatalf("sync %d: Shrink hid the error", n)
				}
				expectWritten(t, b, layout.note, fmt.Sprintf("sync %d", n))
			}
		})
	}
}

func TestDiskBuffer_WriteReturnsErrorUntilShrinkIsFinished(t *testing.T) {
	kept := []byte("first|" + strings.Repeat("k", 200))
	b := drained(t, kept, nil, func(*DiskBuffer) {})
	b.failShrinkWrite = nil
	failSyncAt(b, 3)
	if err := b.Shrink(); err == nil {
		t.Fatal("Shrink hid the error")
	}
	b.failSync = func() error { return syscall.EIO }
	if err := b.Write([][]byte{[]byte("new")}, nil); !errors.Is(err, syscall.EIO) || b.Len() != 0 {
		t.Fatalf("Write returned %v with %d entries, want EIO and none", err, b.Len())
	}
	b.failSync = nil
	expectWritten(t, b, "first", "after the error is gone")
}

func TestDiskBuffer_WriteAfterFailedResetTruncate(t *testing.T) {
	kept := []byte("first|" + strings.Repeat("k", 200))
	b := drained(t, kept, nil, func(*DiskBuffer) {})
	// Leaves the backup after a gap of zero bytes, and the start of the file as it was.
	b.failShrinkWrite = func(off int64, _ []byte) error {
		if off == headerSize {
			return syscall.EIO
		}
		return nil
	}
	if err := b.Shrink(); err == nil {
		t.Fatal("Shrink hid the error")
	}
	b.failShrinkWrite = nil
	b.failTruncate = func() error { return syscall.EIO }
	if err := b.ClearKeepNote(); err == nil {
		t.Fatal("ClearKeepNote hid the error")
	}
	if err := b.Write([][]byte{[]byte("new")}, []byte("newer")); !errors.Is(err, syscall.EIO) {
		t.Fatalf("Write returned %v, want EIO", err)
	}
	b.failTruncate = nil
	expectWritten(t, b, "", "after the error is gone")
}

func TestDiskBuffer_RetryAfterFailedSyncWritesAgain(t *testing.T) {
	kept := []byte("first|later|" + strings.Repeat("k", 200))
	for _, tc := range []struct {
		name string
		full bool
		fail func(off int64, data []byte) bool // the last write before the failing sync
	}{
		{"staged header", true, func(off int64, data []byte) bool {
			return off == 0 && binary.BigEndian.Uint64(data[8:])&stagedHeader != 0
		}},
		{"shrunk file", false, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := drained(t, kept, nil, func(b *DiskBuffer) {
				for range 12 {
					if err := b.Write([][]byte{[]byte(strings.Repeat("s", 40))}, []byte("later")); err != nil {
						t.Fatal(err)
					}
				}
			})
			if !tc.full {
				b.failShrinkWrite = nil
			}
			fail, failed := false, false
			b.onShrinkWrite = func(off int64, data []byte) { fail = tc.fail != nil && tc.fail(off, data) }
			b.onShrinkTruncate = func(size int64) {
				fail = tc.fail == nil && size == headerSize+recordHeaderSize+int64(len(kept))
			}
			b.failSync = func() error {
				if fail && !failed {
					failed = true
					return syscall.EIO
				}
				return nil
			}
			if err := b.Shrink(); err == nil || !failed {
				t.Fatalf("Shrink returned %v, failed sync: %v", err, failed)
			}
			writes := 0
			b.onShrinkWrite = func(off int64, data []byte) {
				if tc.fail == nil || tc.fail(off, data) {
					writes++
				}
			}
			b.onShrinkTruncate = nil
			if err := b.Shrink(); err != nil {
				t.Fatal(err)
			}
			if writes == 0 {
				t.Fatal("the retry wrote nothing again")
			}
			expectOnlyNote(t, b, kept)
		})
	}
}

func TestDiskBuffer_RetryAfterFailedSyncMarksRecordsAgain(t *testing.T) {
	kept := []byte("first|later|" + strings.Repeat("k", 200))
	b := drained(t, kept, nil, func(b *DiskBuffer) {
		for range 12 {
			if err := b.Write([][]byte{[]byte(strings.Repeat("s", 40))}, []byte("later")); err != nil {
				t.Fatal(err)
			}
		}
	})
	marks, failed := 0, false
	b.onShrinkWrite = func(_ int64, data []byte) {
		if len(data) == 1 {
			marks++
		}
	}
	b.failSync = func() error {
		if marks > 0 && !failed {
			failed = true
			return syscall.EIO
		}
		return nil
	}
	if err := b.Shrink(); err == nil || !failed {
		t.Fatalf("Shrink returned %v, failed sync: %v", err, failed)
	}
	first := marks
	marks = 0
	if err := b.Shrink(); err != nil {
		t.Fatal(err)
	}
	if marks != first {
		t.Fatalf("the retry marked %d records, want %d again", marks, first)
	}
	expectOnlyNote(t, b, kept)
}

func TestDiskBuffer_WriteAfterFailedBackupCleanup(t *testing.T) {
	kept := []byte("first|" + strings.Repeat("k", 200))
	b := drained(t, kept, nil, func(*DiskBuffer) {})
	b.failShrinkWrite = nil
	failed := failSyncAt(b, 2) // the backup past the end
	b.failTruncate = func() error { return syscall.EIO }
	if err := b.Shrink(); err == nil || !*failed {
		t.Fatalf("Shrink returned %v, failed sync: %v", err, *failed)
	}
	b.failTruncate = nil
	expectWritten(t, b, "first", "after the leftover backup")
}
