package tailer

import (
	"context"
	"encoding/json"
	"fmt"
	"hash/crc32"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/good-yellow-bee/blazelog/internal/position"
)

type logDir struct {
	t    *testing.T
	path string
}

func newLogDir(t *testing.T) *logDir {
	return &logDir{t: t, path: filepath.Join(t.TempDir(), "app.log")}
}

// add appends numbered lines from first to last to a file next to app.log.
func (d *logDir) add(name string, first, last int) {
	d.t.Helper()
	var text strings.Builder
	for n := first; n <= last; n++ {
		fmt.Fprintf(&text, "line %05d\n", n)
	}
	d.append(name, text.String())
}

func (d *logDir) append(name, text string) {
	d.t.Helper()
	f, err := os.OpenFile(d.file(name), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err == nil {
		_, err = f.WriteString(text)
		f.Close()
	}
	d.must(err)
}

func (d *logDir) file(name string) string { return filepath.Join(filepath.Dir(d.path), name) }

func (d *logDir) must(err error) {
	d.t.Helper()
	if err != nil {
		d.t.Fatal(err)
	}
}

func (d *logDir) rename(from, to string) {
	d.t.Helper()
	d.must(os.Rename(d.file(from), d.file(to)))
}

func (d *logDir) copy(from, to string) {
	d.t.Helper()
	data, err := os.ReadFile(d.file(from))
	d.must(err)
	d.must(os.WriteFile(d.file(to), data, 0o600))
}

// tail is a running MultiTailer that is fed by polling alone.
type tail struct {
	t  *testing.T
	mt *MultiTailer
}

func (d *logDir) tail(pattern string, fromEnd bool, change func(*Options)) *tail {
	d.t.Helper()
	opts := DefaultOptions()
	opts.MustExist = false
	opts.PollInterval = 20 * time.Millisecond
	if change != nil {
		change(opts)
	}
	if !filepath.IsAbs(pattern) {
		pattern = d.file(pattern)
	}
	mt, err := NewMultiTailer([]string{pattern}, opts)
	d.must(err)
	mt.watcher.Close() // no file events, as on a network mount
	d.must(mt.start(context.Background(), fromEnd))
	d.t.Cleanup(mt.Stop)
	return &tail{t: d.t, mt: mt}
}

func (l *tail) next(wait time.Duration) (Line, bool) {
	select {
	case line, ok := <-l.mt.Lines():
		return line, ok
	case <-time.After(wait):
		return Line{}, false
	}
}

// expect reads the numbered lines first to last, in order, and nothing else.
func (l *tail) expect(first, last int) (ends []position.Position) {
	l.t.Helper()
	for n := first; n <= last; n++ {
		ends = append(ends, l.expectText(fmt.Sprintf("line %05d", n)).Position)
	}
	l.expectNothing()
	return ends
}

func (l *tail) expectText(text string) Line {
	l.t.Helper()
	line, ok := l.next(20 * time.Second)
	if !ok || line.Err != nil || line.Text != text {
		l.t.Fatalf("got %q (error %v, any %v), want %q", line.Text, line.Err, ok, text)
	}
	return line
}

func (l *tail) expectNothing() {
	l.t.Helper()
	if line, ok := l.next(l.mt.opts.PollInterval + 150*time.Millisecond); ok {
		l.t.Fatalf("unexpected line %q (error %v)", line.Text, line.Err)
	}
}

func TestRotationReadsOldFileToItsEnd(t *testing.T) {
	t.Parallel()
	d := newLogDir(t)
	d.add("app.log", 1, 100)
	l := d.tail("app.log", false, nil)
	l.expect(1, 100)

	d.rename("app.log", "app.log.1")
	d.add("app.log.1", 101, 120)
	d.add("app.log", 121, 130)
	l.expect(101, 130)
	d.add("app.log.1", 131, 131) // a program that never reopened its log
	l.expect(131, 131)
}

func TestRotationToSmallerSameAndLargerFile(t *testing.T) {
	t.Parallel()
	for _, size := range []int{5, 10, 50} {
		d := newLogDir(t)
		d.add("app.log", 1, 10)
		l := d.tail("app.log", false, nil)
		l.expect(1, 10)
		d.rename("app.log", "app.log.1")
		d.add("app.log", 11, 10+size)
		l.expect(11, 10+size)
	}
}

func TestTwoRotationsBetweenChecks(t *testing.T) {
	t.Parallel()
	d := newLogDir(t)
	d.add("app.log.9", 900, 910) // there before the start: not ours
	yesterday := time.Now().Add(-24 * time.Hour)
	d.must(os.Chtimes(d.file("app.log.9"), yesterday, yesterday))
	d.add("app.log", 1, 10)
	l := d.tail("app.log", false, func(o *Options) { o.PollInterval = 300 * time.Millisecond })
	l.expect(1, 10)

	d.rename("app.log", "app.log.2")
	d.add("app.log.1", 11, 20)
	d.add("app.log", 21, 30)
	l.expect(11, 30)
}

func TestOldArchiveOfNewLogIsNotRead(t *testing.T) {
	t.Parallel()
	for _, pattern := range []string{"app.log", "*.log"} {
		d := newLogDir(t)
		d.add("app.log.1", 1, 10) // the log itself was not created again yet
		time.Sleep(20 * time.Millisecond)
		l := d.tail(pattern, true, nil)
		d.add("app.log", 11, 20)
		l.expect(11, 20)
	}
}

func TestCopytruncate(t *testing.T) {
	t.Parallel()
	for name, size := range map[string]int{"less": 50, "same": 100, "more": 150} {
		t.Run(name, func(t *testing.T) {
			d := newLogDir(t)
			d.add("app.log", 1, 100)
			l := d.tail("app.log", false, nil)
			l.expect(1, 100)
			d.must(os.Truncate(d.path, 0))
			d.add("app.log", 101, 100+size)
			l.expect(101, 100+size)
		})
	}
}

func TestCopytruncateReadsRestFromCopy(t *testing.T) {
	t.Parallel()
	for _, pattern := range []string{"app.log", "app.log*"} {
		d := newLogDir(t)
		d.add("app.log", 1, 100)
		l := d.tail(pattern, false, func(o *Options) { o.PollInterval = 300 * time.Millisecond })
		l.expect(1, 100)
		d.add("app.log", 101, 20000)
		d.copy("app.log", "app.log.1")
		d.must(os.Truncate(d.path, 0))
		d.add("app.log", 20001, 20100)
		l.expect(101, 20100)
	}
}

func TestReplacedContentGetsNewIdentity(t *testing.T) {
	t.Parallel()
	d := newLogDir(t)
	d.append("app.log", "header\nfirst\n")
	l := d.tail("app.log", false, nil)
	l.expectText("header")
	before := l.expectText("first").Position
	d.must(os.Truncate(d.path, 0))
	d.append("app.log", "header\nother\n")
	l.expectText("header")
	if after := l.expectText("other").Position; after.Key() == before.Key() {
		t.Errorf("both contents give the key %s", after.Key())
	}
}

func TestZeroBytesAfterTruncateAreSkipped(t *testing.T) {
	t.Parallel()
	d := newLogDir(t)
	d.add("app.log", 1, 10)
	l := d.tail("app.log", false, nil)
	l.expect(1, 10)
	d.must(os.Truncate(d.path, 0))
	d.must(os.Truncate(d.path, 110)) // the program goes on writing at its old offset
	d.add("app.log", 11, 12)
	l.expect(11, 12)
}

func TestMissingFileIsReportedAndRead(t *testing.T) {
	t.Parallel()
	d := newLogDir(t)
	l := d.tail("later/app.log", true, nil)
	line, ok := l.next(5 * time.Second)
	if !ok || line.Err == nil || !strings.Contains(line.Err.Error(), "waiting") {
		t.Fatalf("missing file not reported: %+v", line)
	}
	l.expectNothing() // once is enough

	d.must(os.Mkdir(d.file("later"), 0o700))
	d.add("later/app.log", 1, 5)
	var got []string
	for len(got) < 5 {
		line, ok := l.next(5 * time.Second)
		if !ok {
			t.Fatalf("got only %v", got)
		}
		if line.Err == nil {
			got = append(got, line.Text)
		}
	}
	if got[0] != "line 00001" || got[4] != "line 00005" {
		t.Errorf("got %v", got)
	}
}

func TestDailyFiles(t *testing.T) {
	t.Parallel()
	d := newLogDir(t)
	d.add("shop-2026-01-01.log", 1, 5)
	d.append("shop-2025-12-31.log.gz", "not text\n")
	l := d.tail("shop-*", true, nil)
	d.add("shop-2026-01-01.log", 6, 10)
	l.expect(6, 10)
	d.add("shop-2026-01-02.log", 11, 20)
	l.expect(11, 20)
	if files := l.mt.Files(); len(files) != 2 {
		t.Errorf("files: %v", files)
	}
}

func TestUnreadableFileDoesNotStopOthers(t *testing.T) {
	t.Parallel()
	if os.Getuid() == 0 {
		t.Skip("root reads everything")
	}
	d := newLogDir(t)
	d.add("a.log", 1, 5)
	d.must(os.Chmod(d.file("a.log"), 0))
	d.add("b.log", 6, 10)
	l := d.tail("*.log", false, nil)
	texts, problems := 0, 0
	for texts < 5 {
		line, ok := l.next(5 * time.Second)
		if !ok {
			t.Fatal("the readable file was not read")
		}
		if line.Err != nil {
			problems++
		} else {
			texts++
		}
	}
	line, ok := l.next(150 * time.Millisecond)
	if ok && line.Err != nil {
		problems++
	}
	if problems != 1 {
		t.Errorf("%d reports, want 1", problems)
	}
	d.must(os.Chmod(d.file("a.log"), 0o600))
	if line, _ := l.next(5 * time.Second); line.Err == nil {
		t.Errorf("want a note that the file can be read, got %q", line.Text)
	}
	l.expect(1, 5)
}

func TestLongAndUnfinishedLines(t *testing.T) {
	t.Parallel()
	d := newLogDir(t)
	d.append("app.log", strings.Repeat("x", 3*chunkLen)+"\nshort\r\nunfinished")
	l := d.tail("app.log", false, func(o *Options) {
		o.MaxLineBytes = 1000
		o.PartialAfter = 200 * time.Millisecond
		o.QuietAfter = 50 * time.Millisecond
	})
	long, _ := l.next(5 * time.Second)
	if len(long.Text) != 1000 || long.Cut != 3*chunkLen-1000 {
		t.Errorf("long line: %d bytes kept, %d cut", len(long.Text), long.Cut)
	}
	l.expectText("short")
	started := time.Now()
	if line, _ := l.next(5 * time.Second); line.Text != "unfinished" || !line.Partial {
		t.Errorf("want the unfinished line marked, got %+v", line)
	}
	if waited := time.Since(started); waited < 100*time.Millisecond {
		t.Errorf("unfinished line came after %v", waited)
	}
	if line, _ := l.next(time.Second); !line.Quiet {
		t.Errorf("want a quiet mark, got %+v", line)
	}
	l.expectNothing()
}

// restart runs a tailer until the line numbered last, commits it and stops.
func (d *logDir) restart(pattern string, fromEnd bool, first, last int) {
	d.t.Helper()
	store, err := position.Open(d.file("positions.json"))
	d.must(err)
	l := d.tail(pattern, fromEnd, func(o *Options) { o.Positions, o.Source = store, "test" })
	if last >= first {
		d.must(store.Commit(l.expect(first, last)...))
	} else {
		l.expectNothing()
	}
	l.mt.Stop()
}

func TestFirstStart(t *testing.T) {
	t.Parallel()
	d := newLogDir(t)
	d.add("app.log", 1, 10)
	d.restart("app.log", true, 1, 0)
	d.add("app.log", 11, 20) // while off, and nothing was ever committed
	d.restart("app.log", true, 11, 20)

	d = newLogDir(t)
	d.add("app.log", 1, 10)
	d.restart("app.log", false, 1, 10)
	d.restart("app.log", false, 1, 0)
}

func TestRestartAfterRotation(t *testing.T) {
	t.Parallel()
	for _, pattern := range []string{"app.log", "app.log*"} {
		for name, change := range map[string]func(d *logDir){
			"nothing": func(d *logDir) { d.add("app.log", 11, 40) },
			"rename": func(d *logDir) {
				d.add("app.log", 11, 20)
				d.rename("app.log", "app.log.1")
				d.add("app.log", 21, 40)
			},
			"rename to a date": func(d *logDir) {
				d.add("app.log", 11, 20)
				d.rename("app.log", "app.log-20260102")
				d.add("app.log", 21, 40)
			},
			"rename twice": func(d *logDir) {
				d.add("app.log", 11, 20)
				d.rename("app.log", "app.log.2")
				d.add("app.log.1", 21, 30)
				d.add("app.log", 31, 40)
			},
			"copytruncate": func(d *logDir) {
				d.add("app.log", 11, 20)
				d.copy("app.log", "app.log.1")
				d.must(os.Truncate(d.path, 0))
				d.add("app.log", 21, 40)
			},
			"new device": func(d *logDir) { // as after a reboot or on a restored volume
				d.add("app.log", 11, 40)
				d.copy("app.log", "copy")
				d.rename("copy", "app.log")
			},
		} {
			t.Run(pattern+" "+name, func(t *testing.T) {
				d := newLogDir(t)
				d.add("app.log", 1, 5)
				d.restart(pattern, true, 1, 0)
				d.add("app.log", 6, 10)
				d.restart(pattern, true, 6, 10)
				change(d)
				d.restart(pattern, true, 11, 40)
				d.restart(pattern, true, 1, 0)
			})
		}
	}
}

func TestRestartAfterRotationBehindLink(t *testing.T) {
	t.Parallel()
	d := newLogDir(t)
	d.add("app.log", 1, 10)
	d.must(os.Mkdir(d.file("links"), 0o700))
	d.must(os.Symlink(d.path, d.file("links/current")))
	d.restart("links/current", false, 1, 10)
	d.add("app.log", 11, 20)
	d.rename("app.log", "app.log.1")
	d.add("app.log", 21, 30)
	d.restart("links/current", false, 11, 30)
}

func TestPositionsOfGoneFilesAreForgotten(t *testing.T) {
	t.Parallel()
	d := newLogDir(t)
	d.add("app.log", 1, 10)
	d.restart("app.log", false, 1, 10)
	d.rename("app.log", "app.log.1")
	d.add("app.log", 11, 20)
	d.restart("app.log", false, 11, 20)
	d.must(os.Remove(d.file("app.log.1")))
	d.restart("app.log", false, 1, 0)

	store, err := position.Open(d.file("positions.json"))
	d.must(err)
	if files, _ := store.Files("test", d.path); len(files) != 1 {
		t.Errorf("saved positions: %+v", files)
	}
}

// away moves the files of the log to another directory and returns what brings them back.
func (d *logDir) away(names ...string) (back func()) {
	d.t.Helper()
	d.must(os.MkdirAll(d.file("away"), 0o700))
	for _, name := range names {
		d.rename(name, "away/"+name)
	}
	return func() {
		d.t.Helper()
		for _, name := range names {
			d.rename("away/"+name, name)
		}
	}
}

func TestFilesOutOfReachAtStartAreNotReadAgain(t *testing.T) {
	t.Parallel()
	for _, running := range []bool{false, true} {
		for _, pattern := range []string{"app.log", "app.log*"} {
			t.Run(fmt.Sprintf("%s back while running %v", pattern, running), func(t *testing.T) {
				d := newLogDir(t)
				d.add("app.log", 1, 10)
				d.restart(pattern, false, 1, 10)
				d.rename("app.log", "app.log.1")
				d.add("app.log", 11, 20)
				d.restart(pattern, false, 11, 20)

				back := d.away("app.log.1", "app.log") // as on a disk that is mounted late
				store, err := position.Open(d.file("positions.json"))
				d.must(err)
				l := d.tail(pattern, false, func(o *Options) { o.Positions, o.Source = store, "test" })
				if line, _ := l.next(5 * time.Second); line.Err == nil {
					t.Errorf("missing file not reported: %+v", line)
				}
				if running {
					back()
					d.add("app.log", 21, 30)
					for n := 21; n <= 30; {
						line, ok := l.next(5 * time.Second)
						if !ok || line.Err == nil && line.Text != fmt.Sprintf("line %05d", n) {
							t.Fatalf("got %q (any %v), want line %d", line.Text, ok, n)
						}
						if line.Err == nil {
							n++
						}
					}
					l.expectNothing()
					return
				}
				l.mt.Stop()
				back()
				d.add("app.log", 21, 30)
				d.restart(pattern, false, 21, 30)
			})
		}
	}
}

func TestFileSavedAnewIsNotReadAgain(t *testing.T) {
	t.Parallel()
	d := newLogDir(t)
	d.add("app.log", 1, 100)
	l := d.tail("app.log", false, nil)
	l.expect(1, 100)
	d.copy("app.log", "copy")
	d.add("copy", 101, 110)
	d.rename("copy", "app.log")
	l.expect(101, 110)
}

func TestSlowCopyIsNotRead(t *testing.T) {
	t.Parallel()
	d := newLogDir(t)
	d.add("app.log", 1, 100)
	l := d.tail("app.log*", false, func(o *Options) { o.copyAfter = 500 * time.Millisecond })
	l.expect(1, 100)
	for n := 1; n <= 96; n += 5 { // in all longer than copyAfter
		d.add("app.log.1", n, n+4)
		time.Sleep(50 * time.Millisecond)
	}
	d.must(os.Truncate(d.path, 0))
	d.add("app.log", 101, 110)
	l.expect(101, 110)
}

// A closed file may be deleted, and its inode given to the next new file.
func TestReusedInodeOfClosedFile(t *testing.T) {
	t.Parallel()
	closeSoon := func(o *Options) { o.closeAfter = 50 * time.Millisecond }

	t.Run("copy", func(t *testing.T) {
		d := newLogDir(t)
		d.add("app.log.1", 1, 10)
		time.Sleep(20 * time.Millisecond) // the older file is read first
		d.add("app.log", 11, 20)
		l := d.tail("app.log*", false, closeSoon)
		l.expect(1, 20)
		d.must(os.Truncate(d.file("app.log.1"), 0))
		d.add("app.log.1", 11, 20)
		l.expectNothing()
	})
	t.Run("other log", func(t *testing.T) {
		d := newLogDir(t)
		d.add("b.log", 1, 10)
		l := d.tail("*.log", false, closeSoon)
		l.expect(1, 10)
		d.rename("b.log", "a.log")
		d.must(os.Truncate(d.file("a.log"), 0))
		d.add("a.log", 11, 11)
		if line := l.expectText("line 00011"); line.FilePath != d.file("a.log") {
			t.Errorf("line of a.log came as one of %s", line.FilePath)
		}
	})
}

// store makes a tailer save positions, and collect commits what it emits.
func (d *logDir) store() (*position.Store, func(*Options)) {
	d.t.Helper()
	store, err := position.Open(filepath.Join(d.t.TempDir(), "positions.json"))
	d.must(err)
	return store, func(o *Options) { o.Positions, o.Source = store, "test" }
}

// collect commits the numbered lines first to last, whatever problems are reported between
// them, and expects no other line. It returns the reports.
func (l *tail) collect(store *position.Store, first, last int) (reports []string) {
	l.t.Helper()
	for n := first; ; {
		wait := 20 * time.Second
		if n > last {
			wait = 200 * time.Millisecond
		}
		line, ok := l.next(wait)
		if line.Err != nil {
			if reports = append(reports, line.Err.Error()); len(reports) > 20 {
				l.t.Fatalf("too many reports: %q", reports)
			}
			continue
		}
		if !ok && n > last {
			return reports
		}
		if !ok || n > last || line.Text != fmt.Sprintf("line %05d", n) {
			l.t.Fatalf("got %q (any %v), want line %d of %d to %d, reports %q", line.Text, ok, n, first, last, reports)
		}
		if store != nil {
			if err := store.Commit(line.Position); err != nil {
				l.t.Fatal(err)
			}
		}
		n++
	}
}

func skipAsRoot(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root reads everything")
	}
}

