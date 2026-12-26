// Package buffer keeps log entries on the agent's disk until the server has stored them.
package buffer

import (
	"bufio"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"log"
	"math"
	"os"
	"path/filepath"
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
	magic            = "BLZBUF2\n"
	noteFlag         = 1 << 31
	headerSize       = 20
	recordHeaderSize = 8
	maxRecordSize    = 64 * 1024 * 1024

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
	firstNotePos int64  // logical position of the first non-empty note record
	keepNote     []byte // note preserved on disk until positions are saved
	closed       bool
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
		b.acked = int64(binary.BigEndian.Uint64(header[8:]))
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
			case len(bad) == 0:
				b.notes = append(b.notes, rec.data)
				if len(rec.data) > 0 && b.firstNotePos == 0 {
					b.firstNotePos = pos - rec.size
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
		case rec.data != nil:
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
	data []byte // nil if the checksum is wrong
	size int64  // with its header
	note bool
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
	length := int64(field &^ noteFlag)
	rec := record{size: recordHeaderSize + length, note: field&noteFlag != 0}
	if field == 0 || length > maxRecordSize || rec.size > b.end-pos {
		return record{}, errIncomplete
	}
	data := make([]byte, length)
	if _, err := io.ReadFull(b.reader, data); err != nil {
		return record{}, fmt.Errorf("read record: %w", err)
	}
	if crc32.ChecksumIEEE(data) == binary.BigEndian.Uint32(header[4:]) {
		rec.data = data
	}
	return rec, nil
}

func appendRecord(buf, data []byte, flag uint32) []byte {
	buf = binary.BigEndian.AppendUint32(buf, uint32(len(data))|flag)
	buf = binary.BigEndian.AppendUint32(buf, crc32.ChecksumIEEE(data))
	return append(buf, data...)
}

func header(acked int64) []byte {
	h := binary.BigEndian.AppendUint64([]byte(magic), uint64(acked))
	return binary.BigEndian.AppendUint32(h, crc32.ChecksumIEEE(h))
}

// reset empties the file. If it fails, the records so far stay valid, and at worst
// acknowledged ones are sent again.
func (b *DiskBuffer) reset() error {
	if _, err := b.file.WriteAt(header(headerSize), 0); err != nil {
		return fmt.Errorf("write buffer header: %w", err)
	}
	if err := b.file.Truncate(headerSize); err != nil {
		return fmt.Errorf("empty buffer file: %w", err)
	}
	b.base = max(b.end, headerSize) - headerSize
	first := b.base + headerSize
	b.acked, b.next, b.ready, b.end = first, first, first, first
	b.firstNotePos = 0
	b.bad = make(map[int64]bool)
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
	if len(note) > 0 && b.firstNotePos == 0 {
		b.firstNotePos = b.end - int64(recordHeaderSize+len(note))
	}
	b.count += len(entries)
	return int64(len(records)), nil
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
		if rec.note {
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
	if b.count == 0 && b.next > b.acked && len(b.keepNote) == 0 {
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

	if len(b.keepNote) > 0 {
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
	b.keepNote = append([]byte(nil), note...)
}

// ClearKeepNote drops any note kept by KeepNote and resets the file if no entries remain.
func (b *DiskBuffer) ClearKeepNote() error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.keepNote = nil
	if b.closed {
		return nil
	}
	if b.count == 0 && b.end-b.base > headerSize {
		return b.reset()
	}
	return nil
}

// shrinkToNote replaces the drained buffer file in place with a single kept note,
// freeing the space of acknowledged entries without creating a temporary file.
func (b *DiskBuffer) shrinkToNote() error {
	noteRec := appendRecord(nil, b.keepNote, noteFlag)
	keptEnd := headerSize + int64(len(noteRec))
	if b.acked == b.base+headerSize && b.end-b.base == keptEnd {
		return nil
	}
	if b.firstNotePos == 0 {
		return nil
	}
	noteOff := b.firstNotePos - b.base
	if noteOff < headerSize || noteOff >= b.end-b.base {
		return nil
	}
	if noteOff >= keptEnd+4 {
		if _, err := b.file.WriteAt(header(noteOff), 0); err != nil {
			return fmt.Errorf("save acknowledged position: %w", err)
		}
		if err := b.file.Sync(); err != nil {
			return fmt.Errorf("sync acknowledged position: %w", err)
		}
	} else if b.end-b.base <= keptEnd+4 {
		if _, err := b.file.WriteAt(header(noteOff), 0); err != nil {
			return fmt.Errorf("save acknowledged position: %w", err)
		}
		return b.file.Sync()
	}
	staged := append(append([]byte(nil), noteRec...), 0, 0, 0, 0)
	if _, err := b.file.WriteAt(staged, headerSize); err != nil {
		return fmt.Errorf("write kept note: %w", err)
	}
	if err := b.file.Sync(); err != nil {
		return fmt.Errorf("sync kept note: %w", err)
	}
	if _, err := b.file.WriteAt(header(headerSize), 0); err != nil {
		return fmt.Errorf("switch header to kept note: %w", err)
	}
	if err := b.file.Sync(); err != nil {
		return fmt.Errorf("sync header for kept note: %w", err)
	}
	if err := b.file.Truncate(keptEnd); err != nil {
		return fmt.Errorf("shrink buffer to kept note: %w", err)
	}
	if err := b.file.Sync(); err != nil {
		return fmt.Errorf("sync shrunk buffer: %w", err)
	}
	b.base = max(b.end, headerSize) - headerSize
	first := b.base + headerSize
	b.acked, b.end = first, first+int64(len(noteRec))
	b.firstNotePos = first
	b.next, b.ready = b.end, b.end
	b.bad = make(map[int64]bool)
	return nil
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
