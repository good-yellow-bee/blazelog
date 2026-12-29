// Package buffer keeps log entries on the agent's disk until the server has stored them.
package buffer

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"log"
	"math"
	"os"
	"path/filepath"
	"slices"
	"sync"

	blazelogv1 "github.com/good-yellow-bee/blazelog/internal/proto/blazelog/v1"
	"github.com/google/uuid"
	"google.golang.org/protobuf/proto"
)

var (
	// ErrBufferFull means that nothing was written: the entries do not fit until older ones are acknowledged.
	ErrBufferFull = errors.New("buffer is full")
	// ErrBufferClosed means that the buffer was used after Close.
	ErrBufferClosed = errors.New("buffer is closed")
)

const (
	defaultMaxSize = 100 * 1024 * 1024

	// The file is a header, [8 bytes magic][8 bytes offset of the first record that is
	// not acknowledged][4 bytes CRC of both], then records:
	// [4 bytes length][4 bytes CRC of the data][protobuf data].
	// Each write ends with a note, a record with noteFlag in its length.
	// A record with stagedFlag in its length is not needed anymore, whatever its checksum:
	// its data can hold a part of the kept notes, see shrinkStaged. The offset in the header
	// has stagedHeader set when the notes are to be read from there.
	magic            = "BLZBUF2\n"
	noteFlag         = 1 << 31
	stagedFlag       = 1 << 30
	stagedHeader     = 1 << 63
	headerSize       = 20
	recordHeaderSize = 8
	maxRecordSize    = 64 * 1024 * 1024

	// MaxRecordSize is the maximum payload size read for a single buffer record or note.
	MaxRecordSize = maxRecordSize

	// maxConvertedSize leaves out entries of the first format that are over the
	// server's message limit.
	maxConvertedSize = 3 * 1024 * 1024

	// compactMin is how many acknowledged bytes are worth rewriting the file for.
	compactMin = 16 * 1024 * 1024
)

// Config configures the disk buffer.
type Config struct {
	Dir     string // Buffer directory
	MaxSize int64  // Maximum size of the entries not acknowledged, in bytes (default: 100MB)
}

// DefaultConfig returns a Config with sensible defaults.
func DefaultConfig() Config {
	homeDir, _ := os.UserHomeDir()
	return Config{
		Dir:     filepath.Join(homeDir, ".blazelog", "buffer"),
		MaxSize: defaultMaxSize,
	}
}

// Batch is a group of entries read from the buffer.
type Batch struct {
	Entries [][]byte // as given to Write
	Size    int64    // bytes the entries take, 0 for an empty batch
	count   int
	end     int64 // position after the last entry
}

// DiskBuffer is a queue of entries in a file. An entry leaves it when it is
// acknowledged, so entries only read are there again after a restart.
//
// Positions count bytes since the buffer was opened: a file offset plus base,
// which grows when acknowledged records are removed from the file.
type DiskBuffer struct {
	config Config

	lock   *os.File // held as long as the buffer is open
	mu     sync.Mutex
	path   string
	file   *os.File
	reader *bufio.Reader
	base   int64
	acked  int64 // position of the first record not acknowledged
	next   int64 // position of the first record not read
	ready  int64 // position Next reads up to
	end    int64 // position after the last record

	compactAt int64 // position from which compacting may be tried

	count        int // entries not acknowledged
	bad          map[int64]bool
	damaged      int
	notes        [][]byte
	noteOffsets  []int64        // logical start offset of each note in notes
	firstNotePos int64          // logical position of the earliest needed non-empty note record
	lastNoteEnd  int64          // logical end offset of the last non-empty note record
	keepNotes    [][]byte       // notes preserved on disk until positions are saved
	keptOnDisk   bool           // true once shrinkToNote has written the current keepNotes
	spareNotes   map[int64]bool // logical start offsets of notes repeated by later ones
	staged       []byte         // kept note records that the header may lead to in staged records
	stagedOff    int64          // file offset of the first of those staged records
	closed       bool
	// unfinished is set while the header or the records may not allow a reopen to
	// find what is written next. Only a drained buffer gets there.
	unfinished bool
	// syncFailed is set until the file is rewritten: after a failed sync the system may
	// hold data in memory that it does not write by itself anymore.
	syncFailed bool

	// Test hooks for verifying crash recovery across shrinkToNote disk operations.
	onShrinkWrite    func(off int64, data []byte)
	onShrinkTruncate func(size int64)
	failShrinkWrite  func(off int64, data []byte) error
	failSync         func() error
	failTruncate     func() error
}