// deny takes the rights to a file or directory away until the returned function is called.
func (d *logDir) deny(name string, mode os.FileMode) (allow func()) {
	d.t.Helper()
	info, err := os.Stat(d.file(name))
	d.must(err)
	d.must(os.Chmod(d.file(name), mode))
	allow = func() { d.must(os.Chmod(d.file(name), info.Mode())) }
	d.t.Cleanup(func() { _ = os.Chmod(d.file(name), info.Mode()) })
	return allow
}

func TestUnreadableAtRestartIsNotForgotten(t *testing.T) {
	t.Parallel()
	skipAsRoot(t)
	for _, name := range []string{"app.log", "app.log.1"} {
		t.Run(name, func(t *testing.T) {
			d := newLogDir(t)
			store, options := d.store()
			d.add("app.log", 1, 10)
			l := d.tail("app.log", false, options)
			l.collect(store, 1, 10)
			d.rename("app.log", "app.log.1")
			d.add("app.log", 11, 20)
			l.collect(store, 11, 20)
			l.mt.Stop()

			d.add(name, 21, 21)
			allow := d.deny(name, 0)
			l = d.tail("app.log", true, options)
			if reports := l.collect(store, 1, 0); len(reports) == 0 {
				t.Error("nothing reported")
			}
			l.mt.Stop()
			allow()
			l = d.tail("app.log", true, options)
			l.collect(store, 21, 21)
		})
	}
}

