package batch

// MaxEntryBytes bounds the text kept for one entry of a multi-line format. It is
// the longest line that is read.
const MaxEntryBytes = 16 << 20

// EntryLines are the lines of the entry being read.
type EntryLines struct {
	Lines []string
	// Truncated says that lines were left out to keep within MaxEntryBytes.
	Truncated bool
	size      int
}

// Start begins an entry with its first line.
func (e *EntryLines) Start(line string) {
	*e = EntryLines{Lines: []string{line}, size: len(line)}
}

// Add appends a further line. After the first one that does not fit, all are left out.
func (e *EntryLines) Add(line string) {
	if e.Truncated || e.size+len(line)+1 > MaxEntryBytes {
		e.Truncated = true
		return
	}
	e.Lines = append(e.Lines, line)
	e.size += len(line) + 1
}