// NewDiskBuffer opens the buffer in cfg.Dir, or creates it. Records damaged by a
// crash are skipped and counted.
func NewDiskBuffer(cfg Config) (*DiskBuffer, error) {
	if cfg.Dir == "" {
		cfg.Dir = DefaultConfig().Dir
	}
	if cfg.MaxSize == 0 {
		cfg.MaxSize = defaultMaxSize
	}
	if err := os.MkdirAll(cfg.Dir, 0700); err != nil {
		return nil, fmt.Errorf("create buffer dir: %w", err)
	}

	lock, err := lockFile(filepath.Join(cfg.Dir, "buffer.lock"))
	if err != nil {
		return nil, fmt.Errorf("lock buffer directory %s, is another agent using it? %w", cfg.Dir, err)
	}
	b := &DiskBuffer{
		config: cfg,
		lock:   lock,
		path:   filepath.Join(cfg.Dir, "buffer.dat"),
		reader: bufio.NewReaderSize(nil, 64*1024),
		bad:    make(map[int64]bool),
	}
	if err := b.open(); err != nil {
		if b.file != nil {
			b.file.Close()
		}
		lock.Close()
		return nil, err
	}
	if b.damaged > 0 {
		log.Printf("warning: skipped %d damaged records in %s", b.damaged, b.path)
	}
	return b, nil
}

func (b *DiskBuffer) open() error {
	if err := b.openFile(); err != nil {
		return err
	}
	info, err := b.file.Stat()
	if err != nil {
		return fmt.Errorf("stat buffer file: %w", err)
	}

	header := make([]byte, headerSize)
	n, err := b.file.ReadAt(header, 0)
	if err != nil && !errors.Is(err, io.EOF) {
		return fmt.Errorf("read buffer header: %w", err)
	}
	firstLength := binary.BigEndian.Uint32(header)
	switch {
	case n < headerSize && string(header[:min(n, len(magic))]) == magic[:min(n, len(magic))]:
		// New, or a crash came while it was created.
		return b.reset()
	case string(header[1:len(magic)]) != magic[1:] && firstLength > 0 && firstLength <= maxRecordSize:
		return b.convert()
	case n < headerSize:
		b.damaged++
		return b.reset()
	}
	// With a damaged header everything still in the file is sent again.

	b.end = info.Size()
	b.acked = headerSize
	if crc32.ChecksumIEEE(header[:16]) == binary.BigEndian.Uint32(header[16:]) {
		offset := binary.BigEndian.Uint64(header[8:])
		if offset&stagedHeader != 0 {
			return b.finishStaged(int64(offset &^ stagedHeader))
		}
		b.acked = int64(offset)
	}
	if b.acked > b.end {
		// The last entry was acknowledged, but the file only got its records removed.
		return b.reset()
	}
	b.next = b.acked
	return b.scan()
}

func (b *DiskBuffer) openFile() error {
	file, err := os.OpenFile(b.path, os.O_RDWR|os.O_CREATE, 0600)
	if err != nil {
		return fmt.Errorf("open buffer file: %w", err)
	}
	b.file = file
	// Files of older versions are readable by everyone.
	if err := file.Chmod(0600); err != nil {
		return fmt.Errorf("restrict buffer file: %w", err)
	}
	// Make sure a new or renamed file is still there after a power failure.
	// Not every system can sync a directory.
	if dir, err := os.Open(b.config.Dir); err == nil {
		_ = dir.Sync()
		dir.Close()
	}
	return nil
}

// scan counts the records and collects the notes. It cuts the file after the last
// write that is complete.
//
// Damage in a write can mean that a crash came before it was synced. Its note is made
// invalid then, for later starts too: if its positions were not saved, the agent reads
// all of it again from the log, and the server recognizes what it gets twice.
func (b *DiskBuffer) scan() error {
	pos, whole := b.acked, b.acked
	count := 0 // entries since whole
	var bad []int64
	b.seek(pos)
	for pos < b.end {
		rec, err := b.readRecord(pos)
		if errors.Is(err, errIncomplete) {
			b.damaged++
			break
		}
		if err != nil {
			return err
		}
		if rec.data == nil {
			b.damaged++
			bad = append(bad, pos)
		}
		pos += rec.size
		switch {
		case rec.note:
			switch {
			case rec.staged:
			case len(bad) == 0:
				b.notes = append(b.notes, rec.data)
				b.noteOffsets = append(b.noteOffsets, pos-rec.size)
				if len(rec.data) > 0 {
					if b.firstNotePos == 0 {
						b.firstNotePos = pos - rec.size
					}
					b.lastNoteEnd = pos
				}
			case rec.data != nil:
				wrong := binary.BigEndian.AppendUint32(nil, ^crc32.ChecksumIEEE(rec.data))
				_, err := b.file.WriteAt(wrong, pos-rec.size+4-b.base)
				if err == nil {
					err = b.file.Sync()
				}
				if err != nil {
					return fmt.Errorf("mark damaged write: %w", err)
				}
			}
			for _, p := range bad {
				b.bad[p] = true
			}
			bad = nil
			b.count += count
			whole, count = pos, 0
		case rec.data != nil && !rec.staged:
			count++
		}
	}
	if whole < b.end {
		log.Printf("warning: cutting the last %d bytes of %s, from the first write that is not whole", b.end-whole, b.path)
		if err := b.file.Truncate(whole - b.base); err != nil {
			return fmt.Errorf("cut damaged records: %w", err)
		}
		b.end = whole
	}

	b.ready = b.end
	if b.count == 0 && len(b.notes) == 0 {
		return b.reset() // only damaged records, if any
	}
	return nil
}

