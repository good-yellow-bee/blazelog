// Package tailer provides file tailing functionality with support for
// log rotation and glob pattern matching.
package tailer

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/good-yellow-bee/blazelog/internal/position"
)

// Line represents a single line read from a file.
type Line struct {
	Text     string    // The line content
	FilePath string    // The source file path
	Time     time.Time // When the line was read
	Err      error     // A problem with FilePath, or that it is solved; reading goes on

	// Cut is the number of bytes left out of Text because of Options.MaxLineBytes.
	Cut int64
	// Position is where reading goes on after this line.
	Position position.Position
	// Partial marks a line sent before its end: the next one of the file continues it.
	Partial bool
	// Continued marks text following an earlier partial, including a late rotation copy.
	Continued bool
	// Retired marks the final Quiet event for this stream.
	Retired bool
	// Quiet marks that nothing was added to the file for Options.QuietAfter. It has no text.
	Quiet bool
}

// Options contains options for configuring a Tailer.
type Options struct {
	// Follow indicates whether to continue watching for new lines.
	Follow bool
	// PollInterval is how often files are checked when no file events arrive.
	PollInterval time.Duration
	// MustExist indicates whether the file must exist at startup.
	MustExist bool

	// PartialAfter is how long a line may wait for its line end before it is emitted without one.
	PartialAfter time.Duration
	// QuietAfter makes a file that stays unchanged this long emit one Quiet line (0 = never).
	QuietAfter time.Duration
	// MaxLineBytes limits the text of one line; the rest is counted in Line.Cut (0 = no limit).
	MaxLineBytes int

	// Positions makes reading go on where Source left off before a restart (nil = off).
	Positions *position.Store
	// Source names the reader in Positions.
	Source string

	closeAfter time.Duration // a file this long without new data is closed, but still checked
	copyAfter  time.Duration // how long a file that does not grow may look like an unfinished copy, and copies of replaced contents are recognized
}

// DefaultOptions returns Options with sensible defaults.
func DefaultOptions() *Options {
	return &Options{
		Follow:       true,
		PollInterval: 250 * time.Millisecond,
		MustExist:    true,
		PartialAfter: 5 * time.Second,
	}
}

// Tailer watches a file and emits new lines as they're written.
type Tailer struct {
	filePath string
	multi    *MultiTailer
}

// NewTailer creates a new Tailer for the given file path.
func NewTailer(filePath string, opts *Options) (*Tailer, error) {
	if opts == nil {
		opts = DefaultOptions()
	}

	absPath, err := filepath.Abs(filePath)
	if err != nil {
		return nil, fmt.Errorf("failed to get absolute path: %w", err)
	}
	if opts.MustExist {
		f, err := os.Open(absPath)
		if err != nil {
			return nil, fmt.Errorf("failed to open file: %w", err)
		}
		f.Close()
	}

	multi, err := NewMultiTailer([]string{absPath}, opts)
	if err != nil {
		return nil, err
	}
	multi.literal = true
	return &Tailer{filePath: absPath, multi: multi}, nil
}

// Lines returns a channel that emits lines as they're read.
func (t *Tailer) Lines() <-chan Line {
	return t.multi.Lines()
}

// Start begins tailing the file with its existing content.
func (t *Tailer) Start(ctx context.Context) error {
	return t.multi.start(ctx, false)
}

// StartFromEnd begins tailing from the end of the file (skipping existing content).
func (t *Tailer) StartFromEnd(ctx context.Context) error {
	return t.multi.start(ctx, true)
}

// Stop stops the tailer.
func (t *Tailer) Stop() {
	t.multi.Stop()
}
