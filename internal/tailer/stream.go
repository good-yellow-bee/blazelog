package tailer

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"hash/crc32"
	"io"
	"os"
	"time"

	"github.com/good-yellow-bee/blazelog/internal/position"
)

const (
	headMax  = 1024       // bytes of the first line that identify a file
	tailLen  = 256        // bytes before the read offset that must still be there
	chunkLen = 256 * 1024 // bytes read at once
)

var castagnoli = crc32.MakeTable(crc32.Castagnoli)

// stream is one content being read. Usually that is one file, but a content can move:
// by a rename, or into the copy that copytruncate makes.
type stream struct {
	path string // path it was written under, also after a rename
	at   string // path of the file now, as far as known

	f    *os.File    // nil while closed after a long quiet time
	info os.FileInfo // tells which file it is

	id    position.FileID
	hasID bool

	start    int64  // where reading began
	read     int64  // next byte to read
	head     []byte // the first line, at most headMax bytes of it
	headDone bool
	tail     []byte // up to tailLen bytes before read

	partial []byte // text after the last line end
	cut     int64  // bytes of that text left out

	seenSize int64
	modTime  time.Time
	lastData time.Time
	unquiet  bool // lines were sent after the last Quiet line

	orphan   bool      // no configured path leads to the file anymore
	linkTime time.Time // modification time when a path last led to it

	// copied describes the content this file is a copy of. The original is read
	// instead, so the copy is left alone while it still holds that content.
	copied position.Position
}

// replacedContent is kept for a while to recognize late copies of it.
type replacedContent struct {
	path string
	mark position.Position
	// waiting is the stream with what was read last, until it is given up; nil after that.
	waiting *stream
	since   time.Time
}

func newStream(path string, f *os.File, info os.FileInfo) *stream {
	return &stream{path: path, at: path, f: f, info: info, seenSize: -1, modTime: info.ModTime(), lastData: time.Now()}
}

// addHead collects the first line from the bytes read at the start of the file.
func (s *stream) addHead(data []byte) {
	if s.headDone {
		return
	}
	data = data[:min(len(data), headMax-len(s.head))]
	if i := bytes.IndexByte(data, '\n'); i >= 0 {
		data = data[:i+1]
		s.headDone = true
	}
	s.head = append(s.head, data...)
	s.headDone = s.headDone || len(s.head) == headMax
}

// skipTo continues reading at offset, taking what is before it as read.
func (s *stream) skipTo(offset int64) error {
	head := make([]byte, min(offset, headMax))
	if _, err := s.f.ReadAt(head, 0); err != nil {
		return err
	}
	s.tail = make([]byte, min(offset, tailLen))
	if _, err := s.f.ReadAt(s.tail, offset-int64(len(s.tail))); err != nil {
		return err
	}
	s.head, s.headDone = nil, false
	s.addHead(head)
	s.start, s.read = offset, offset
	return nil
}

// mark describes the content read so far.
func (s *stream) mark() position.Position {
	if s.read == 0 {
		return position.Position{File: s.id}
	}
	return position.Position{
		File:    position.FileID{Head: hashHead(s.head), HeadLen: len(s.head)},
		Offset:  s.read,
		Tail:    crc32.Checksum(s.tail, castagnoli),
		TailLen: len(s.tail),
	}
}

func hashHead(head []byte) string {
	sum := sha256.Sum256(head)
	return hex.EncodeToString(sum[:8])
}

// add takes text up to a line end or the end of the data.
func (s *stream) add(text []byte, limit int) {
	if limit > 0 {
		if room := max(limit-len(s.partial), 0); len(text) > room {
			s.cut += int64(len(text) - room)
			text = text[:room]
		}
	}
	s.partial = append(s.partial, text...)
}

// take returns the collected line and starts a new one.
func (s *stream) take() (text string, cut int64) {
	text, cut = string(s.partial), s.cut
	if cut == 0 && len(text) > 0 && text[len(text)-1] == '\r' {
		text = text[:len(text)-1]
	}
	s.partial, s.cut = s.partial[:0], 0
	if cap(s.partial) > chunkLen {
		s.partial = nil
	}
	return text, cut
}

func (s *stream) isCopy() bool { return s.copied.File.HeadLen > 0 }

func (s *stream) hasPartial() bool { return len(s.partial) > 0 || s.cut > 0 }

// moveTo makes s go on in the file of c, which holds the same content.
func (s *stream) moveTo(c *stream) {
	s.f, s.info, s.at, s.orphan, s.seenSize, s.modTime, s.lastData = c.f, c.info, c.at, true, -1, c.modTime, time.Now()
}

func (s *stream) close() {
	if s.f != nil {
		s.f.Close()
		s.f = nil
	}
}

// hasHead reports whether f begins with the first line of the marked content.
func hasHead(f io.ReaderAt, m *position.Position) bool {
	if m.File.HeadLen <= 0 || m.File.HeadLen > headMax {
		return false
	}
	head := make([]byte, m.File.HeadLen)
	n, _ := f.ReadAt(head, 0)
	return n == len(head) && hashHead(head) == m.File.Head
}

// hasContent reports whether f holds the marked content up to its offset.
func hasContent(f io.ReaderAt, m *position.Position) bool {
	if m.Offset == 0 {
		return hasHead(f, m)
	}
	if m.TailLen <= 0 || m.TailLen > tailLen || m.Offset < int64(m.TailLen) || !hasHead(f, m) {
		return false
	}
	tail := make([]byte, m.TailLen)
	n, _ := f.ReadAt(tail, m.Offset-int64(m.TailLen))
	return n == m.TailLen && crc32.Checksum(tail, castagnoli) == m.Tail
}

// holds reports whether f holds everything read from s.
func holds(f io.ReaderAt, s *stream) bool {
	m := s.mark()
	return hasContent(f, &m)
}