// errIncomplete means that the file has no whole record at the position.
var errIncomplete = errors.New("incomplete record")

func (b *DiskBuffer) seek(pos int64) {
	b.reader.Reset(io.NewSectionReader(b.file, pos-b.base, b.end-pos))
}

type record struct {
	data   []byte // nil if the checksum is wrong
	size   int64  // with its header
	note   bool
	staged bool
}

// readRecord reads the record at pos, where the reader stands.
func (b *DiskBuffer) readRecord(pos int64) (record, error) {
	var header [recordHeaderSize]byte
	if b.end-pos < recordHeaderSize {
		return record{}, errIncomplete
	}
	if _, err := io.ReadFull(b.reader, header[:]); err != nil {
		return record{}, fmt.Errorf("read record header: %w", err)
	}
	field := binary.BigEndian.Uint32(header[:])
	length := int64(field &^ (noteFlag | stagedFlag))
	rec := record{size: recordHeaderSize + length, note: field&noteFlag != 0, staged: field&stagedFlag != 0}
	if field == 0 || length > maxRecordSize || rec.size > b.end-pos {
		return record{}, errIncomplete
	}
	data := make([]byte, length)
	if _, err := io.ReadFull(b.reader, data); err != nil {
		return record{}, fmt.Errorf("read record: %w", err)
	}
	if rec.staged || crc32.ChecksumIEEE(data) == binary.BigEndian.Uint32(header[4:]) {
		rec.data = data
	}
	return rec, nil
}

func appendRecord(buf, data []byte, flag uint32) []byte {
	buf = binary.BigEndian.AppendUint32(buf, uint32(len(data))|flag)
	buf = binary.BigEndian.AppendUint32(buf, crc32.ChecksumIEEE(data))
	return append(buf, data...)
}

func header(acked int64) []byte { return headerWith(uint64(acked)) }

func headerWith(offset uint64) []byte {
	h := binary.BigEndian.AppendUint64([]byte(magic), offset)
	return binary.BigEndian.AppendUint32(h, crc32.ChecksumIEEE(h))
}

// reset empties the file. If it fails, the records so far stay valid, and at worst
// acknowledged ones are sent again.
func (b *DiskBuffer) reset() error {
	b.unfinished = true
	if _, err := b.file.WriteAt(header(headerSize), 0); err != nil {
		return fmt.Errorf("write buffer header: %w", err)
	}
	if err := b.truncate(headerSize); err != nil {
		return fmt.Errorf("empty buffer file: %w", err)
	}
	b.base = max(b.end, headerSize) - headerSize
	first := b.base + headerSize
	b.acked, b.next, b.ready, b.end = first, first, first, first
	b.firstNotePos = 0
	b.lastNoteEnd = 0
	b.noteOffsets, b.spareNotes = nil, nil
	b.staged = nil
	b.bad = make(map[int64]bool)
	b.unfinished = false
	return nil
}

// convert rewrites a file of the first format, which had no header, checksums or
// entry IDs: only [4 bytes length][protobuf data].
func (b *DiskBuffer) convert() error {
	reader := bufio.NewReader(io.NewSectionReader(b.file, 0, 1<<62))
	converted := 0
	err := b.replaceFile(func(w io.Writer) (err error) {
		defer func() {
			if err == nil {
				_, err = w.Write(appendRecord(nil, nil, noteFlag))
			}
		}()
		for {
			var length [4]byte
			if _, err := io.ReadFull(reader, length[:]); errors.Is(err, io.EOF) {
				return nil
			} else if errors.Is(err, io.ErrUnexpectedEOF) {
				b.damaged++
				return nil
			} else if err != nil {
				return err
			}
			size := int64(binary.BigEndian.Uint32(length[:]))
			if size == 0 || size > maxRecordSize {
				b.damaged++
				log.Printf("warning: %s is damaged, entries after the first %d are lost", b.path, converted)
				return nil
			}
			data := make([]byte, size)
			if _, err := io.ReadFull(reader, data); errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
				b.damaged++
				return nil
			} else if err != nil {
				return err
			}
			entry := &blazelogv1.LogEntry{}
			if err := proto.Unmarshal(data, entry); err != nil || size > maxConvertedSize {
				b.damaged++
				continue
			}
			entry.Id = uuid.NewString()
			data, err := proto.Marshal(entry)
			if err != nil {
				return err
			}
			if _, err := w.Write(appendRecord(nil, data, 0)); err != nil {
				return err
			}
			converted++
		}
	})
	if err != nil {
		return fmt.Errorf("convert buffer file: %w", err)
	}
	info, err := b.file.Stat()
	if err != nil {
		return fmt.Errorf("stat buffer file: %w", err)
	}
	b.acked, b.next, b.end = headerSize, headerSize, info.Size()
	return b.scan()
}

