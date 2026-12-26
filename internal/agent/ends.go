package agent

import (
	"encoding/json"
	"fmt"

	"github.com/good-yellow-bee/blazelog/internal/position"
)

// savedEnd is a read position as the disk buffer keeps it; the JSON of a Position
// leaves out its source.
type savedEnd struct {
	Source   string            `json:"source"`
	Pattern  string            `json:"pattern"`
	Position position.Position `json:"position"`
}

func encodeEnds(ends []position.Position) ([]byte, error) {
	saved := make([]savedEnd, len(ends))
	for i := range ends {
		saved[i] = savedEnd{ends[i].Source, ends[i].Pattern, ends[i]}
	}
	return json.Marshal(saved)
}

// encodeEndsBounded splits ends into one or more JSON array notes, each at most
// maxBytes long so every recovery note fits within the buffer record limit.
func encodeEndsBounded(ends []position.Position, maxBytes int) ([][]byte, error) {
	if maxBytes < 2 {
		return nil, fmt.Errorf("max note size %d is too small", maxBytes)
	}
	if len(ends) == 0 {
		return [][]byte{[]byte("[]")}, nil
	}
	var chunks [][]byte
	chunk := []byte{'['}
	for i := range ends {
		item, err := json.Marshal(savedEnd{ends[i].Source, ends[i].Pattern, ends[i]})
		if err != nil {
			return nil, err
		}
		if len(item)+2 > maxBytes {
			return nil, fmt.Errorf("read position of %q (%d bytes) exceeds max note size %d", ends[i].Path, len(item)+2, maxBytes)
		}
		extra := len(item)
		if len(chunk) > 1 {
			extra++
		}
		if len(chunk)+extra+1 > maxBytes {
			chunk = append(chunk, ']')
			chunks = append(chunks, chunk)
			chunk = []byte{'['}
		}
		if len(chunk) > 1 {
			chunk = append(chunk, ',')
		}
		chunk = append(chunk, item...)
	}
	chunk = append(chunk, ']')
	chunks = append(chunks, chunk)
	return chunks, nil
}

func decodeEnds(note []byte) ([]position.Position, error) {
	if len(note) == 0 {
		return nil, nil // entries of the first buffer format have none
	}
	var saved []savedEnd
	if err := json.Unmarshal(note, &saved); err != nil {
		return nil, err
	}
	ends := make([]position.Position, len(saved))
	for i := range saved {
		ends[i] = saved[i].Position
		ends[i].Source, ends[i].Pattern = saved[i].Source, saved[i].Pattern
	}
	return ends, nil
}

// lastEnds keeps the last position of each file.
func lastEnds(ends []position.Position) []position.Position {
	last, _ := lastEndsFromNotes([][]position.Position{ends})
	return last
}

// lastEndsFromNotes keeps the last position of each file across notes in order,
// and returns the index of the earliest note that still contributes a position.
func lastEndsFromNotes(noteEnds [][]position.Position) ([]position.Position, int) {
	type file struct {
		source, pattern string
		id              position.FileID
	}
	index := make(map[file]int)
	var last []position.Position
	var from []int
	for noteIdx, ends := range noteEnds {
		for i := range ends {
			end := &ends[i]
			key := file{end.Source, end.Pattern, end.File}
			if j, ok := index[key]; ok {
				last[j] = *end
				from[j] = noteIdx
				continue
			}
			index[key] = len(last)
			last = append(last, *end)
			from = append(from, noteIdx)
		}
	}
	if len(from) == 0 {
		return nil, -1
	}
	earliest := from[0]
	for _, idx := range from[1:] {
		if idx < earliest {
			earliest = idx
		}
	}
	return last, earliest
}