func TestDirectoryThatCannotBeListed(t *testing.T) {
	t.Parallel()
	skipAsRoot(t)
	d := newLogDir(t)
	d.path = d.file("logs/app.log")
	d.must(os.Mkdir(filepath.Dir(d.path), 0o700))
	d.add("app.log", 1, 10)
	l := d.tail("app.log", false, func(o *Options) { o.PollInterval, o.copyAfter = 300*time.Millisecond, time.Second })
	l.expect(1, 10)

	d.add("app.log", 11, 20)
	d.copy("app.log", "app.log.1")
	d.must(os.Truncate(d.path, 0))
	allow := d.deny("", 0o300)
	time.Sleep(rotationAfter + time.Second)
	allow()
	if reports := l.collect(nil, 11, 20); len(reports) == 0 {
		t.Error("nothing reported")
	}
}

func TestUnreadableDirectoryOfPatternIsReported(t *testing.T) {
	t.Parallel()
	skipAsRoot(t)
	d := newLogDir(t)
	d.must(os.Mkdir(d.file("a"), 0o700))
	d.must(os.Mkdir(d.file("b"), 0o700))
	d.add("a/x.log", 1, 5)
	d.add("b/x.log", 6, 10)
	allow := d.deny("b", 0)
	l := d.tail("*/*.log", false, nil)
	if reports := l.collect(nil, 1, 5); len(reports) != 1 || !strings.Contains(reports[0], "permission denied") {
		t.Errorf("reports: %q", reports)
	}
	allow()
	l.collect(nil, 6, 10)
}

func TestUnreadableAtFirstStartIsNotReadFromBeginning(t *testing.T) {
	t.Parallel()
	skipAsRoot(t)
	for _, restart := range []bool{false, true} {
		d := newLogDir(t)
		store, options := d.store()
		d.add("app.log.1", 1, 10)
		yesterday := time.Now().Add(-24 * time.Hour)
		d.must(os.Chtimes(d.file("app.log.1"), yesterday, yesterday))
		d.add("app.log", 11, 20)
		allow := d.deny("app.log", 0o200)
		l := d.tail("app.log", true, options)
		l.collect(store, 1, 0)
		if restart {
			l.mt.Stop()
			l = d.tail("app.log", true, options)
			l.collect(store, 1, 0)
		}
		d.add("app.log", 21, 30)
		allow()
		l.collect(store, 21, 30)
	}
}

func TestFileWithTwoNamesIsReadOnce(t *testing.T) {
	t.Parallel()
	d := newLogDir(t)
	d.add("app.log", 1, 10)
	d.must(os.Symlink(d.path, d.file("latest.log")))
	l := d.tail("*.log", false, nil)
	l.expect(1, 10)
	d.add("app.log", 11, 20)
	l.expect(11, 20)
}

func TestReturnedFileIsNotGoneAnymore(t *testing.T) {
	t.Parallel()
	for _, running := range []bool{false, true} {
		d := newLogDir(t)
		store, options := d.store()
		d.add("app.log", 1, 10)
		l := d.tail("app.log", false, options)
		l.collect(store, 1, 10)
		l.mt.Stop()

		back := d.away("app.log")
		l = d.tail("app.log", false, options)
		l.collect(store, 1, 0)
		if !running {
			l.mt.Stop()
		}
		back()
		if !running {
			l = d.tail("app.log", false, options)
		}
		l.collect(store, 1, 0)
		if files, _ := store.Files("test", d.path); len(files) != 1 || !files[0].Gone.IsZero() {
			t.Errorf("running %v: positions %+v", running, files)
		}
	}
}