// replaceFile puts a new file with the given records in place of the current one,
// in one step. On an error the current file stays in use.
func (b *DiskBuffer) replaceFile(writeRecords func(io.Writer) error) error {
	tmpPath := b.path + ".tmp"
	tmp, err := os.OpenFile(tmpPath, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0600)
	if err != nil {
		return err
	}
	defer os.Remove(tmpPath) // fails after the rename, as it should

	w := bufio.NewWriterSize(tmp, 256*1024)
	_, err = w.Write(header(headerSize))
	if err == nil {
		err = writeRecords(w)
	}
	if err == nil {
		err = w.Flush()
	}
	if err == nil {
		err = tmp.Sync()
	}
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}

	b.file.Close()
	renameErr := os.Rename(tmpPath, b.path)
	if err := b.openFile(); err != nil {
		return errors.Join(renameErr, err)
	}
	return renameErr
}

// Write adds entries, each a marshaled LogEntry, and a note about them to the
// buffer: all of it or, on an error, nothing. When it returns nil they are on disk.
// Next returns the entries after Release.
func (b *DiskBuffer) Write(entries [][]byte, note []byte) error {
	_, err := b.write(entries, note, b.config.MaxSize, true)
	return err
}

// Take adds entries that come from another buffer, also over the maximum size:
// they took up their room before. undo removes them again; it may only be called
// before anything else changes the buffer.
func (b *DiskBuffer) Take(entries [][]byte) (undo func() error, err error) {
	added, err := b.write(entries, nil, math.MaxInt64, false)
	if err != nil {
		return nil, err
	}
	return func() error {
		b.mu.Lock()
		defer b.mu.Unlock()
		if err := b.file.Truncate(b.end - added - b.base); err != nil {
			return fmt.Errorf("remove added entries: %w", err)
		}
		b.end -= added
		b.ready = min(b.ready, b.end)
		b.count -= len(entries)
		return nil
	}, nil
}

// write returns how many bytes it added.
func (b *DiskBuffer) write(entries [][]byte, note []byte, maxSize int64, checkPhysical bool) (int64, error) {
	size := recordHeaderSize + len(note)
	for _, data := range entries {
		if len(data) == 0 {
			return 0, errors.New("the entry is empty")
		}
		size += recordHeaderSize + len(data)
	}
	records := make([]byte, 0, size)
	for _, data := range entries {
		records = appendRecord(records, data, 0)
	}
	records = appendRecord(records, note, noteFlag)

	b.mu.Lock()
	defer b.mu.Unlock()

	if b.closed {
		return 0, ErrBufferClosed
	}
	if b.staged != nil {
		// The header leads past anything written now.
		if err := b.commitStaged(); err != nil {
			return 0, err
		}
	}
	if b.unfinished {
		if err := b.finishChange(); err != nil {
			return 0, fmt.Errorf("finish emptying buffer: %w", err)
		}
	}
	used := b.end - b.acked
	if used > 0 && used+int64(len(records)) > maxSize {
		return 0, ErrBufferFull
	}
	if checkPhysical && used > 0 {
		physicalLimit := int64(2 * compactMin)
		if maxSize <= (math.MaxInt64-physicalLimit)/2 {
			physicalLimit += 2 * maxSize
		} else {
			physicalLimit = math.MaxInt64
		}
		if (b.end-b.base)+int64(len(records)) > physicalLimit {
			return 0, ErrBufferFull
		}
	}

	_, err := b.file.WriteAt(records, b.end-b.base)
	if err == nil {
		err = b.file.Sync()
	}
	if err != nil {
		// Leave no half-written record; if this fails too, the next write covers it.
		_ = b.file.Truncate(b.end - b.base)
		return 0, fmt.Errorf("write buffer: %w", err)
	}
	b.end += int64(len(records))
	b.keptOnDisk = false
	if len(note) > 0 {
		if b.firstNotePos == 0 {
			b.firstNotePos = b.end - int64(recordHeaderSize+len(note))
		}
		b.lastNoteEnd = b.end
	}
	b.count += len(entries)
	return int64(len(records)), nil
}

// finishChange does again what failed while the drained file was emptied or shrunk.
func (b *DiskBuffer) finishChange() error {
	var err error
	if len(b.keepNotes) == 0 {
		err = b.reset()
	} else {
		err = b.shrinkToNote()
	}
	if err == nil {
		b.unfinished = false
	}
	return err
}

// Release lets Next return everything written so far.
func (b *DiskBuffer) Release() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.ready = b.end
}

