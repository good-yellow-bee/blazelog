// Package position identifies log files and remembers how far each was read.
package position

import (
	"fmt"
	"time"
)

// FileID identifies the content of a log file. It survives a rename and changes
// when the content is replaced in place.
type FileID struct {
	Device uint64 `json:"device"`
	Inode  uint64 `json:"inode"`
	// Head is a fingerprint of the first HeadLen bytes: the first line, at most 1 KiB of it.
	Head    string `json:"head"`
	HeadLen int    `json:"head_len"`
	// Generation tells apart contents that share all of the above.
	Generation int `json:"generation,omitempty"`
}

// String returns a stable text form, suitable for hashing.
func (id FileID) String() string {
	return fmt.Sprintf("%x:%x:%s:%d:%d", id.Device, id.Inode, id.Head, id.HeadLen, id.Generation)
}

// Position says that everything of a file before Offset has been read. In the Store, one
// without File.Head is a note about a path: that it had no content yet, or with an Offset,
// that its file could not be read at the first start and is to be read from there.
type Position struct {
	Source  string `json:"-"` // name of the source
	Pattern string `json:"-"` // configured path of the source

	File   FileID `json:"file"`
	Path   string `json:"path"`   // path the file is read under
	Offset int64  `json:"offset"` // first byte after the entry

	// Tail is a checksum of the TailLen bytes before Offset, to recognize the content again.
	Tail    uint32 `json:"tail"`
	TailLen int    `json:"tail_len"`
	// Seen is the modification time of the file at Path when files were last looked for.
	// A rotated file changed after it may not have been noticed yet.
	Seen time.Time `json:"seen"`
	// Gone is when the file was first not found anymore; zero once it is back.
	Gone time.Time `json:"gone,omitzero"`
}

// Key identifies an entry within one agent: a repeated read of it gives the same key.
func (p Position) Key() string { //nolint:gocritic // a value works for every caller
	return fmt.Sprintf("%q@%s@%d", p.Source, p.File, p.Offset)
}