func TestCopyOverwrittenByNextCopy(t *testing.T) {
	t.Parallel()
	d := newLogDir(t)
	d.add("app.log", 1, 10)
	l := d.tail("app.log*", false, nil)
	l.expect(1, 10)
	d.copy("app.log", "app.log.1")
	l.expectNothing()
	d.add("app.log", 11, 11) // after the copy, so it no longer holds all that was read
	l.expect(11, 11)
	d.must(os.Truncate(d.path, 0))
	d.add("app.log", 12, 20)
	l.expect(12, 20)
	d.copy("app.log", "app.log.1")
	l.expectNothing()
}

func TestLateLinesInCopyOfReplacedContent(t *testing.T) {
	t.Parallel()
	d := newLogDir(t)
	store, options := d.store()
	d.add("app.log", 1, 10)
	l := d.tail("app.log*", false, options)
	l.collect(store, 1, 10)
	d.must(os.Truncate(d.path, 0))
	l.collect(store, 1, 0)
	d.append("app.log.1", "") // its copy appears late, and goes on growing
	l.collect(store, 1, 0)
	d.add("app.log.1", 1, 10)
	l.collect(store, 1, 0)
	d.add("app.log.1", 11, 15)
	l.collect(store, 11, 15)
}

func TestBackupCopyIsNotReadAfterRestart(t *testing.T) {
	t.Parallel()
	d := newLogDir(t)
	store, options := d.store()
	soon := func(o *Options) { options(o); o.copyAfter = 100 * time.Millisecond }
	d.add("app.log", 1, 10)
	l := d.tail("app.log*", false, soon)
	l.collect(store, 1, 10)
	d.copy("app.log", "app.log.bak")
	d.add("app.log", 11, 20)
	l.collect(store, 11, 20)
	l.mt.Stop()
	l = d.tail("app.log*", false, soon)
	time.Sleep(300 * time.Millisecond)
	l.collect(store, 1, 0)
}

