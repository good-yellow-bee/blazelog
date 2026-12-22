package tailer

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/fsnotify/fsnotify"
)

// eventPause collects file events, so a busy directory does not cause a pass for each.
const eventPause = 10 * time.Millisecond

// MultiTailer watches multiple files matching glob patterns and emits lines
// from all of them.
type MultiTailer struct {
	patterns []string
	literal  bool // patterns are plain paths
	opts     *Options

	watcher *fsnotify.Watcher // only wakes the reader early; polling alone finds everything

	lines chan Line
	done  chan struct{}

	mu      sync.Mutex
	files   []string
	started bool
	closed  bool
	wg      sync.WaitGroup
}

// NewMultiTailer creates a new MultiTailer for the given patterns.
// Patterns can be file paths or glob patterns (e.g., "/var/log/*.log").
func NewMultiTailer(patterns []string, opts *Options) (*MultiTailer, error) {
	if opts == nil {
		opts = DefaultOptions()
	}
	if opts.closeAfter == 0 {
		opts.closeAfter = 10 * time.Minute
	}
	if opts.copyAfter == 0 {
		opts.copyAfter = 10 * time.Second
	}

	watcher, err := fsnotify.NewWatcher()
	if err != nil {
		return nil, fmt.Errorf("failed to create watcher: %w", err)
	}

	return &MultiTailer{
		patterns: patterns,
		opts:     opts,
		watcher:  watcher,
		lines:    make(chan Line, 100),
		done:     make(chan struct{}),
	}, nil
}

// Lines returns a channel that emits lines from all watched files.
func (mt *MultiTailer) Lines() <-chan Line {
	return mt.lines
}

// Start begins tailing all files matching the patterns.
// When Follow is false, reads existing content from the beginning.
// When Follow is true, starts from the end and follows new content.
// Files that appear later are read from their beginning. With Options.Positions, all this
// counts only for the first start of a source.
func (mt *MultiTailer) Start(ctx context.Context) error {
	return mt.start(ctx, mt.opts.Follow)
}

// StartFromBeginning begins tailing with the existing content of all files.
func (mt *MultiTailer) StartFromBeginning(ctx context.Context) error {
	return mt.start(ctx, false)
}

func (mt *MultiTailer) start(ctx context.Context, fromEnd bool) error {
	r := &reader{mt: mt, opts: mt.opts, ctx: ctx, reported: make(map[string]string), buf: make([]byte, tailLen+chunkLen)}
	if err := r.open(fromEnd); err != nil {
		r.close()
		return err
	}

	mt.mu.Lock()
	defer mt.mu.Unlock()
	if mt.closed || mt.started {
		r.close()
		return fmt.Errorf("tailer was already started or stopped")
	}
	mt.started = true
	mt.wg.Add(1)
	go func() {
		defer mt.wg.Done()
		defer close(mt.lines)
		defer r.close()
		mt.run(r)
	}()
	return nil
}

func (mt *MultiTailer) run(r *reader) {
	if !mt.opts.Follow {
		r.pass()
		r.finish()
		return
	}

	ticker := time.NewTicker(mt.opts.PollInterval)
	defer ticker.Stop()

	events, errs := mt.watcher.Events, mt.watcher.Errors
	watched := make(map[string]bool)
	for {
		mt.watchDirectories(r, watched)
		if !r.pass() {
			return
		}

		select {
		case <-r.ctx.Done():
			return
		case <-mt.done:
			return
		case <-ticker.C:
		case _, ok := <-events:
			if !ok {
				events = nil
			}
			time.Sleep(eventPause)
			for drained := false; !drained && events != nil; { // one pass covers them all
				select {
				case _, ok := <-events:
					drained = !ok
				default:
					drained = true
				}
			}
		case _, ok := <-errs: // events were lost: the next pass finds the changes
			if !ok {
				errs = nil
			}
		}
	}
}

// watchDirectories adds the directories of the patterns and files once they exist.
func (mt *MultiTailer) watchDirectories(r *reader, watched map[string]bool) {
	add := func(path string) {
		dir := filepath.Dir(path)
		if !watched[dir] && mt.watcher.Add(dir) == nil {
			watched[dir] = true
		}
	}
	for _, pattern := range mt.patterns {
		add(pattern)
	}
	for _, s := range r.streams {
		add(s.path)
	}
}

// Stop stops all tailers and cleans up resources.
func (mt *MultiTailer) Stop() {
	mt.mu.Lock()
	if mt.closed {
		mt.mu.Unlock()
		return
	}
	mt.closed = true
	started := mt.started
	mt.mu.Unlock()

	close(mt.done)
	mt.watcher.Close()
	mt.wg.Wait()
	if !started {
		close(mt.lines)
	}
}

// Files returns the list of files currently being tailed.
func (mt *MultiTailer) Files() []string {
	mt.mu.Lock()
	defer mt.mu.Unlock()
	return append([]string(nil), mt.files...)
}

func (mt *MultiTailer) setFiles(files []string) {
	mt.mu.Lock()
	defer mt.mu.Unlock()
	mt.files = files
}

// key names the patterns in the saved positions.
func (mt *MultiTailer) key() string {
	return strings.Join(mt.patterns, "\n")
}
