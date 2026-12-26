package agent

import (
	"slices"
	"testing"

	"github.com/good-yellow-bee/blazelog/internal/position"
)

func TestLastEndsFromNotes_NeededNotes(t *testing.T) {
	end := func(inode uint64, offset int64) position.Position {
		return position.Position{Source: "app", File: position.FileID{Inode: inode}, Offset: offset}
	}
	last, needed := lastEndsFromNotes([][]position.Position{
		{end(1, 10)},
		{end(2, 10), end(3, 10)},
		{end(2, 20)},
		nil,
		{end(2, 30), end(3, 20)},
	})
	if want := []position.Position{end(1, 10), end(2, 30), end(3, 20)}; !slices.Equal(last, want) {
		t.Errorf("last = %+v, want %+v", last, want)
	}
	if want := []bool{true, false, false, false, true}; !slices.Equal(needed, want) {
		t.Errorf("needed = %v, want %v", needed, want)
	}
}
