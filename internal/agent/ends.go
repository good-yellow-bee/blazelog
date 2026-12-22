package agent

import (
	"encoding/json"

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
	for i, end := range ends {
		saved[i] = savedEnd{end.Source, end.Pattern, end}
	}
	return json.Marshal(saved)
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
	for i, s := range saved {
		ends[i] = s.Position
		ends[i].Source, ends[i].Pattern = s.Source, s.Pattern
	}
	return ends, nil
}

// lastEnds keeps the last position of each file.
func lastEnds(ends []position.Position) []position.Position {
	type file struct {
		source, pattern string
		id              position.FileID
	}
	index := make(map[file]int)
	var last []position.Position
	for _, end := range ends {
		key := file{end.Source, end.Pattern, end.File}
		if i, ok := index[key]; ok {
			last[i] = end
			continue
		}
		index[key] = len(last)
		last = append(last, end)
	}
	return last
}
