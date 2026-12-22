package agent

import (
	"context"
	"fmt"
	"io"
	"math/rand"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/good-yellow-bee/blazelog/internal/models"
	"github.com/good-yellow-bee/blazelog/internal/position"
)

var entryNumber = regexp.MustCompile(`entry (\d+) `)

// shop writes a log, rotates it, and checks what the collector commits.
type shop struct {
	t    *testing.T
	rnd  *rand.Rand
	path string // log file
	src  SourceConfig

	log     *os.File
	written int

	mu        sync.Mutex
	committed map[int]int
	places    map[int][]string // where each entry was read
	problems  []string

	stop func(kill bool)
}

func (s *shop) entry() string {
	n := s.written
	s.written++
	text := fmt.Sprintf("[2026-01-02T03:04:05.%06d+00:00] main.CRITICAL: entry %d failed [] []\n", n, n)
	if s.rnd.Intn(2) == 0 {
		for i := range 1 + s.rnd.Intn(6) {
			text += fmt.Sprintf("#%d /app/File.php(%d): call%d()\n", i, n, n)
		}
	}
	return text
}

func (s *shop) write(f *os.File, text string) {
	if _, err := f.WriteString(text); err != nil {
		s.t.Fatal(err)
	}
}

func (s *shop) reopenLog() {
	f, err := os.OpenFile(s.path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		s.t.Fatal(err)
	}
	s.log = f
}

// shift makes room for a new x.log.1.
func (s *shop) shift() {
	n := 1
	for ; ; n++ {
		if _, err := os.Stat(fmt.Sprintf("%s.%d", s.path, n)); err != nil {
			break
		}
	}
	for ; n > 1; n-- {
		if err := os.Rename(fmt.Sprintf("%s.%d", s.path, n-1), fmt.Sprintf("%s.%d", s.path, n)); err != nil {
			s.t.Fatal(err)
		}
	}
}

func (s *shop) rename() {
	s.shift()
	if err := os.Rename(s.path, s.path+".1"); err != nil {
		s.t.Fatal(err)
	}
	old := s.log
	for range s.rnd.Intn(3) { // the program goes on writing to the old file
		s.write(old, s.entry())
	}
	s.reopenLog()
	if s.rnd.Intn(2) == 0 {
		s.write(s.log, s.entry())
		s.write(old, s.entry())
	}
	old.Close()
}

func (s *shop) copytruncate() {
	s.shift()
	in, err := os.Open(s.path)
	if err != nil {
		s.t.Fatal(err)
	}
	defer in.Close()
	out, err := os.Create(s.path + ".1")
	if err != nil {
		s.t.Fatal(err)
	}
	defer out.Close()
	if _, err := io.Copy(out, in); err != nil {
		s.t.Fatal(err)
	}
	if err := s.log.Truncate(0); err != nil {
		s.t.Fatal(err)
	}
}

