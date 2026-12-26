package main

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/good-yellow-bee/blazelog/test/bench/ledger"
)

func longPlatform(t *testing.T, name string) *platform {
	t.Helper()
	p, err := loadPlatform(filepath.FromSlash(name))
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestPlanErrors(t *testing.T) {
	for _, name := range []string{"woocommerce", "prestashop", "shopware", "web/nginx", "web/apache"} {
		t.Run(name, func(t *testing.T) {
			p := longPlatform(t, name)
			plan := planErrors(p, 7, 24*time.Hour, 30*time.Second)
			if !reflect.DeepEqual(plan, planErrors(p, 7, 24*time.Hour, 30*time.Second)) {
				t.Fatal("the same seed gave another plan")
			}
			if reflect.DeepEqual(plan, planErrors(p, 8, 24*time.Hour, 30*time.Second)) {
				t.Fatal("another seed gave the same plan")
			}
			if n := len(plan); n < 2500 || n > 3300 {
				t.Errorf("%d errors in a day, one in 30 s expected", n)
			}
			kinds, deep := map[string]bool{}, 0
			var before time.Duration
			for _, e := range plan {
				if e.at <= before || e.at >= 24*time.Hour {
					t.Fatalf("error at %s after one at %s", e.at, before)
				}
				before, kinds[e.kind] = e.at, true
				if e.kind == "deep" {
					deep++
				}
				if _, ok := p.Outputs[e.to]; !ok {
					t.Fatalf("unknown output %q", e.to)
				}
				for source, level := range p.levels(e.kind, e.to) {
					if level == "unknown" {
						t.Fatalf("%s writes a line of no known format to %s", e.kind, source)
					}
				}
			}
			if deep > 90 { // half a megabyte each, WooCommerce keeps 55 MB of a day
				t.Errorf("%d deep entries in a day", deep)
			}
			for _, kind := range []string{"half", "down", "cron", "big", "chunk", "text", "raw"} {
				if kinds[kind] {
					t.Errorf("kind %s is planned", kind)
				}
			}
			if !kinds["exception"] || len(kinds) < 5 {
				t.Errorf("too few kinds: %v", kinds)
			}
		})
	}
}

func TestPlanDisruptions(t *testing.T) {
	orders := map[string]bool{}
	for _, duration := range []time.Duration{20 * time.Minute, 24 * time.Hour} {
		for seed := range uint64(200) {
			plan := planDisruptions(seed, duration)
			var names []string
			end := time.Duration(0)
			for _, x := range plan {
				if x.at < end || x.at < duration/10 {
					t.Fatalf("seed %d: %s begins at %s, the one before ends at %s", seed, x.what, x.at, end)
				}
				end = x.at + x.length
				names = append(names, x.what)
			}
			if end > duration*85/100 {
				t.Fatalf("seed %d: ends at %s of %s", seed, end, duration)
			}
			orders[names[0]+names[1]] = true
			slices.Sort(names)
			if !slices.Equal(names, []string{"agent restart", "network cut", "rotation"}) {
				t.Fatalf("seed %d: %v", seed, names)
			}
		}
	}
	if len(orders) != 6 {
		t.Errorf("%d of 6 orders", len(orders))
	}
}

func TestProvenUpTo(t *testing.T) {
	now := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	ago := func(d time.Duration) time.Time { return now.Add(-d) }
	for name, tc := range map[string]struct {
		done []span
		want time.Time
	}{
		"nothing happened":        {nil, ago(settle)},
		"settled long ago":        {[]span{{ago(time.Hour), ago(50 * time.Minute)}}, ago(settle)},
		"a cut that just ended":   {[]span{{ago(9 * time.Minute), ago(time.Minute)}}, ago(9*time.Minute + settle)},
		"two that run into other": {[]span{{ago(8 * time.Minute), ago(5 * time.Minute)}, {ago(4 * time.Minute), ago(time.Minute)}}, ago(8*time.Minute + settle)},
	} {
		if got := provenUpTo(now, tc.done); !got.Equal(tc.want) {
			t.Errorf("%s: %s, want %s", name, got, tc.want)
		}
	}
}

func TestStopped(t *testing.T) {
	now := time.Now()
	if _, ok := stopped(now, now.Add(clockStep+5*time.Second)); ok {
		t.Error("a late look counted as a stop")
	}
	// Wall clock times an hour apart, as after sleep.
	if gap, ok := stopped(now.Round(0), now.Add(time.Hour).Round(0)); !ok || gap != time.Hour {
		t.Errorf("a gap of an hour: %s %v", gap, ok)
	}
	if _, ok := stopped(now, now.Add(-time.Hour)); ok {
		t.Error("a clock set back counted as a stop")
	}
}

func TestStateAsOf(t *testing.T) {
	now := time.Now()
	for name, tc := range map[string]struct {
		state string
		age   time.Duration
		want  string
	}{
		"alive":                {stateRunning, clockStep, stateRunning},
		"the Mac restarted":    {stateRunning, time.Hour, stateInterrupted},
		"an old pass stays":    {statePassed, time.Hour, statePassed},
		"an old failure stays": {stateFailed, time.Hour, stateFailed},
	} {
		if got := (&runState{State: tc.state, Heartbeat: now.Add(-tc.age)}).asOf(now).State; got != tc.want {
			t.Errorf("%s: %s, want %s", name, got, tc.want)
		}
	}
}

func TestSummarize(t *testing.T) {
	begin := time.Now()
	var samples []sample
	for minute := range 24*60 + 1 {
		bytes := int64(100)
		switch {
		case minute > 23*60-1:
			bytes = 300
		case minute == 600:
			bytes = 900
		case minute > 60:
			bytes = 200
		}
		samples = append(samples, sample{begin.Add(time.Duration(minute) * time.Minute), bytes})
	}
	want := memorySummary{Samples: len(samples), Window: time.Hour, First: 100, Last: 300, Max: 900}
	if got := summarize(samples); got != want {
		t.Errorf("a day: %+v", got)
	}
	if got := summarize(samples[:21]); got.Window != 5*time.Minute {
		t.Errorf("20 minutes are compared in parts of %s", got.Window)
	}
	if got := summarize(nil); got.String() != "no samples" {
		t.Errorf("no samples: %s", got)
	}
}

func TestUsedBytes(t *testing.T) {
	for usage, want := range map[string]int64{"12.5MiB / 256MiB": 13107200, "1GiB / 3GiB": 1 << 30, "800KiB / 1GiB": 819200, "0B / 0B": 0} {
		if got, err := usedBytes(usage); err != nil || got != want {
			t.Errorf("%s: %d %v", usage, got, err)
		}
	}
	if _, err := usedBytes("-- / --"); err == nil {
		t.Error("no error for unreadable memory use")
	}
}

// An interrupted run is neither passed nor failed, whatever was compared before.
func TestInterruptedVerdict(t *testing.T) {
	root := t.TempDir()
	work := filepath.Join(root, "one")
	if err := os.Mkdir(work, 0o700); err != nil {
		t.Fatal(err)
	}
	l := &longRun{d: &driver{work: work}, stop: make(chan struct{}),
		state: &stateFile{path: filepath.Join(work, "state.json"), state: runState{State: stateRunning, Heartbeat: time.Now(),
			Checkpoint: []string{"debug caused 3 written 3 read 2 lost 1"}}}}
	l.interrupt("the Mac slept")
	l.interrupt("Docker does not answer")

	ok, err := l.verdict("shop 1")
	if ok || !errors.Is(err, errInterrupted) {
		t.Fatalf("ok %v, error %v", ok, err)
	}
	report, err := os.ReadFile(filepath.Join(work, "report.md"))
	if err != nil {
		t.Fatal(err)
	}
	var status strings.Builder
	if err := printStatus(&status, root); err != nil {
		t.Fatal(err)
	}
	for name, text := range map[string]string{"report": string(report), "status": status.String()} {
		if !strings.Contains(strings.ToLower(text), stateInterrupted) || !strings.Contains(text, "the Mac slept") ||
			!strings.Contains(text, "read 2") {
			t.Errorf("%s: %s", name, text)
		}
	}
}

// passedRun is a long run about to give its verdict.
func passedRun(work string) *longRun {
	r := result{Case: longCase, Source: "debug", Result: ledger.Result{Caused: 2, Written: 2, Read: 2}}
	return &longRun{d: &driver{work: work, results: []*result{&r}}, stop: make(chan struct{}),
		state: &stateFile{path: filepath.Join(work, "state.json"), state: runState{State: stateRunning}}}
}

func TestInterruptionAfterVerdictChangesNothing(t *testing.T) {
	l := passedRun(t.TempDir())
	if ok, err := l.verdict("shop 1"); !ok || err != nil {
		t.Fatalf("ok %v, error %v", ok, err)
	}
	l.interrupt("late signal")
	if s := l.state.get(); s.State != statePassed || s.Reason != "" || l.interrupted() {
		t.Errorf("state %s (%s), interrupted %v", s.State, s.Reason, l.interrupted())
	}
}

// whileReportsAreWritten runs act between report.md and report.json, then returns the verdict.
func whileReportsAreWritten(t *testing.T, l *longRun, act func()) (ok bool, err error) {
	t.Helper()
	// Writing report.json blocks until the pipe is read.
	pipe := filepath.Join(l.d.work, "report.json")
	if err := syscall.Mkfifo(pipe, 0o600); err != nil {
		t.Skip(err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		ok, err = l.verdict("shop 1")
	}()
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if _, err := os.Stat(filepath.Join(l.d.work, "report.md")); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("no report")
		}
	}
	act()
	if _, err := os.ReadFile(pipe); err != nil {
		t.Fatal(err)
	}
	<-done
	return ok, err
}