func TestFailedReadBeforeFileIsGone(t *testing.T) {
	t.Parallel()
	d := newLogDir(t)
	d.append("app.log", "line 00001\nunfinished")
	r := d.reader("app.log")
	r.opts.QuietAfter = time.Hour
	r.pass()
	r.streams[0].f.Close() // as a stale handle on a network mount
	d.must(os.Remove(d.path))
	r.pass()
	r.pass()
	if got, want := r.texts(), []string{"line 00001", "unfinished", "quiet"}; !slices.Equal(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestArchiveCopyIsNeverRead(t *testing.T) {
	t.Parallel()
	d := newLogDir(t)
	l := d.tail("app.log*", false, func(o *Options) { o.copyAfter = 200 * time.Millisecond })
	d.add("app.log", 1, 100)
	l.collect(nil, 1, 100)
	d.copy("app.log", "app.log.1")
	time.Sleep(time.Second)
	l.expectNothing()
	d.must(os.Truncate(d.path, 0))
	d.add("app.log", 101, 110)
	l.expect(101, 110)
	time.Sleep(time.Second)
	l.expectNothing()
}

func TestSameHeaderAfterRestart(t *testing.T) {
	t.Parallel()
	d := newLogDir(t)
	store, options := d.store()
	run := func(want ...string) {
		t.Helper()
		l := d.tail("app.log", false, options)
		for _, text := range want {
			d.must(store.Commit(l.expectText(text).Position))
		}
		l.expectNothing()
		l.mt.Stop()
	}
	d.append("app.log", "header\nfirst\nsecond\nthird\n")
	run("header", "first", "second", "third")
	d.copy("app.log", "app.log.1")
	d.must(os.Truncate(d.path, 0))
	d.append("app.log", "header\nother\n")
	run("header", "other")
	run()
}

func TestClosedRotatedFileGrows(t *testing.T) {
	t.Parallel()
	d := newLogDir(t)
	d.add("app.log", 1, 10)
	l := d.tail("app.log", false, func(o *Options) { o.closeAfter = 50 * time.Millisecond })
	l.expect(1, 10)
	d.rename("app.log", "app.log.1")
	d.add("app.log", 11, 20)
	l.expect(11, 20)
	time.Sleep(200 * time.Millisecond)
	d.rename("app.log.1", "app.log.2")
	d.add("app.log.2", 21, 25)
	l.expect(21, 25)
}

func TestCopyThatAppearsLate(t *testing.T) {
	t.Parallel()
	d := newLogDir(t)
	d.add("app.log", 1, 100)
	l := d.tail("app.log", false, nil)
	l.expect(1, 100)
	d.add("hidden", 1, 120)
	d.must(os.Truncate(d.path, 0))
	d.add("app.log", 121, 125)
	l.expect(121, 125)
	d.rename("hidden", "app.log.1")
	l.expect(101, 120)
}

func TestLogCreatedAndRotatedWhileOff(t *testing.T) {
	t.Parallel()
	d := newLogDir(t)
	store, options := d.store()
	l := d.tail("app.log", true, options)
	l.expectNothing()
	l.mt.Stop()
	d.add("app.log.1", 1, 10)
	time.Sleep(20 * time.Millisecond)
	d.add("app.log", 11, 20)
	l = d.tail("app.log", true, options)
	l.collect(store, 1, 20)
}

func TestFirstStartRightAfterRotation(t *testing.T) {
	t.Parallel()
	d := newLogDir(t)
	d.add("app.log", 1, 10)
	time.Sleep(20 * time.Millisecond)
	d.add("app.log.1", 11, 20) // written late, so it is newer
	l := d.tail("app.log", true, nil)
	d.rename("app.log.1", "app.log.2")
	d.rename("app.log", "app.log.1")
	d.add("app.log", 21, 30)
	l.expect(21, 30)
}

func TestUnfinishedLineOfReplacedContent(t *testing.T) {
	t.Parallel()
	d := newLogDir(t)
	d.append("app.log", "line 00001\nunfinished")
	l := d.tail("app.log", false, nil)
	l.expect(1, 1)
	d.must(os.Truncate(d.path, 0))
	d.add("app.log", 2, 3)
	l.expect(2, 3)
	l.expectText("unfinished")
	l.expectNothing()
}

func TestUnreadableAtFirstStartAndReplaced(t *testing.T) {
	t.Parallel()
	skipAsRoot(t)
	d := newLogDir(t)
	store, options := d.store()
	d.add("app.log", 1, 10)
	allow := d.deny("app.log", 0o200)
	l := d.tail("app.log", true, options)
	l.collect(store, 1, 0)
	d.add("app.log", 11, 12)
	allow()
	d.rename("app.log", "app.log.1")
	d.add("app.log", 13, 40) // longer than the first file was
	got := l.numbers(store, 30)
	slices.Sort(got)
	for i, n := range got {
		if n != 11+i {
			t.Fatalf("got lines %v, want 11 to 40", got)
		}
	}
}

func TestFilesBetweenDirectoriesOfPattern(t *testing.T) {
	t.Parallel()
	d := newLogDir(t)
	d.must(os.Mkdir(d.file("shop"), 0o700))
	d.add("shop/x.log", 1, 5)
	d.append("readme", "not a directory\n")
	l := d.tail("*/x.log", false, nil)
	l.expect(1, 5)
}

func TestCutInsideCharacter(t *testing.T) {
	t.Parallel()
	d := newLogDir(t)
	d.append("app.log", strings.Repeat("ż", 100)+"\n")
	l := d.tail("app.log", false, func(o *Options) { o.MaxLineBytes = 51 })
	if line := l.expectText(strings.Repeat("ż", 25)); line.Cut != 150 {
		t.Errorf("%d bytes left out, want 150", line.Cut)
	}
}

// numbers commits and returns the numbers of the next lines.
func (l *tail) numbers(store *position.Store, count int) (got []int) {
	l.t.Helper()
	for len(got) < count {
		line, ok := l.next(20 * time.Second)
		if !ok {
			l.t.Fatalf("got only %v", got)
		}
		if line.Err != nil {
			continue
		}
		var n int
		if _, err := fmt.Sscanf(line.Text, "line %05d", &n); err != nil {
			l.t.Fatalf("got %q", line.Text)
		}
		(&logDir{t: l.t}).must(store.Commit(line.Position))
		got = append(got, n)
	}
	return got
}

func TestOldUnreadableArchiveDoesNotKeepPositions(t *testing.T) {
	t.Parallel()
	skipAsRoot(t)
	d := newLogDir(t)
	store, options := d.store()
	d.add("app.log.5", 1, 1)
	yesterday := time.Now().Add(-24 * time.Hour)
	d.must(os.Chtimes(d.file("app.log.5"), yesterday, yesterday))
	d.deny("app.log.5", 0)
	d.add("app.log", 1, 10)
	l := d.tail("app.log", false, options)
	l.collect(store, 1, 10)
	l.mt.Stop()
	d.must(os.Remove(d.path))
	d.add("app.log", 11, 20)
	l = d.tail("app.log", false, options)
	if reports := l.collect(store, 11, 20); !strings.Contains(strings.Join(reports, "\n"), "is gone") {
		t.Errorf("reports: %q", reports)
	}
	l.mt.Stop()
	d.tail("app.log", false, options).collect(store, 1, 0)
	if files, _ := store.Files("test", d.path); len(files) != 1 {
		t.Errorf("saved positions: %+v", files)
	}
}

func TestUnreachableLogIsReportedOnce(t *testing.T) {
	t.Parallel()
	skipAsRoot(t)
	d := newLogDir(t)
	d.must(os.Mkdir(d.file("closed"), 0o700))
	d.add("closed/app.log", 1, 5)
	d.deny("closed", 0o600)
	l := d.tail("closed/app.log", false, nil)
	time.Sleep(missingAfter + 200*time.Millisecond)
	if reports := l.collect(nil, 1, 0); len(reports) != 1 || !strings.Contains(reports[0], "permission denied") {
		t.Errorf("%d reports, first %q", len(reports), reports[:1])
	}
}

func TestUnreadableRotatedFileIsReadLater(t *testing.T) {
	t.Parallel()
	skipAsRoot(t)
	d := newLogDir(t)
	d.add("app.log", 1, 10)
	r := d.reader("app.log")
	r.collect(1, 10)
	d.rename("app.log", "app.log.2") // both rotations between two looks
	d.add("app.log.1", 11, 20)
	allow := d.deny("app.log.1", 0)
	d.add("app.log", 21, 30)
	r.collect(21, 30)
	time.Sleep(rotationAfter + 100*time.Millisecond)
	r.collect(1, 0)
	allow()
	r.collect(11, 20)
}

func TestCopyOverwrittenWithUnreadLines(t *testing.T) {
	t.Parallel()
	d := newLogDir(t)
	d.add("app.log", 1, 10)
	r := d.reader("app.log*")
	r.collect(1, 10)
	d.copy("app.log", "app.log.1")
	r.collect(1, 0)
	d.must(os.Remove(d.path))
	r.collect(1, 0)
	d.must(os.Truncate(d.file("app.log.1"), 0))
	d.add("app.log.1", 11, 15)
	r.collect(11, 15)
}

func TestFileWithSameHeaderIsNoCopy(t *testing.T) {
	t.Parallel()
	d := newLogDir(t)
	d.add("app.log", 0, 50)
	r := d.reader("app.log*")
	r.collect(0, 50)
	d.add("app.log.1", 0, 0)
	r.collect(1, 0)
	d.add("app.log.1", 51, 60)
	r.opts.copyAfter = 0
	r.pass() // finds that it grew
	r.pass()
	if got := r.texts(); len(got) != 11 || got[1] != "line 00051" {
		t.Errorf("got %q", got)
	}
}

func TestClosedFileInDirectoryThatCannotBeListed(t *testing.T) {
	t.Parallel()
	skipAsRoot(t)
	d := newLogDir(t)
	d.path = d.file("logs/app.log")
	d.must(os.Mkdir(filepath.Dir(d.path), 0o700))
	d.add("app.log", 1, 10)
	r := d.reader("app.log")
	r.collect(1, 10)
	d.rename("app.log", "app.log.1")
	d.add("app.log", 11, 20)
	r.collect(11, 20)
	r.opts.closeAfter = 0
	r.collect(1, 0) // closes both
	d.rename("app.log.1", "app.log.2")
	allow := d.deny("", 0o300)
	r.collect(1, 0)
	allow()
	d.add("app.log.2", 21, 25)
	r.collect(21, 25)
}

func TestPruneKeepsPositionsOfUnreadableFiles(t *testing.T) {
	t.Parallel()
	skipAsRoot(t)
	d := newLogDir(t)
	store, options := d.store()
	d.add("app.log", 1, 10)
	l := d.tail("app.log", false, options)
	l.collect(store, 1, 10)
	d.rename("app.log", "app.log.1")
	d.add("app.log", 11, 20)
	l.collect(store, 11, 20)
	l.mt.Stop()

	r := d.reader("app.log")
	r.opts.Positions, r.opts.Source = store, "test"
	d.deny("app.log.1", 0)
	for range 3 {
		r.prune()
	}
	if files, _ := store.Files("test", d.path); len(files) != 2 || !files[0].Gone.IsZero() || !files[1].Gone.IsZero() {
		t.Errorf("positions: %+v", files)
	}
}

// looker is a reader whose passes the test makes itself, so none falls between two changes.
type looker struct {
	*reader
	t *testing.T
}

func (d *logDir) reader(pattern string) *looker {
	d.t.Helper()
	opts := DefaultOptions()
	mt, err := NewMultiTailer([]string{d.file(pattern)}, opts)
	d.must(err)
	mt.lines = make(chan Line, 1000)
	r := &reader{mt: mt, opts: opts, ctx: context.Background(), reported: make(map[string]string), buf: make([]byte, tailLen+chunkLen)}
	d.must(r.open(false))
	d.t.Cleanup(func() { r.close(); mt.Stop() })
	return &looker{r, d.t}
}

// texts returns the lines read so far.
func (r *looker) texts() (got []string) {
	for len(r.mt.lines) > 0 {
		if line := <-r.mt.lines; line.Quiet {
			got = append(got, "quiet")
		} else if line.Err == nil {
			got = append(got, line.Text)
		}
	}
	return got
}

// collect makes two passes and expects the numbered lines first to last.
func (r *looker) collect(first, last int) {
	r.t.Helper()
	r.pass()
	r.pass()
	var want []string
	for n := first; n <= last; n++ {
		want = append(want, fmt.Sprintf("line %05d", n))
	}
	if got := r.texts(); !slices.Equal(got, want) {
		r.t.Fatalf("got %q, want lines %d to %d", got, first, last)
	}
}

func TestCopyOfReturnedFile(t *testing.T) {
	t.Parallel()
	skipAsRoot(t)
	for _, first := range []int{1, 10} {
		d := newLogDir(t)
		store, options := d.store()
		d.add("app.log", 1, first)
		l := d.tail("app.log", false, options)
		l.collect(store, 1, first)
		l.mt.Stop()
		allow := d.deny("app.log", 0)
		l = d.tail("app.log", false, options)
		l.collect(store, 1, 0)
		allow()
		l.collect(store, 1, 0)
		d.add("app.log", first+1, 15)
		l.collect(store, first+1, 15)
		d.copy("app.log", "app.log.1")
		d.must(os.Truncate(d.path, 0))
		d.add("app.log", 16, 20)
		l.collect(store, 16, 20)
	}
}

func TestOldArchiveAfterUnreadableFirstStart(t *testing.T) {
	t.Parallel()
	skipAsRoot(t)
	d := newLogDir(t)
	store, options := d.store()
	d.add("app.log.1", 900, 910)
	yesterday := time.Now().Add(-24 * time.Hour)
	d.must(os.Chtimes(d.file("app.log.1"), yesterday, yesterday))
	d.add("app.log", 1, 10)
	allow := d.deny("app.log", 0)
	l := d.tail("app.log", false, options)
	l.collect(store, 1, 0)
	l.mt.Stop()
	allow()
	d.tail("app.log", false, options).collect(store, 1, 10)
}

func TestOldArchiveAfterLateFirstFile(t *testing.T) {
	t.Parallel()
	d := newLogDir(t)
	store, options := d.store()
	d.add("app.log.1", 900, 903)
	yesterday := time.Now().Add(-24 * time.Hour)
	d.must(os.Chtimes(d.file("app.log.1"), yesterday, yesterday))
	l := d.tail("app.log", false, options)
	l.collect(store, 1, 0)
	d.add("app.log", 1, 10)
	l.collect(store, 1, 10)
	l.mt.Stop()
	d.tail("app.log", false, options).collect(store, 1, 0)
}

func TestUnreadableAtFirstStartAndReplacedBeforeRestart(t *testing.T) {
	t.Parallel()
	skipAsRoot(t)
	d := newLogDir(t)
	store, options := d.store()
	d.add("app.log", 1, 10)
	d.deny("app.log", 0o200)
	l := d.tail("app.log", true, options)
	l.collect(store, 1, 0)
	d.add("app.log", 11, 12)
	d.rename("app.log", "app.log.1")
	d.add("app.log", 13, 20)
	l.collect(store, 13, 20)
	l.mt.Stop()
	d.must(os.Chmod(d.file("app.log.1"), 0o600))
	d.tail("app.log", true, options).collect(store, 11, 12)
}

func TestNoteIsOnlyForItsFile(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, path string
		inode      func(inode uint64) uint64
		first      int
	}{
		{"same file", "app.log", func(inode uint64) uint64 { return inode }, 6},
		{"inode not known", "app.log", func(uint64) uint64 { return 0 }, 6},
		{"inode used again", "shop.log", func(inode uint64) uint64 { return inode }, 1},
		{"other file", "app.log", func(inode uint64) uint64 { return inode + 1 }, 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			d := newLogDir(t)
			store, options := d.store()
			d.add("app.log", 1, 10)
			f, info, err := openFile(d.path)
			d.must(err)
			defer f.Close()
			device, inode, err := position.Inode(f)
			d.must(err)
			note := position.Position{Path: d.file(c.path), Offset: info.Size() / 2, Seen: info.ModTime()}
			note.File.Device, note.File.Inode = device, c.inode(inode)
			d.must(store.Begin("test", d.file("*.log"), []position.Position{note}))
			d.tail("*.log", true, options).collect(store, c.first, 10)
		})
	}
}

