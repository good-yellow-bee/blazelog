package tailer

import (
	"context"
	"fmt"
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
	mt, err := NewMultiTailer([]string{d.file(pattern)}, opts)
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
	line, ok := l.next(5 * time.Second)
	if !ok || line.Err != nil || line.Text != text {
		l.t.Fatalf("got %q (error %v, any %v), want %q", line.Text, line.Err, ok, text)
	}
	return line
}

func (l *tail) expectNothing() {
	l.t.Helper()
	if line, ok := l.next(150 * time.Millisecond); ok {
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
	l.expectText("unfinished")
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
	l := d.tail("app.log*", false, func(o *Options) { o.copyAfter = 200 * time.Millisecond })
	l.expect(1, 100)
	for n := 1; n <= 96; n += 5 {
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