func TestInterruptionWhileReportsAreWritten(t *testing.T) {
	root := t.TempDir()
	work := filepath.Join(root, "one")
	if err := os.Mkdir(work, 0o700); err != nil {
		t.Fatal(err)
	}
	l := passedRun(work)
	ok, err := whileReportsAreWritten(t, l, func() { l.interrupt("stopped by signal") })
	if ok || !errors.Is(err, errInterrupted) {
		t.Errorf("ok %v, error %v", ok, err)
	}
	if l.fail("a later error") {
		t.Error("an interrupted run was recorded as failed")
	}
	report, err := os.ReadFile(filepath.Join(work, "report.md"))
	if err != nil || !strings.Contains(string(report), "T16 INTERRUPTED") || strings.Contains(string(report), "PASSED") {
		t.Errorf("%v: %s", err, report)
	}
	var status strings.Builder
	if err := printStatus(&status, root); err != nil || !strings.Contains(status.String(), stateInterrupted) {
		t.Errorf("%v: %s", err, status.String())
	}
	if _, err := os.Lstat(filepath.Join(work, "report.json")); err == nil {
		t.Error("report.json is left behind")
	}
}

func TestUnwrittenSummaryFails(t *testing.T) {
	l := passedRun(t.TempDir())
	report := filepath.Join(l.d.work, "report.md")
	ok, err := whileReportsAreWritten(t, l, func() {
		if err := os.Chmod(report, 0o400); err != nil {
			t.Fatal(err)
		}
		if f, err := os.OpenFile(report, os.O_APPEND|os.O_WRONLY, 0); err == nil {
			f.Close()
			t.Log("this user can write any file")
		}
	})
	if os.Geteuid() != 0 && (ok || err == nil || !strings.Contains(err.Error(), "report.md")) {
		t.Errorf("ok %v, error %v", ok, err)
	}
	if s := l.state.get(); os.Geteuid() != 0 && s.State == statePassed {
		t.Error("a pass was recorded without its summary")
	}
}