// Next reads the entries after those already read: at most maxEntries, and at
// most maxBytes of them unless the first alone is larger. The batch is empty when
// there are none. An error comes only once the entries before it were returned.
func (b *DiskBuffer) Next(maxEntries, maxBytes int) (Batch, error) {
	b.mu.Lock()
	defer b.mu.Unlock()

	if b.closed {
		return Batch{}, ErrBufferClosed
	}

	batch := Batch{end: b.next}
	b.seek(b.next)
	for batch.end < b.ready && len(batch.Entries) < maxEntries {
		rec, err := b.readRecord(batch.end)
		if err != nil {
			if len(batch.Entries) > 0 {
				break // the next call starts at the record and fails
			}
			return Batch{}, err
		}
		if rec.note || rec.staged {
			batch.end += rec.size
			continue
		}
		if rec.data == nil {
			if !b.bad[batch.end] {
				log.Printf("warning: skipped a damaged record in %s", b.path)
				b.bad[batch.end] = true
				b.damaged++
				b.count--
			}
			batch.end += rec.size
			continue
		}
		if len(batch.Entries) > 0 && batch.Size+rec.size > int64(maxBytes) {
			break
		}
		batch.Size += rec.size
		batch.end += rec.size
		batch.Entries = append(batch.Entries, rec.data)
		batch.count++
	}
	b.next = batch.end
	if b.count == 0 && b.next > b.acked && len(b.keepNotes) == 0 {
		// Damaged records are never acknowledged, but must not take up room for good.
		return batch, b.reset()
	}
	return batch, nil
}

// Sync makes sure that acknowledged entries do not come back after a power failure.
func (b *DiskBuffer) Sync() error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		return ErrBufferClosed
	}
	if err := b.file.Sync(); err != nil {
		return fmt.Errorf("sync buffer: %w", err)
	}
	return nil
}

// Rewind makes Next start again at the first entry that is not acknowledged.
func (b *DiskBuffer) Rewind() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.next = b.acked
}

// Ack removes the entries of a batch; its Entries need not be kept until then.
// Batches are acknowledged in the order Next returned them, and not after a Rewind.
func (b *DiskBuffer) Ack(batch Batch) error {
	b.mu.Lock()
	defer b.mu.Unlock()

	if b.closed {
		return ErrBufferClosed
	}
	if batch.end < b.acked || batch.end > b.next {
		return errors.New("batch acknowledged out of order")
	}
	b.acked = batch.end
	b.count -= batch.count

	if len(b.keepNotes) > 0 {
		if b.count == 0 {
			return b.shrinkToNote()
		}
		headerPos := b.acked
		if b.firstNotePos > 0 && headerPos > b.firstNotePos {
			headerPos = b.firstNotePos
		}
		if _, err := b.file.WriteAt(header(headerPos-b.base), 0); err != nil {
			return fmt.Errorf("save acknowledged position: %w", err)
		}
		return nil
	}
	if b.count == 0 {
		return b.reset()
	}
	// Not synced: after a power failure some entries are sent again.
	if _, err := b.file.WriteAt(header(b.acked-b.base), 0); err != nil {
		return fmt.Errorf("save acknowledged position: %w", err)
	}
	if done := b.acked - b.base; done > compactMin && done > b.end-b.acked && b.acked >= b.compactAt {
		b.compactAt = b.acked + compactMin // if it fails, not again for every batch
		return b.compact()
	}
	return nil
}

func (b *DiskBuffer) compact() error {
	old := io.NewSectionReader(b.file, b.acked-b.base, b.end-b.acked)
	err := b.replaceFile(func(w io.Writer) error {
		_, err := io.Copy(w, old)
		return err
	})
	if err != nil {
		return fmt.Errorf("compact buffer: %w", err)
	}
	b.base = b.acked - headerSize
	return nil
}

// Notes returns the notes that were in the buffer when it was opened, oldest first.
// The buffer does not keep them: a second call returns none.
func (b *DiskBuffer) Notes() [][]byte {
	b.mu.Lock()
	defer b.mu.Unlock()
	notes := b.notes
	b.notes = nil
	return notes
}

// KeepNote asks the buffer to keep note on disk when all entries are acknowledged,
// instead of truncating to an empty header, until ClearKeepNote is called.
func (b *DiskBuffer) KeepNote(note []byte) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(note) == 0 {
		b.keepNotes = nil
		b.keptOnDisk = false
		return
	}
	b.keepNotes = [][]byte{append([]byte(nil), note...)}
	b.keptOnDisk = false
}

// KeepNotes asks the buffer to keep one or more bounded notes on disk when all
// entries are acknowledged, instead of truncating to an empty header, until
// ClearKeepNote is called. Every note must fit within MaxRecordSize.
// KeepNotes does no disk I/O; call Shrink on an already-drained buffer to free space.
func (b *DiskBuffer) KeepNotes(notes [][]byte) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		return ErrBufferClosed
	}
	kept := make([][]byte, 0, len(notes))
	for _, note := range notes {
		if len(note) == 0 {
			continue
		}
		if len(note) > maxRecordSize {
			return fmt.Errorf("recovery note size %d exceeds maximum record size %d", len(note), maxRecordSize)
		}
		kept = append(kept, append([]byte(nil), note...))
	}
	b.keepNotes = kept
	b.keptOnDisk = false
	return nil
}