func TestDirectoryThatCannotBeEnteredIsReportedOnce(t *testing.T) {
	t.Parallel()
	skipAsRoot(t)
	d := newLogDir(t)
	d.path = d.file("logs/app.log")
	d.must(os.Mkdir(d.file(""), 0o700))
	d.add("app.log.1", 1, 5)
	d.add("app.log", 6, 10)
	l := d.tail("app.log*", false, nil)
	store, _ := d.store()
	l.numbers(store, 10)
	d.deny("", 0o600)
	l.collect(nil, 1, 0) // fails when reports do not end
}

func TestCopyThatCannotBeReadMayBeOne(t *testing.T) {
	t.Parallel()
	d := newLogDir(t)
	d.add("app.log", 11, 20)
	d.add("app.log.1", 1, 10)
	r := d.reader("app.log")
	f, info, err := openFile(d.file("app.log.1"))
	d.must(err)
	f.Close() // reading fails
	c := newStream(d.file("app.log.1"), f, info)
	p := position.Position{Path: d.path, File: position.FileID{Head: "x", HeadLen: 5}}
	if !r.hasCopy([]*stream{c}, &p) {
		t.Error("taken for no copy")
	}
}

func TestUnreadableArchiveOlderThanFirstStart(t *testing.T) {
	t.Parallel()
	skipAsRoot(t)
	d := newLogDir(t)
	store, options := d.store()
	d.add("app.log", 1, 10)
	yesterday := time.Now().Add(-24 * time.Hour)
	d.must(os.Chtimes(d.path, yesterday, yesterday))
	allow := d.deny("app.log", 0)
	l := d.tail("app.log*", false, options)
	l.collect(store, 1, 0)
	allow()
	l.collect(store, 1, 10)
	d.rename("app.log", "app.log.1")
	d.add("app.log", 11, 20)
	l.collect(store, 11, 20)
	allow = d.deny("app.log.1", 0)
	for range 2 {
		l.mt.Stop()
		l = d.tail("app.log*", false, options)
		l.collect(store, 1, 0)
	}
	allow()
	l.collect(store, 1, 0)
}

func TestUnreadableAtFirstStartAndEmptied(t *testing.T) {
	t.Parallel()
	skipAsRoot(t)
	d := newLogDir(t)
	store, options := d.store()
	d.add("app.log", 1, 10)
	allow := d.deny("app.log", 0o200)
	l := d.tail("app.log", true, options)
	l.collect(store, 1, 0)
	d.must(os.Truncate(d.path, 0))
	allow()
	d.add("app.log", 11, 15)
	l.collect(store, 11, 15)
}

func TestDirectoryThatCannotBeListedAtRestart(t *testing.T) {
	t.Parallel()
	skipAsRoot(t)
	d := newLogDir(t)
	store, options := d.store()
	d.path = d.file("logs/app.log")
	d.must(os.Mkdir(filepath.Dir(d.path), 0o700))
	d.add("app.log", 1, 10)
	l := d.tail("app.log", false, options)
	l.collect(store, 1, 10)
	d.rename("app.log", "app.log.1")
	d.add("app.log", 11, 20)
	l.collect(store, 11, 20)
	l.mt.Stop()
	d.deny("", 0o300)
	l = d.tail("app.log", false, options)
	l.collect(store, 1, 0)
	if files, _ := store.Files("test", d.path); len(files) != 2 || !files[0].Gone.IsZero() || !files[1].Gone.IsZero() {
		t.Errorf("positions: %+v", files)
	}
}

func TestTruncatedWhileDirectoryCannotBeListed(t *testing.T) {
	t.Parallel()
	skipAsRoot(t)
	d := newLogDir(t)
	d.path = d.file("logs/app.log")
	d.must(os.Mkdir(filepath.Dir(d.path), 0o700))
	d.add("app.log", 1, 10)
	r := d.reader("app.log")
	r.collect(1, 10)
	d.add("app.log", 11, 20)
	d.copy("app.log", "app.log.1")
	r.discover() // finds the copy, then the file is emptied before it is read
	d.must(os.Truncate(d.path, 0))
	allow := d.deny("", 0o300)
	r.pass()
	allow()
	r.pass()
	r.collect(11, 20)
}

func TestLargestKnownCopyIsUsed(t *testing.T) {
	t.Parallel()
	skipAsRoot(t)
	d := newLogDir(t)
	d.path = d.file("logs/app.log")
	d.must(os.Mkdir(filepath.Dir(d.path), 0o700))
	d.add("app.log", 1, 10)
	r := d.reader("app.log")
	r.collect(1, 10)
	d.copy("app.log", "app.log.bak")
	d.add("app.log", 11, 20)
	d.copy("app.log", "app.log.1")
	r.discover()
	d.must(os.Truncate(d.path, 0))
	allow := d.deny("", 0o300)
	r.pass()
	allow()
	r.pass()
	r.collect(11, 20)
}

func TestIsRotated(t *testing.T) {
	t.Parallel()
	for name, want := range map[string]bool{
		"app.log.1": true, "app.log-20260102": true, "app-20260102.log": true, "app.log.old": true,
		"app-2026-01-02.log": true, "app.log": false, "app.log.1.gz": false, "app-2.log": false,
		"app-error.log": false, "other.log.1": false, "app.logs": false,
	} {
		if got := isRotated("/var/log/app.log", name); got != want {
			t.Errorf("isRotated(%q) = %v", name, got)
		}
	}
	if !slices.ContainsFunc([]string{"x.gz", "x.zst"}, compressedName.MatchString) {
		t.Error("compressed names not recognized")
	}
}

func BenchmarkReaderDiscover(b *testing.B) {
	for _, n := range []int{1, 100, 1000} {
		b.Run(fmt.Sprintf("files=%d", n), func(b *testing.B) {
			dir := b.TempDir()
			for i := range n {
				path := filepath.Join(dir, fmt.Sprintf("f%04d.log", i))
				if err := os.WriteFile(path, []byte("line\n"), 0o600); err != nil {
					b.Fatal(err)
				}
			}
			opts := DefaultOptions()
			opts.Follow = true
			mt, err := NewMultiTailer([]string{filepath.Join(dir, "*.log")}, opts)
			if err != nil {
				b.Fatal(err)
			}
			r := &reader{
				mt:       mt,
				opts:     opts,
				reported: make(map[string]string),
			}
			if err := r.open(true); err != nil {
				b.Fatal(err)
			}
			defer r.close()
			b.ResetTimer()
			for range b.N {
				r.discover()
			}
		})
	}
}