func TestUnrecordedVerdictFails(t *testing.T) {
	l := passedRun(t.TempDir())
	// state.json cannot be replaced.
	if err := os.Mkdir(l.state.path+".new", 0o700); err != nil {
		t.Fatal(err)
	}
	ok, err := l.verdict("shop 1")
	if ok || err == nil || !strings.Contains(err.Error(), "state.json") {
		t.Errorf("ok %v, error %v", ok, err)
	}
	report, err := os.ReadFile(filepath.Join(l.d.work, "report.md"))
	if err != nil || strings.Contains(string(report), "PASSED") || !strings.Contains(string(report), "T16 FAILED") {
		t.Errorf("%v: %s", err, report)
	}
}

// A request that never reached the trigger caused nothing; a few of them do not fail the long run.
func TestNotCaused(t *testing.T) {
	p := longPlatform(t, "woocommerce")
	for _, tc := range []struct {
		total, missed int
		status        int // of the other requests; 0: they had no answer
		failed        bool
	}{{100, 3, 500, false}, {100, 4, 500, true}, {1000, 10, 500, false}, {1000, 11, 500, true}, {3, 0, 0, false}, {100, 0, 0, true}} {
		c := &run{driver: &driver{platform: p}, unattended: true, requests: map[string]*request{}, omit: map[string]bool{}}
		facts := map[string]fact{}
		for i := range tc.total {
			id, req := c.add("exception", "")
			req.status = tc.status
			if i >= tc.missed {
				facts[id] = fact{ID: id}
			}
		}
		c.expected(facts)
		if n := len(c.expect["debug"]); n != tc.total-tc.missed || c.failed != tc.failed {
			t.Errorf("%+v: %d expected, failed %v", tc, n, c.failed)
		}
	}
}