// deleteOldest removes the last rotated file once all of it is committed.
func (s *shop) deleteOldest() {
	archives, _ := filepath.Glob(s.path + ".*")
	if len(archives) == 0 {
		return
	}
	oldest := fmt.Sprintf("%s.%d", s.path, len(archives))
	data, err := os.ReadFile(oldest)
	if err != nil {
		s.t.Fatal(err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, m := range entryNumber.FindAllStringSubmatch(string(data), -1) {
		var n int
		fmt.Sscan(m[1], &n)
		if s.committed[n] == 0 {
			return
		}
	}
	if err := os.Remove(oldest); err != nil {
		s.t.Fatal(err)
	}
}

// start runs a collector whose entries are stored and committed in batches.
func (s *shop) start() {
	store, err := position.Open(filepath.Join(filepath.Dir(s.path), "positions.json"))
	if err != nil {
		s.t.Fatal(err)
	}
	c, err := NewCollector(&s.src, nil, store)
	if err != nil {
		s.t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	if err := c.Start(ctx); err != nil {
		s.t.Fatal(err)
	}

	size := 1 + s.rnd.Intn(40)
	killed := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		var batch []*models.LogEntry
		ticker := time.NewTicker(20 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-killed:
				return
			case <-ticker.C:
				s.commit(store, batch)
				batch = nil
			case e, ok := <-c.Entries():
				if !ok {
					s.commit(store, batch)
					return
				}
				if batch = append(batch, e); len(batch) >= size {
					s.commit(store, batch)
					batch = nil
				}
			}
		}
	}()
	s.stop = func(kill bool) {
		if kill {
			close(killed)
			<-done
		}
		cancel()
		c.Stop()
		<-done
	}
}

func (s *shop) commit(store *position.Store, batch []*models.LogEntry) {
	if len(batch) == 0 {
		return
	}
	var ends []position.Position
	for _, e := range batch {
		ends = append(ends, *e.Position)
	}
	err := store.Commit(ends...)

	s.mu.Lock()
	defer s.mu.Unlock()
	if err != nil {
		s.problems = append(s.problems, err.Error())
	}
	for _, e := range batch {
		var n int
		m := entryNumber.FindStringSubmatch(e.Message)
		if m == nil {
			s.problems = append(s.problems, fmt.Sprintf("broken entry %q", e.Raw))
			continue
		}
		fmt.Sscan(m[1], &n)
		s.committed[n]++
		s.places[n] = append(s.places[n], time.Now().Format("05.000 ")+e.FilePath+" "+e.Position.Key())
		for _, frame := range strings.Split(e.Raw, "\n")[1:] {
			if !strings.HasSuffix(frame, fmt.Sprintf(" call%d()", n)) {
				s.problems = append(s.problems, fmt.Sprintf("entry %d holds %q", n, frame))
			}
		}
	}
}

func (s *shop) missing() (lost, doubled []int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for n := range s.written {
		switch s.committed[n] {
		case 0:
			lost = append(lost, n)
		case 1:
		default:
			doubled = append(doubled, n)
		}
	}
	return lost, doubled
}

// newShop returns a shop with an empty log. Its collector is not started yet.
func newShop(t *testing.T, pattern string, seed int64) *shop {
	dir := t.TempDir()
	s := &shop{
		t: t, rnd: rand.New(rand.NewSource(seed)), path: filepath.Join(dir, "x.log"),
		src:       SourceConfig{Name: "shop", Type: "magento", Path: filepath.Join(dir, pattern), Follow: true},
		committed: make(map[int]int), places: make(map[int][]string),
	}
	s.reopenLog()
	return s
}

// wait returns when everything written is committed, or nothing arrives anymore: a slow
// disk makes commits slow.
func (s *shop) wait() {
	left, progress := s.written+1, time.Now()
	for left > 0 && time.Since(progress) < 10*time.Second {
		if lost, _ := s.missing(); len(lost) < left {
			left, progress = len(lost), time.Now()
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// finish stops the shop and checks that every entry was committed once and whole.
func (s *shop) finish() {
	s.wait()
	time.Sleep(300 * time.Millisecond) // anything sent twice would come now
	s.stop(false)
	s.log.Close()

	lost, doubled := s.missing()
	s.t.Logf("%d entries written, %d lost, %d doubled", s.written, len(lost), len(doubled))
	for _, n := range doubled {
		s.t.Logf("entry %d: %v", n, s.places[n])
	}
	if len(lost)+len(doubled)+len(s.problems) > 0 {
		s.t.Errorf("lost %v, doubled %v, problems %v", lost, doubled, s.problems)
	}
}

func TestCollectorRandomised(t *testing.T) {
	for _, pattern := range []string{"x.log", "x.log*", "*.log"} {
		t.Run(pattern, func(t *testing.T) {
			t.Parallel()
			seed := time.Now().UnixNano()
			t.Logf("seed %d", seed)
			testRandomised(t, pattern, seed, 300)
		})
	}
}

func testRandomised(t *testing.T, pattern string, seed int64, rounds int) {
	s := newShop(t, pattern, seed)
	s.start()
	running := true
	counts := map[string]int{}
	var trace strings.Builder

	for range rounds {
		action := []string{"write", "write", "write", "split", "rename", "copytruncate", "stop", "kill", "delete"}[s.rnd.Intn(9)]
		counts[action]++
		fmt.Fprintf(&trace, "%s %s from %d\n", time.Now().Format("05.000"), action, s.written)
		switch action {
		case "write":
			for range 1 + s.rnd.Intn(50) {
				s.write(s.log, s.entry())
			}
		case "split":
			text := s.entry()
			cut := s.rnd.Intn(len(text))
			s.write(s.log, text[:cut])
			time.Sleep(time.Duration(s.rnd.Intn(60)) * time.Millisecond)
			s.write(s.log, text[cut:])
		case "rename":
			s.rename()
		case "copytruncate":
			s.copytruncate()
		case "delete":
			s.deleteOldest()
		default:
			if running {
				s.stop(action == "kill")
			} else {
				s.start()
			}
			running = !running
		}
		if s.rnd.Intn(2) == 0 {
			time.Sleep(time.Duration(s.rnd.Intn(40)) * time.Millisecond)
		}
	}
	if !running {
		s.start()
	}

	t.Logf("%d rounds %v", rounds, counts)
	s.finish()
	if t.Failed() {
		t.Log(trace.String())
		if keep := os.Getenv("BLAZELOG_KEEP_FAILED"); keep != "" {
			_ = os.CopyFS(filepath.Join(keep, fmt.Sprint(seed)), os.DirFS(filepath.Dir(s.path)))
		}
	}
}