// NeedNotes tells the buffer which of the notes returned by Notes are needed. The
// others are repeated by later notes, so shrinking may reuse their space.
func (b *DiskBuffer) NeedNotes(needed []bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	first := slices.Index(needed, true)
	if first < 0 || len(needed) != len(b.noteOffsets) {
		return
	}
	b.firstNotePos = max(b.firstNotePos, b.noteOffsets[first])
	b.spareNotes = make(map[int64]bool)
	for i, need := range needed {
		if !need {
			b.spareNotes[b.noteOffsets[i]] = true
		}
	}
}

// Shrink frees space held by acknowledged entries in a drained buffer while
// preserving the notes set by KeepNote or KeepNotes.
func (b *DiskBuffer) Shrink() error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		return ErrBufferClosed
	}
	if b.count > 0 || len(b.keepNotes) == 0 {
		return nil
	}
	return b.shrinkToNote()
}

// ClearKeepNote drops any note kept by KeepNote or KeepNotes and resets the file
// if no entries remain.
func (b *DiskBuffer) ClearKeepNote() error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.keepNotes = nil
	b.keptOnDisk = false
	if b.closed {
		return nil
	}
	if b.count == 0 && b.end-b.base > headerSize {
		return b.reset()
	}
	return nil
}

func (b *DiskBuffer) shrinkWriteAt(data []byte, off int64) error {
	if b.failShrinkWrite != nil {
		if err := b.failShrinkWrite(off, data); err != nil {
			return err
		}
	}
	if _, err := b.file.WriteAt(data, off); err != nil {
		return err
	}
	if b.onShrinkWrite != nil {
		b.onShrinkWrite(off, data)
	}
	return nil
}

func (b *DiskBuffer) sync() (err error) {
	defer func() { b.syncFailed = b.syncFailed || err != nil }()
	if b.failSync != nil {
		if err := b.failSync(); err != nil {
			return err
		}
	}
	return b.file.Sync()
}

func (b *DiskBuffer) shrinkWriteSynced(data []byte, off int64, what string) error {
	if err := b.shrinkWriteAt(data, off); err != nil {
		return fmt.Errorf("%s: %w", what, err)
	}
	if err := b.sync(); err != nil {
		return fmt.Errorf("sync %s: %w", what, err)
	}
	return nil
}

func (b *DiskBuffer) truncate(size int64) error {
	if b.failTruncate != nil {
		if err := b.failTruncate(); err != nil {
			return err
		}
	}
	return b.file.Truncate(size)
}

func (b *DiskBuffer) shrinkTruncate(size int64) error {
	if err := b.truncate(size); err != nil {
		return err
	}
	if b.onShrinkTruncate != nil {
		b.onShrinkTruncate(size)
	}
	return nil
}