func TestLookAfterSleep(t *testing.T) {
	l := &longRun{stop: make(chan struct{}), state: &stateFile{path: filepath.Join(t.TempDir(), "state.json"),
		state: runState{State: stateRunning}}}
	before := time.Now().Add(-time.Hour)
	l.look(&before)
	if s := l.state.get(); s.State != stateInterrupted || !strings.Contains(s.Reason, "slept") || time.Since(s.Heartbeat) > time.Minute {
		t.Errorf("state %+v", s)
	}
	if time.Since(before) > time.Minute || l.waitUntil(time.Now().Add(time.Hour)) {
		t.Error("the run goes on")
	}
}

func TestFinishedVerdict(t *testing.T) {
	for want, r := range map[string]result{
		statePassed: {Case: longCase, Source: "debug", Result: ledger.Result{Caused: 2, Written: 2, Read: 2}},
		stateFailed: {Case: longCase, Source: "debug", Result: ledger.Result{Caused: 2, Written: 2, Read: 1, Lost: 1}},
	} {
		work := t.TempDir()
		l := &longRun{d: &driver{work: work, results: []*result{&r}}, stop: make(chan struct{}),
			state: &stateFile{path: filepath.Join(work, "state.json")}}
		ok, err := l.verdict("shop 1")
		if err != nil || ok != (want == statePassed) || l.state.get().State != want {
			t.Errorf("%s: ok %v, state %s, error %v", want, ok, l.state.get().State, err)
		}
		report, err := os.ReadFile(filepath.Join(work, "report.md"))
		if err != nil || !strings.Contains(string(report), "| T16 | debug | 2 |") || !strings.Contains(string(report), "T16 "+strings.ToUpper(want)) {
			t.Errorf("%s: %v\n%s", want, err, report)
		}
	}
}

func TestCheckpointEvery(t *testing.T) {
	for duration, want := range map[time.Duration]time.Duration{
		20 * time.Minute: 5 * time.Minute, 6 * time.Hour: 15 * time.Minute, 24 * time.Hour: time.Hour, 48 * time.Hour: time.Hour,
	} {
		if got := checkpointEvery(duration); got != want {
			t.Errorf("%s: every %s, want %s", duration, got, want)
		}
	}
}

func TestDeepEntriesStayFew(t *testing.T) {
	deep := 0
	for _, e := range planErrors(longPlatform(t, "woocommerce"), 7, 24*time.Hour, time.Second) {
		if e.kind == "deep" {
			deep++
		}
	}
	if deep != 40 {
		t.Errorf("%d deep entries with an error every second", deep)
	}
}

// What changes in the worktree after the start is not in the run.
func TestFreeze(t *testing.T) {
	repo, dir := t.TempDir(), filepath.Join(t.TempDir(), "source")
	file := filepath.Join(repo, "main.go")
	git := func(args ...string) {
		if _, err := command(repo, nil, "git", append([]string{"-c", "user.name=t", "-c", "user.email=t@example.com",
			"-c", "core.hooksPath=/dev/null", "-c", "commit.gpgsign=false"}, args...)...); err != nil {
			t.Fatal(err)
		}
	}
	write := func(text string) {
		if err := os.WriteFile(file, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	git("init", "-q")
	write("committed")
	git("add", "main.go")
	git("commit", "-qm", "one")
	write("changed later")

	commit, err := freeze(repo, dir)
	if err != nil || len(commit) != 40 {
		t.Fatalf("commit %q: %v", commit, err)
	}
	got, err := os.ReadFile(filepath.Join(dir, "main.go"))
	if err != nil || string(got) != "committed" {
		t.Errorf("%q %v", got, err)
	}
}
