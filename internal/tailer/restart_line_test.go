package tailer

import (
	"os"
	"testing"
	"time"

	"github.com/good-yellow-bee/blazelog/internal/position"
)

// stored tails app.log with saved positions.
func (d *logDir) stored(fromEnd bool, change func(*Options)) (*tail, *position.Store) {
	d.t.Helper()
	store, err := position.Open(d.file("positions.json"))
	d.must(err)
	return d.tail("app.log", fromEnd, func(o *Options) {
		o.Positions, o.Source, o.PartialAfter = store, "test", 50*time.Millisecond
		if change != nil {
			change(o)
		}
	}), store
}

// expectRest reads one line and tells whether it goes on a line begun before.
func (l *tail) expectRest(text string, continued bool) {
	l.t.Helper()
	if line := l.expectText(text); line.Continued != continued {
		l.t.Errorf("%q: Continued %v, want %v", text, line.Continued, continued)
	}
}

// commitAll runs a tailer over what app.log holds, commits the lines and stops.
func (d *logDir) commitAll(texts ...string) {
	d.t.Helper()
	l, store := d.stored(false, nil)
	for _, text := range texts {
		d.must(store.Commit(l.expectText(text).Position))
	}
	l.mt.Stop()
}

func TestRestartInTheMiddleOfALine(t *testing.T) {
	t.Parallel()
	for name, moved := range map[string]string{"same file": "app.log", "rotated while stopped": "app.log.1"} {
		t.Run(name, func(t *testing.T) {
			d := newLogDir(t)
			d.append("app.log", "first\nhalf ")
			d.commitAll("first", "half ")
			if moved != "app.log" {
				d.rename("app.log", moved)
			}
			d.append(moved, "rest\nnext\n")
			l, _ := d.stored(false, nil)
			l.expectRest("rest", true)
			l.expectRest("next", false)
		})
	}
}

func TestFirstStartAtTheEndInTheMiddleOfALine(t *testing.T) {
	t.Parallel()
	d := newLogDir(t)
	d.append("app.log", "first\nhalf ")
	l, _ := d.stored(true, nil)
	d.append("app.log", "rest\nnext\n")
	l.expectRest("rest", true)
	l.expectRest("next", false)
}

func TestRestartAtTheEndOfALine(t *testing.T) {
	t.Parallel()
	for name, before := range map[string]string{"newline": "first\n", "carriage return": "first\r\n"} {
		for start, fromEnd := range map[string]bool{"saved position": false, "first start": true} {
			t.Run(name+", "+start, func(t *testing.T) {
				d := newLogDir(t)
				d.append("app.log", before)
				if !fromEnd {
					d.commitAll("first")
				}
				l, _ := d.stored(fromEnd, nil)
				d.append("app.log", "next\n")
				l.expectRest("next", false)
			})
		}
	}
}

func TestRestartWithNothingBeforeTheLine(t *testing.T) {
	t.Parallel()
	for name, change := range map[string]func(d *logDir){
		"empty file": func(*logDir) {},
		"empty file with saved position": func(d *logDir) {
			store, err := position.Open(d.file("positions.json"))
			d.must(err)
			d.must(store.Commit(position.Position{Source: "test", Pattern: d.path, Path: d.path}))
		},
		"cut to zero while stopped": func(d *logDir) {
			d.append("app.log", "first\nhalf ")
			d.commitAll("first", "half ")
			d.must(os.Truncate(d.path, 0))
		},
	} {
		t.Run(name, func(t *testing.T) {
			d := newLogDir(t)
			d.append("app.log", "")
			change(d)
			l, _ := d.stored(true, nil)
			d.append("app.log", "next\n")
			// A file cut while stopped is reported first.
			line, _ := l.next(5 * time.Second)
			for line.Err != nil {
				line, _ = l.next(5 * time.Second)
			}
			if line.Text != "next" || line.Continued {
				t.Errorf("got %q, Continued %v", line.Text, line.Continued)
			}
		})
	}
}

func TestFileReadableAfterFirstStartInTheMiddleOfALine(t *testing.T) {
	t.Parallel()
	skipAsRoot(t)
	d := newLogDir(t)
	d.append("app.log", "first\nhalf ")
	allow := d.deny("app.log", 0)
	l, _ := d.stored(true, nil)
	if line, _ := l.next(5 * time.Second); line.Err == nil {
		t.Fatalf("want a report, got %q", line.Text)
	}
	allow()
	if line, _ := l.next(5 * time.Second); line.Err == nil {
		t.Fatalf("want a note that the file can be read, got %q", line.Text)
	}
	d.append("app.log", "rest\nnext\n")
	l.expectRest("rest", true)
	l.expectRest("next", false)
}

// A file that could not be read at the first start has sent nothing that would need retiring.
func TestStopAfterSkippingIntoALineSendsNoReport(t *testing.T) {
	t.Parallel()
	skipAsRoot(t)
	d := newLogDir(t)
	d.append("app.log", "first\nhalf ")
	allow := d.deny("app.log", 0)
	l, _ := d.stored(true, func(o *Options) { o.QuietAfter, o.closeAfter = 50*time.Millisecond, 100*time.Millisecond })
	if line, _ := l.next(5 * time.Second); line.Err == nil {
		t.Fatalf("want a report, got %q", line.Text)
	}
	allow()
	if line, _ := l.next(5 * time.Second); line.Err == nil {
		t.Fatalf("want a note that the file can be read, got %q", line.Text)
	}
	time.Sleep(300 * time.Millisecond) // closed for being quiet
	d.must(os.Remove(d.path))
	for {
		line, ok := l.next(time.Second)
		if !ok {
			return
		}
		if line.Err != nil && line.Err.Error() != d.path+": no such file yet, waiting for it" {
			t.Errorf("unexpected report %v", line.Err)
		}
	}
}