func TestNewWildcardFileCreatedAndRotatedWhileOff(t *testing.T) {
	t.Parallel()
	d := newLogDir(t)
	d.add("old.log.1", 90, 95)
	d.add("a.log", 1, 1)
	d.restart("*.log", true, 1, 0)

	d.add("b.log", 2, 3)
	d.rename("b.log", "b.log.1")
	d.restart("*.log", true, 2, 3)
	d.restart("*.log", true, 1, 0)
}

func TestNewWildcardFileRotatedWhileOffWithUncleanPattern(t *testing.T) {
	t.Parallel()
	for name, pattern := range map[string]string{
		"double slash": "//*.log",
		"dot":          "/./*.log",
		"parent":       "/sub/../*.log",
	} {
		t.Run(name, func(t *testing.T) {
			d := newLogDir(t)
			d.must(os.Mkdir(d.file("sub"), 0o700))
			pattern := filepath.Dir(d.path) + pattern
			d.add("old.log.1", 90, 95)
			d.add("future.log.1", 96, 98)
			future := time.Now().Add(2 * time.Hour)
			d.must(os.Chtimes(d.file("future.log.1"), future, future))
			d.add("a.log", 1, 1)
			d.restart(pattern, true, 1, 0)

			d.add("b.log", 2, 3)
			d.rename("b.log", "b.log.1")
			d.restart(pattern, true, 2, 3)
			d.add("a.log", 4, 5)
			d.add("future.log", 6, 7)
			d.restart(pattern, true, 4, 7)
			d.restart(pattern, true, 1, 0)
		})
	}
}

func TestFirstStartDoesNotImportArchiveDatedInTheFuture(t *testing.T) {
	t.Parallel()
	d := newLogDir(t)
	store, options := d.store()
	d.add("future.log.1", 96, 98)
	future := time.Now().Add(2 * time.Hour)
	d.must(os.Chtimes(d.file("future.log.1"), future, future))
	l := d.tail("*.log", true, options)
	l.expectNothing()
	d.add("future.log", 1, 5)
	l.collect(store, 1, 5)
	l.mt.Stop()

	d.add("future.log", 6, 10)
	l = d.tail("*.log", true, options)
	l.collect(store, 6, 10)
}

func TestCandidatesSkipsUnrelatedSiblings(t *testing.T) {
	t.Parallel()
	skipAsRoot(t)
	d := newLogDir(t)
	d.add("app.log", 1, 5)
	for i := range 10 {
		name := fmt.Sprintf("unrelated-%d.txt", i)
		d.add(name, 1, 2)
		d.deny(name, 0)
	}

	r := d.reader("app.log")
	r.collect(1, 5)
	saved := []position.Position{r.streams[0].mark()}
	saved[0].Path = d.file("app.log")
	saved[0].File = r.streams[0].id
	matched, _ := r.match()

	cands, hidden := r.candidates(saved, matched)
	defer closeAll(cands)
	if len(cands) != 1 {
		t.Fatalf("got %d candidates, want 1", len(cands))
	}
	if len(hidden) != 0 {
		t.Fatalf("got %d hidden unrelated files, want 0", len(hidden))
	}
}

func TestFirstStartBeginningDuringCopytruncateReadsOnce(t *testing.T) {
	t.Parallel()
	d := newLogDir(t)
	d.add("app.log.2", 100, 105)
	d.add("app.log", 1, 10)
	d.copy("app.log", "app.log.1")
	r := d.reader("app.log*")

	r.pass()
	got := make(map[int]int)
	for _, text := range r.texts() {
		var n int
		if _, err := fmt.Sscanf(text, "line %d", &n); err != nil {
			t.Fatalf("unexpected line %q: %v", text, err)
		}
		got[n]++
	}
	for n := 1; n <= 10; n++ {
		if got[n] != 1 {
			t.Errorf("line %d seen %d times, want 1", n, got[n])
		}
	}
	for n := 100; n <= 105; n++ {
		if got[n] != 1 {
			t.Errorf("control archive line %d seen %d times, want 1", n, got[n])
		}
	}

	d.must(os.Truncate(d.file("app.log"), 0))
	d.add("app.log", 11, 11)
	r.collect(11, 11)
}

func TestFirstStartBeginningTruncatedBeforeFirstPassPreservesArchive(t *testing.T) {
	t.Parallel()
	d := newLogDir(t)
	d.add("app.log", 1, 10)
	d.copy("app.log", "app.log.1")
	r := d.reader("app.log*")

	// Truncate the live file after open() but before the first pass().
	d.must(os.Truncate(d.file("app.log"), 0))
	r.collect(1, 10)
}

func TestWildcardSymlinkOutsideDirWarnsOnce(t *testing.T) {
	t.Parallel()
	d := newLogDir(t)
	outside := t.TempDir()
	outsideFile := filepath.Join(outside, "other.log")
	d.must(os.WriteFile(outsideFile, []byte("line 00001\nline 00002\n"), 0o600))
	d.must(os.Symlink(outsideFile, d.file("link.log")))

	subDir := d.file("sub")
	d.must(os.MkdirAll(subDir, 0o700))
	insideFile := filepath.Join(subDir, "inside.log")
	d.must(os.WriteFile(insideFile, []byte("line 00003\n"), 0o600))
	d.must(os.Symlink(insideFile, d.file("inlink.log")))

	r := d.reader("*.log")
	r.pass()
	r.pass()

	var warnings, lines int
	for len(r.mt.lines) > 0 {
		line := <-r.mt.lines
		if line.Err != nil {
			if strings.Contains(line.Err.Error(), "outside") {
				warnings++
			}
			continue
		}
		if !line.Quiet {
			lines++
		}
	}
	if warnings != 1 {
		t.Fatalf("got %d outside-directory warnings, want 1", warnings)
	}
	if lines != 3 {
		t.Fatalf("got %d lines read, want 3 (symlink reading must not be blocked)", lines)
	}
}

func TestUpgradeWildcardSourceDoesNotImportPreExistingArchives(t *testing.T) {
	t.Parallel()
	d := newLogDir(t)
	d.add("a.log", 1, 2)
	d.add("b.log.1", 90, 95)

	twoHoursAgo := time.Now().Add(-2 * time.Hour).Truncate(time.Second)
	oneHourAgo := time.Now().Add(-1 * time.Hour).Truncate(time.Second)
	d.must(os.Chtimes(d.file("a.log"), twoHoursAgo, twoHoursAgo))
	d.must(os.Chtimes(d.file("b.log.1"), oneHourAgo, oneHourAgo))

	// Write a legacy positions.json without archive_since: only a.log is recorded.
	// Also include a pre-existing archive dated in the future to verify clock-skew safety.
	d.add("future.log.1", 96, 98)
	futureTime := time.Now().Add(2 * time.Hour).Truncate(time.Second)
	d.must(os.Chtimes(d.file("future.log.1"), futureTime, futureTime))
	f, info, err := openFile(d.file("a.log"))
	d.must(err)
	defer f.Close()
	dev, ino, err := position.Inode(f)
	d.must(err)
	data, err := os.ReadFile(d.file("a.log"))
	d.must(err)
	firstNL := slices.Index(data, '\n')
	head := data[:firstNL+1]
	tail := data
	if len(tail) > tailLen {
		tail = tail[len(tail)-tailLen:]
	}
	legacy := map[string]any{
		"version": 1,
		"sources": []map[string]any{
			{
				"name":    "test",
				"pattern": d.file("*.log"),
				"files": []position.Position{
					{
						File:    position.FileID{Device: dev, Inode: ino, Head: hashHead(head), HeadLen: len(head)},
						Path:    d.file("a.log"),
						Offset:  info.Size(),
						Tail:    crc32.Checksum(tail, castagnoli),
						TailLen: len(tail),
						Seen:    info.ModTime(),
					},
				},
			},
		},
	}
	raw, err := json.Marshal(legacy)
	d.must(err)
	posPath := filepath.Join(t.TempDir(), "positions.json")
	d.must(os.WriteFile(posPath, raw, 0o600))

	// First restart after upgrade must not import pre-existing b.log.1 and must
	// persist a source-level baseline for subsequent restarts.
	store, err := position.Open(posPath)
	d.must(err)
	l := d.tail("*.log", true, func(o *Options) {
		o.Positions = store
		o.Source = "test"
	})
	l.expectNothing()
	l.mt.Stop()

	// After migration, a new file created and rotated while stopped is imported,
	// while the historical b.log.1 remains ignored.
	d.add("c.log", 20, 22)
	d.rename("c.log", "c.log.1")
	store2, err := position.Open(posPath)
	d.must(err)
	l2 := d.tail("*.log", true, func(o *Options) {
		o.Positions = store2
		o.Source = "test"
	})
	l2.collect(store2, 20, 22)

	// Creating b.log after restart must not pull in its historical pre-start b.log.1.
	d.add("b.log", 30, 31)
	l2.collect(store2, 30, 31)
	l2.mt.Stop()
}