// shrinkToNote replaces the drained buffer file in place with the kept notes,
// freeing the space of acknowledged entries without creating a temporary file.
// A valid, non-overlapping copy of the recovery notes stays reachable from the
// synced header at every step.
func (b *DiskBuffer) shrinkToNote() error {
	if b.staged != nil {
		if err := b.commitStaged(); err != nil {
			return err
		}
	}
	fileEnd := b.end - b.base
	noteOff := b.firstNotePos - b.base
	hasDiskNote := b.firstNotePos > 0 && noteOff >= headerSize && noteOff < fileEnd

	var keptRecs []byte
	for _, note := range b.keepNotes {
		if len(note) == 0 {
			continue
		}
		if len(note) > maxRecordSize {
			if hasDiskNote {
				if err := b.shrinkWriteSynced(header(noteOff), 0, "acknowledged position"); err != nil {
					return err
				}
			}
			return fmt.Errorf("recovery note size %d exceeds maximum record size %d", len(note), maxRecordSize)
		}
		keptRecs = appendRecord(keptRecs, note, noteFlag)
	}
	if len(keptRecs) == 0 {
		return nil
	}
	keptEnd := headerSize + int64(len(keptRecs))
	if b.acked == b.base+headerSize && fileEnd == keptEnd {
		if b.keptOnDisk {
			return nil
		}
		if info, err := b.file.Stat(); err == nil && b.diskMatches(0, header(headerSize)) && b.diskMatches(headerSize, keptRecs) {
			if info.Size() == keptEnd {
				b.keptOnDisk = true
				return nil
			}
			if info.Size() > keptEnd {
				if err := b.shrinkTruncate(keptEnd); err != nil {
					return fmt.Errorf("shrink buffer to kept note: %w", err)
				}
				if err := b.sync(); err != nil {
					return fmt.Errorf("sync shrunk buffer: %w", err)
				}
				b.keptOnDisk = true
				return nil
			}
		}
	}

	prevEnd := b.end
	if hasDiskNote {
		if noteOff >= keptEnd+4 {
			if err := b.shrinkWriteSynced(header(noteOff), 0, "acknowledged position"); err != nil {
				return err
			}
		} else {
			// Original notes overlap [headerSize, keptEnd+4). Stage a backup copy
			// past keptEnd+4 so a crash or torn write at headerSize still recovers
			// from the synced backup offset. Prefer already-allocated trailing space
			// after the last non-empty note before extending the file.
			lastEndOff := b.lastNoteEnd - b.base
			writeOff := fileEnd
			backupOff := fileEnd
			if backupOff < keptEnd+4 {
				backupOff = max(fileEnd+4, keptEnd+4)
			}
			trailingStop := false
			if b.lastNoteEnd > 0 && lastEndOff > noteOff && lastEndOff < fileEnd {
				trailOff := lastEndOff
				if trailOff < keptEnd+4 {
					trailOff = max(lastEndOff+4, keptEnd+4)
				}
				trailEnd := trailOff + int64(len(keptRecs))
				if trailEnd == fileEnd || trailEnd+4 <= fileEnd {
					writeOff = lastEndOff
					backupOff = trailOff
					trailingStop = trailEnd < fileEnd
				}
			}

			gap := backupOff - writeOff
			extra := int64(0)
			if trailingStop {
				extra = 4
			}
			payload := keptRecs
			if gap > 0 || extra > 0 {
				payload = make([]byte, gap+int64(len(keptRecs))+extra)
				copy(payload[gap:], keptRecs)
			}
			// An earlier try can have left the header leading to its backup, which is overwritten now.
			if err := b.shrinkWriteSynced(header(noteOff), 0, "acknowledged position"); err != nil {
				return err
			}
			if writeOff < fileEnd {
				b.unfinished = true // records before the end are overwritten
			}
			if err := b.shrinkWriteSynced(payload, writeOff, "kept note backup"); err != nil {
				if writeOff == fileEnd {
					if b.shrinkTruncate(fileEnd) != nil {
						b.unfinished = true // a part of the backup is left after the end
					}
					// The disk may be full.
					ok, stageErr := b.shrinkStaged(keptRecs, noteOff)
					if stageErr != nil {
						return errors.Join(err, stageErr)
					}
					if ok {
						return nil
					}
				}
				return err
			}
			b.unfinished = true // the header may lead to the backup while b.end is before it
			if err := b.shrinkWriteSynced(header(backupOff), 0, "kept note backup header"); err != nil {
				return err
			}
			newEnd := b.base + backupOff + int64(len(keptRecs))
			b.end = newEnd
			b.acked = newEnd
			b.firstNotePos = b.base + backupOff
			b.lastNoteEnd = newEnd
			b.next = newEnd
			b.ready = newEnd
		}
	}

	if err := b.rewriteStart(keptRecs, max(b.end, prevEnd)); err != nil {
		return err
	}
	b.keptOnDisk = true
	return nil
}

// rewriteStart puts the kept note records at the start of the file and cuts the rest.
// The header must lead to a copy of them after that place.
func (b *DiskBuffer) rewriteStart(keptRecs []byte, prevEnd int64) error {
	keptEnd := headerSize + int64(len(keptRecs))
	withStop := append(append([]byte(nil), keptRecs...), 0, 0, 0, 0)
	b.unfinished = true
	if err := b.shrinkWriteSynced(withStop, headerSize, "kept note"); err != nil {
		return err
	}
	if err := b.shrinkWriteSynced(header(headerSize), 0, "kept note header"); err != nil {
		return err
	}
	b.base = max(prevEnd, headerSize) - headerSize
	first := b.base + headerSize
	b.acked, b.end = first, first+int64(len(keptRecs))
	b.firstNotePos = first
	b.lastNoteEnd = b.end
	b.noteOffsets, b.spareNotes = nil, nil
	b.staged = nil
	b.next, b.ready = b.end, b.end
	b.bad = make(map[int64]bool)
	if err := b.shrinkTruncate(keptEnd); err != nil {
		return fmt.Errorf("shrink buffer to kept note: %w", err)
	}
	if err := b.sync(); err != nil {
		return fmt.Errorf("sync shrunk buffer: %w", err)
	}
	b.unfinished, b.syncFailed = false, false
	return nil
}

// shrinkStaged shrinks a drained buffer without writing past its end. It puts the kept
// note records in the data of acknowledged entries and spare notes, in as many as it
// takes. Until the header leads there, the original notes are read as before: marking
// a record changes a single byte, so no crash leaves one half marked, and the data of a
// marked record does not matter. It returns false if those records have too little room.
func (b *DiskBuffer) shrinkStaged(keptRecs []byte, noteOff int64) (bool, error) {
	keptEnd := headerSize + int64(len(keptRecs))
	copied := binary.BigEndian.AppendUint32(nil, uint32(len(keptRecs)))
	copied = binary.BigEndian.AppendUint32(copied, crc32.ChecksumIEEE(keptRecs))
	copied = append(copied, keptRecs...)

	type mark struct {
		off  int64
		flag byte
	}
	type part struct {
		off  int64
		data []byte
	}
	var marks []mark
	var parts []part
	var start int64 // of the first record with a part
	rest := copied
	pos := b.base + noteOff
	b.seek(pos)
	for len(rest) > 0 && pos < b.end {
		rec, err := b.readRecord(pos)
		if err != nil {
			return false, fmt.Errorf("find room for kept note: %w", err)
		}
		off, spare := pos-b.base, rec.staged || !rec.note || b.spareNotes[pos]
		pos += rec.size
		dataOff, end := off+recordHeaderSize, off+rec.size
		var inner []byte
		if off < keptEnd+4 {
			// rewriteStart overwrites the head of this record. What follows can be a record
			// within it, after its own header, which is still needed until then.
			off = max(keptEnd+4, dataOff)
			dataOff = off + recordHeaderSize
			if dataOff < end {
				inner = binary.BigEndian.AppendUint32(nil, uint32(end-dataOff)|stagedFlag)
				inner = append(inner, 0, 0, 0, 0)
			}
		}
		if !spare || dataOff >= end {
			continue
		}
		if !rec.staged || b.syncFailed {
			flag := byte((rec.size-recordHeaderSize)>>24) | stagedFlag>>24
			if rec.note {
				flag |= noteFlag >> 24
			}
			marks = append(marks, mark{end - rec.size, flag})
		}
		n := min(end-dataOff, int64(len(rest)))
		parts = append(parts, part{dataOff - int64(len(inner)), append(inner, rest[:n]...)})
		if len(parts) == 1 {
			start = off
		}
		rest = rest[n:]
	}
	if len(rest) > 0 {
		return false, nil
	}

	for _, m := range marks {
		if err := b.shrinkWriteAt([]byte{m.flag}, m.off); err != nil {
			return false, fmt.Errorf("mark acknowledged record: %w", err)
		}
	}
	if err := b.sync(); err != nil {
		return false, fmt.Errorf("sync marked records: %w", err)
	}
	for _, p := range parts {
		if err := b.shrinkWriteAt(p.data, p.off); err != nil {
			return false, fmt.Errorf("stage kept note: %w", err)
		}
	}
	if err := b.sync(); err != nil {
		return false, fmt.Errorf("sync staged note: %w", err)
	}
	b.staged, b.stagedOff = keptRecs, start
	return true, b.commitStaged()
}

// commitStaged leads the header to the staged records and finishes the shrinking.
// After an error it can be called again.
func (b *DiskBuffer) commitStaged() error {
	// Once the header is there, the original notes may be overwritten already.
	if h := headerWith(uint64(b.stagedOff) | stagedHeader); !b.diskMatches(0, h) {
		if err := b.shrinkWriteAt(h, 0); err != nil {
			return fmt.Errorf("staged note header: %w", err)
		}
	}
	if err := b.sync(); err != nil {
		return fmt.Errorf("sync staged note header: %w", err)
	}
	return b.rewriteStart(b.staged, b.end)
}

// finishStaged finishes on opening what a crash interrupted after the header led to
// the staged records at off.
func (b *DiskBuffer) finishStaged(off int64) error {
	keptRecs, err := b.readStaged(off)
	if err != nil {
		return err
	}
	if keptRecs == nil {
		b.damaged++ // as with a damaged header
	} else if err := b.rewriteStart(keptRecs, b.end); err != nil {
		return err
	}
	b.acked = b.base + headerSize
	b.next = b.acked
	return b.scan()
}

// readStaged returns the note records staged at off, or nil if they are damaged.
func (b *DiskBuffer) readStaged(off int64) ([]byte, error) {
	if off < headerSize || off > b.end {
		return nil, nil
	}
	var copied []byte
	b.seek(off)
	for pos := off; pos < b.end; {
		rec, err := b.readRecord(pos)
		if errors.Is(err, errIncomplete) {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		pos += rec.size
		if !rec.staged {
			continue
		}
		copied = append(copied, rec.data...)
		if len(copied) < 8 {
			continue
		}
		if size := int64(binary.BigEndian.Uint32(copied)); int64(len(copied)) >= 8+size {
			keptRecs := copied[8 : 8+size]
			if crc32.ChecksumIEEE(keptRecs) != binary.BigEndian.Uint32(copied[4:]) {
				return nil, nil
			}
			return keptRecs, nil
		}
	}
	return nil, nil
}

// diskMatches reports whether the file has want at off, and can be trusted to keep it.
func (b *DiskBuffer) diskMatches(off int64, want []byte) bool {
	if b.syncFailed {
		return false
	}
	got := make([]byte, len(want))
	_, err := b.file.ReadAt(got, off)
	return err == nil && bytes.Equal(got, want)
}

// Len returns the number of entries not acknowledged.
func (b *DiskBuffer) Len() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.count
}

// Size returns the size in bytes of the entries not acknowledged.
func (b *DiskBuffer) Size() int64 {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.end - b.acked
}

// Damaged returns how many unreadable records were skipped.
func (b *DiskBuffer) Damaged() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.damaged
}

// Close closes the buffer file.
func (b *DiskBuffer) Close() error {
	b.mu.Lock()
	defer b.mu.Unlock()

	if b.closed {
		return nil
	}
	b.closed = true
	return errors.Join(b.file.Sync(), b.file.Close(), b.lock.Close())
}