func TestInitialCopyWithIncompleteFirstLine(t *testing.T) {
	t.Parallel()
	t.Run("truncated_before_first_pass", func(t *testing.T) {
		d := newLogDir(t)
		d.append("app.log", "unfinished first line")
		d.copy("app.log", "app.log.1")

		r := d.reader("app.log*")
		r.opts.PartialAfter = 50 * time.Millisecond

		d.must(os.Truncate(d.file("app.log"), 0))
		r.pass()
		time.Sleep(80 * time.Millisecond)
		r.pass()

		if got := r.texts(); !slices.Equal(got, []string{"unfinished first line"}) {
			t.Fatalf("got %q, want [\"unfinished first line\"]", got)
		}
	})

	t.Run("truncated_after_first_pass_before_partial_after", func(t *testing.T) {
		d := newLogDir(t)
		d.append("app.log", "unfinished first line")
		d.copy("app.log", "app.log.1")

		r := d.reader("app.log*")
		r.opts.PartialAfter = 50 * time.Millisecond

		r.pass()
		d.must(os.Truncate(d.file("app.log"), 0))
		r.pass()
		time.Sleep(80 * time.Millisecond)
		r.pass()

		if got := r.texts(); !slices.Equal(got, []string{"unfinished first line"}) {
			t.Fatalf("got %q, want [\"unfinished first line\"]", got)
		}
	})

	t.Run("completed_in_live_file_emits_once", func(t *testing.T) {
		d := newLogDir(t)
		d.append("app.log", "unfinished ")
		d.copy("app.log", "app.log.2")
		d.append("app.log", "first")
		d.copy("app.log", "app.log.1")

		r := d.reader("app.log*")
		r.opts.PartialAfter = 50 * time.Millisecond
		d.append("app.log", " line\n")
		r.pass()
		time.Sleep(80 * time.Millisecond)
		r.pass()

		if got := r.texts(); !slices.Equal(got, []string{"unfinished first line"}) {
			t.Fatalf("got %q, want [\"unfinished first line\"]", got)
		}
	})
}

func TestWildcardRestartWithManyHistoricalArchivesScansDirectoryOnce(t *testing.T) {
	// Not parallel: wraps package-level readDirFunc to count directory scans.
	d := newLogDir(t)
	yesterday := time.Now().Add(-24 * time.Hour)
	for i := range 1000 {
		name := fmt.Sprintf("old-%04d.log.1", i)
		d.add(name, 1, 1)
		d.must(os.Chtimes(d.file(name), yesterday, yesterday))
	}
	for i := range 50 {
		d.add(fmt.Sprintf("live-%02d.log", i), 1, 1)
	}

	posPath := filepath.Join(t.TempDir(), "positions.json")
	store, err := position.Open(posPath)
	d.must(err)
	openReader := func(s *position.Store) *reader {
		opts := DefaultOptions()
		opts.Positions = s
		opts.Source = "test"
		mt, err := NewMultiTailer([]string{d.file("*.log")}, opts)
		d.must(err)
		mt.lines = make(chan Line, 2000)
		r := &reader{mt: mt, opts: opts, ctx: context.Background(), reported: make(map[string]string), buf: make([]byte, tailLen+chunkLen)}
		d.must(r.open(true))
		return r
	}

	r1 := openReader(store)
	r1.close()
	r1.mt.Stop()

	if saved, _ := store.Files("test", d.file("*.log")); len(saved) != 50 {
		t.Fatalf("saved positions = %d, want 50 (no per-archive path notes)", len(saved))
	}

	// Create a new file and rotate it while stopped.
	time.Sleep(20 * time.Millisecond)
	d.add("fresh.log", 7, 8)
	d.rename("fresh.log", "fresh.log.1")

	store2, err := position.Open(posPath)
	d.must(err)
	r2 := openReader(store2)
	defer func() { r2.close(); r2.mt.Stop() }()

	if len(r2.rotations) != 50 {
		t.Fatalf("got %d rotation watches after restart, want 50", len(r2.rotations))
	}

	dirScans := 0
	origReadDir := readDirFunc
	t.Cleanup(func() { readDirFunc = origReadDir })
	readDirFunc = func(name string) ([]fs.DirEntry, error) {
		dirScans++
		return origReadDir(name)
	}

	missed := r2.missedFiles()
	if dirScans != 1 {
		t.Fatalf("missedFiles performed %d directory scans, want 1", dirScans)
	}
	if len(missed) != 1 || missed[0].at != d.file("fresh.log.1") {
		t.Fatalf("missedFiles = %+v, want only fresh.log.1", missed)
	}
}

func TestLateCopyAfterQuietPartial(t *testing.T) {
	d := newLogDir(t)
	d.append("app.log", "unfinished")
	r := d.reader("app.log*")
	r.opts.QuietAfter = time.Nanosecond
	r.opts.PartialAfter = time.Nanosecond
	r.pass()
	s := r.streams[0]
	s.lastData = time.Now().Add(-time.Hour)
	r.quiet(s)
	if got := r.texts(); !slices.Equal(got, []string{"unfinished", "quiet"}) {
		t.Fatalf("before flush: %q", got)
	}
	d.must(os.Truncate(d.path, 0))
	r.pass()
	if len(r.replaced) != 1 {
		t.Fatal("missing replacement")
	}
	r.replaced[0].since = time.Now().Add(-rotationAfter - time.Second)
	r.opts.copyAfter = time.Hour
	r.pass()
	select {
	case event := <-r.mt.lines:
		if !event.Quiet || !event.Retired || event.Position.File != s.id {
			t.Fatalf("final event: %+v", event)
		}
	default:
		t.Fatal("no final event")
	}
	d.append("app.log.1", "unfinished rest\nnext\n")
	r.pass()
	if len(r.mt.lines) < 2 {
		t.Fatalf("copy: %q", r.texts())
	}
	first, next := <-r.mt.lines, <-r.mt.lines
	if first.Text != " rest" || !first.Continued || next.Text != "next" || next.Continued {
		t.Fatalf("copy: %+v, %+v", first, next)
	}
}

func TestWildcardWithoutPositionsSkipsFutureDatedArchive(t *testing.T) {
	for _, tc := range []struct {
		name    string
		fromEnd bool
	}{
		{name: "fromEnd", fromEnd: true},
		{name: "fromStart", fromEnd: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := newLogDir(t)
			d.append("future.log.1", "future-old-line\n")
			futureTime := time.Now().Add(24 * time.Hour)
			d.must(os.Chtimes(d.file("future.log.1"), futureTime, futureTime))

			// Need an existing match so the initial open succeeds without error.
			d.append("live.log", "live-initial\n")

			opts := DefaultOptions()
			opts.Positions = nil
			mt, err := NewMultiTailer([]string{d.file("*.log")}, opts)
			d.must(err)
			mt.lines = make(chan Line, 64)
			r := &reader{mt: mt, opts: opts, ctx: context.Background(), reported: make(map[string]string), buf: make([]byte, tailLen+chunkLen)}
			d.must(r.open(tc.fromEnd))
			defer func() { r.close(); mt.Stop() }()

			drain := func() []string {
				var out []string
				for {
					select {
					case l := <-mt.lines:
						if l.Err == nil {
							out = append(out, l.Text)
						}
					default:
						return out
					}
				}
			}

			// Drain any initial lines from live.log.
			r.pass()
			_ = drain()

			// Create future.log and rotate it while tail is running.
			d.append("future.log", "future-new-line\n")
			r.pass()
			d.rename("future.log", "future.log.2")
			d.append("future.log", "future-after-rotate\n")
			r.pass()

			got := drain()
			if slices.Contains(got, "future-old-line") {
				t.Fatalf("emitted pre-existing future-dated archive line: %q", got)
			}
			for _, want := range []string{"future-new-line", "future-after-rotate"} {
				if !slices.Contains(got, want) {
					t.Fatalf("missing expected line %q in %q", want, got)
				}
			}
		})
	}
}
