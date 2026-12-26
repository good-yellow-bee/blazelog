package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"log"
	"maps"
	"math/rand/v2"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

var (
	duration = flag.Duration("duration", 24*time.Hour, "T16: how long errors are caused")
	gap      = flag.Duration("gap", 30*time.Second, "T16: time between two errors on average")
	seed     = flag.Uint64("seed", 0, "T16: repeats the errors and moments of a run; 0 picks one")
	status   = flag.Bool("status", false, "print the state of the long runs and exit")
)

// The logs API answers for at most 7 days, and a slow shop may make a run longer than asked.
const (
	longestRun = 6 * 24 * time.Hour
	overtime   = 10 * time.Minute
)

// longCase is run only when -only names it, and alone.
const longCase = "T16"

// longRun is case T16 while it runs.
type longRun struct {
	d     *driver
	c     *run
	state *stateFile
	begin time.Time

	stop chan struct{} // closed when the run was interrupted

	end     sync.Mutex // guards the one outcome of the run: interrupted or decided
	decided bool

	mu        sync.Mutex
	memory    map[string][]sample // by service
	restarted map[string]string   // why a service did not run through; apart from the case, whose notes a retry resets
}

// interrupt ends the run without a verdict on BlazeLog. The first reason counts.
func (l *longRun) interrupt(reason string) {
	l.end.Lock()
	defer l.end.Unlock()
	if l.decided || l.interrupted() {
		log.Printf("the run has its outcome already, ignored: %s", reason)
		return
	}
	log.Printf("interrupted: %s", reason)
	l.save(func(s *runState) { s.State, s.Reason = stateInterrupted, reason })
	close(l.stop)
}

// fail records that the run broke off, unless it was interrupted first.
func (l *longRun) fail(reason string) (recorded bool) {
	l.end.Lock()
	defer l.end.Unlock()
	if l.interrupted() {
		return false
	}
	l.decided = true
	l.save(func(s *runState) { s.State, s.Reason = stateFailed, reason })
	return true
}

// decide writes the summary, then records the verdict, unless the run was interrupted first.
func (l *longRun) decide(state, summary string) (decided bool, err error) {
	l.end.Lock()
	defer l.end.Unlock()
	if l.interrupted() {
		return false, nil
	}
	l.decided = true
	path := filepath.Join(l.d.work, "report.md")
	before, err := os.Stat(path)
	if err != nil {
		return true, err
	}
	if err = l.appendTo("report.md", "\n"+summary); err != nil {
		err = fmt.Errorf("add the summary: %w", err)
	} else if err = l.state.update(func(s *runState) { s.State = state }); err != nil {
		err = fmt.Errorf("record the verdict: %w", err)
	}
	if err != nil {
		// Without the recorded verdict the report must not claim one.
		err = errors.Join(err, os.Truncate(path, before.Size()))
		l.append("report.md", fmt.Sprintf("\n- T16 FAILED: %v\n", err))
	}
	return true, err
}

func (l *longRun) interrupted() bool {
	select {
	case <-l.stop:
		return true
	default:
		return false
	}
}

// waitUntil waits for a moment of the wall clock and says whether the run goes on.
func (l *longRun) waitUntil(t time.Time) bool {
	for !l.interrupted() {
		left := t.Sub(time.Now().Round(0))
		if left <= 0 {
			return true
		}
		select {
		case <-l.stop:
		case <-time.After(min(left, clockStep)):
		}
	}
	return false
}

func (l *longRun) save(change func(*runState)) {
	if err := l.state.update(change); err != nil {
		log.Print(err)
	}
}

// watchClock notes that the driver runs, and ends the run when it did not for a while.
func (l *longRun) watchClock(done <-chan struct{}) {
	before := time.Now()
	tick := time.NewTicker(clockStep)
	defer tick.Stop()
	for {
		select {
		case <-done:
			return
		case <-tick.C:
		}
		l.look(&before)
	}
}

func (l *longRun) look(before *time.Time) {
	now := time.Now().Round(0)
	if gap, ok := stopped(*before, now); ok {
		l.interrupt(fmt.Sprintf("the driver did not run for %s before %s: the Mac slept or it was stopped",
			gap.Round(time.Second), now.Format(time.RFC3339)))
	}
	*before = now
	l.save(func(s *runState) { s.Heartbeat = now })
}

// dockerAnswer runs docker with a limit of time, as a daemon that stops may not answer at all.
func dockerAnswer(args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "docker", args...).Output() //nolint:gosec // arguments of the trial
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		err = fmt.Errorf("%w: %s", err, strings.TrimSpace(string(exit.Stderr)))
	}
	return strings.TrimSpace(string(out)), err
}

// shopStarted tells when the shop's container started; the run never restarts it.
func (l *longRun) shopStarted() (at string, err error) {
	for try := 0; ; try++ {
		at, err = dockerAnswer("inspect", "--format", "{{.State.Running}} {{.State.StartedAt}}", l.d.shop.container("shop"))
		if err == nil || try == 3 {
			return at, err
		}
		select {
		case <-l.stop:
			return "", err
		case <-time.After(10 * time.Second):
		}
	}
}

// restarts says how often Docker restarted a service of BlazeLog and whether memory ran out, which
// the restart and the stop of the agent by the run do not count towards.
func (l *longRun) restarts(service string) (string, error) {
	return dockerAnswer("inspect", "--format", "{{.RestartCount}} restarts, killed for memory: {{.State.OOMKilled}}",
		l.d.blazelog.container(service))
}

const neverRestarted = "0 restarts, killed for memory: false"

// checkRestarts fails the run once for each service that did not run through. The last check must
// find out, one in between may miss.
func (l *longRun) checkRestarts(last bool) {
	for _, service := range []string{"agent", "server", "clickhouse"} {
		now, err := l.restarts(service)
		for try := 1; err != nil && last && try < 3; try++ {
			time.Sleep(10 * time.Second)
			now, err = l.restarts(service)
		}
		var why string
		switch {
		case err != nil && last:
			why = fmt.Sprintf("whether %s ran through is not known: %v", service, err)
		case err != nil:
			log.Printf("restarts of %s unknown: %v", service, err)
		case now != neverRestarted:
			why = fmt.Sprintf("%s did not run through: %s", service, now)
		}
		l.mu.Lock()
		if why != "" && l.restarted[service] == "" {
			l.restarted[service] = why
			log.Print(why)
		}
		l.mu.Unlock()
	}
}

// broken lists the services that did not run through.
func (l *longRun) broken() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Sorted(maps.Values(l.restarted))
}

// watchDocker ends the run when Docker or the shop stopped, and samples the memory once a minute.
func (l *longRun) watchDocker(done <-chan struct{}, started string) {
	tick := time.NewTicker(min(time.Minute, max(clockStep, *duration/60)))
	defer tick.Stop()
	for {
		now, err := l.shopStarted()
		switch {
		case err != nil:
			l.interrupt(fmt.Sprintf("Docker does not answer: %v", err))
			return
		case now != started:
			l.interrupt("the shop's container was stopped or restarted: " + now)
			return
		}
		l.sampleMemory()
		l.checkRestarts(false)
		select {
		case <-done:
			return
		case <-l.stop:
			return
		case <-tick.C:
		}
	}
}

func (l *longRun) sampleMemory() {
	for _, service := range []string{"agent", "server"} {
		usage, err := dockerAnswer("stats", "--no-stream", "--format", "{{.MemUsage}}", l.d.blazelog.container(service))
		if err != nil {
			log.Printf("no memory sample of %s: %v", service, err)
			continue
		}
		bytes, err := usedBytes(usage)
		if err != nil {
			log.Print(err)
			continue
		}
		if bytes == 0 {
			continue
		}
		x := sample{time.Now().Round(0), bytes}
		l.mu.Lock()
		l.memory[service] = append(l.memory[service], x)
		summary := summarize(l.memory[service]).String()
		l.mu.Unlock()
		l.save(func(s *runState) {
			if service == "agent" {
				s.Agent = summary
			} else {
				s.Server = summary
			}
		})
		l.append("memory.csv", fmt.Sprintf("%s,%s,%d\n", x.at.UTC().Format(time.RFC3339), service, x.bytes))
	}
}

func (l *longRun) append(file, text string) {
	if err := l.appendTo(file, text); err != nil {
		log.Print(err)
	}
}

func (l *longRun) appendTo(file, text string) error {
	f, err := os.OpenFile(filepath.Join(l.d.work, file), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err == nil {
		_, err = f.WriteString(text)
		if closeErr := f.Close(); err == nil {
			err = closeErr
		}
	}
	return err
}

func (l *longRun) progress(format string, args ...any) {
	line := fmt.Sprintf(format, args...)
	log.Print(line)
	l.append("progress.log", time.Now().Format(time.RFC3339)+" "+line+"\n")
}

func (l *longRun) causeAll(plan []plannedError) {
	for i, e := range plan {
		if !l.waitUntil(l.begin.Add(e.at)) {
			return
		}
		if time.Since(l.begin) > *duration+overtime {
			l.c.fail("the shop answered too slowly: %d of %d errors were not asked for in time", len(plan)-i, len(plan))
			return
		}
		func() {
			defer func() {
				if p := recover(); p != nil {
					l.c.fail("%s at %s: %v", e.kind, e.at.Round(time.Second), p)
				}
			}()
			l.c.cause(e.kind, e.to)
		}()
		l.save(func(s *runState) { s.Errors++ })
	}
}

// disrupt does one of the three events and says when it began and ended. One that breaks fails the
// run, which goes on with the agent started again.
func (l *longRun) disrupt(x disruption) (done span) {
	done.from = time.Now()
	from := done.from
	l.progress("%s begins", x.what)
	defer func() {
		done.to = time.Now()
		p := recover()
		if l.interrupted() {
			return // it was cut short, and nothing may be started while the shop is removed
		}
		if p != nil {
			l.c.fail("%s broke: %v", x.what, p)
			if err := l.d.blazelog.startAgent(); err != nil {
				l.c.note("%v", err)
			}
			return
		}
		l.progress("%s done after %s", x.what, done.to.Sub(done.from).Round(time.Second))
		l.save(func(s *runState) { s.Done = append(s.Done, x.what) })
	}()
	switch x.what {
	case "rotation":
		outputs := l.c.platform.rotateOutputs()
		if len(outputs) == 0 {
			l.c.fail("no log with a fixed path, nothing was rotated")
			return done
		}
		l.c.cause("exception", outputs[0]) // an empty log is not rotated
		l.c.rotate(renameScript, outputs[0])
	case "agent restart":
		// Starting the agent forgets that it had crashed before: look before and after stopping it.
		l.checkRestarts(false)
		l.c.agent("stop")
		if l.waitUntil(from.Add(x.length)) {
			l.checkRestarts(false)
			l.c.agent("start")
		}
	case "network cut":
		l.c.network("disconnect")
		defer l.c.network("connect")
		l.waitUntil(from.Add(x.length))
	}
	return done
}

// checkpoint compares the errors caused up to a moment, so that an interrupted run shows what was proven.
func (l *longRun) checkpoint(upTo time.Time) {
	defer func() {
		if p := recover(); p != nil {
			l.progress("checkpoint not made: %v", p)
		}
	}()
	snapshot := l.d.longCaseRun()
	snapshot.windows = l.windows()
	facts := must(l.d.shop.facts())
	l.c.mu.Lock()
	for id, req := range l.c.requests {
		if f, ok := facts[id]; ok && !time.Unix(f.Time, 0).After(upTo) {
			copied := *req
			snapshot.requests[id] = &copied
		}
	}
	l.c.mu.Unlock()
	if len(snapshot.requests) == 0 {
		return
	}
	snapshot.expected(facts)
	snapshot.written = snapshot.readFiles()
	results := snapshot.judge(must(l.d.blazelog.rows(snapshot.windows)))
	var lines []string
	for _, r := range results {
		lines = append(lines, r.counts())
		lines = append(lines, r.Notes...)
	}
	if l.interrupted() {
		return // what was read may be from a stopped Docker
	}
	l.progress("compared up to %s:\n  %s", upTo.Format(time.RFC3339), strings.Join(lines, "\n  "))
	l.save(func(s *runState) {
		s.Checkpoint, s.CheckpointUpTo = lines, upTo
	})
}

func (l *longRun) drive(plan []plannedError, disruptions []disruption) (results []*result) {
	c := l.c
	defer func() {
		if p := recover(); p != nil {
			c.fail("the case broke: %v", p)
		}
	}()
	var wg sync.WaitGroup
	wg.Go(func() { l.causeAll(plan) })
	defer wg.Wait()

	every := checkpointEvery(*duration)
	next := every
	var done []span
	for len(disruptions) > 0 || next < *duration {
		if len(disruptions) > 0 && disruptions[0].at <= next {
			if !l.waitUntil(l.begin.Add(disruptions[0].at)) {
				return nil
			}
			done = append(done, l.disrupt(disruptions[0]))
			disruptions = disruptions[1:]
			continue
		}
		if !l.waitUntil(l.begin.Add(next)) {
			return nil
		}
		l.checkpoint(provenUpTo(time.Now(), done))
		next += every
	}
	wg.Wait()
	if !l.waitUntil(l.begin.Add(*duration)) {
		return nil
	}
	l.progress("all errors caused, comparing")
	c.windows = l.windows()
	c.mu.Lock()
	notes, failed := len(c.notes), c.failed
	c.mu.Unlock()
	retried("comparison", func() {
		c.mu.Lock()
		c.notes, c.failed = c.notes[:notes], failed // those of an attempt that broke
		c.mu.Unlock()
		results = c.compare()
	})
	return results
}

// windows spans all times an error of this run can have.
func (l *longRun) windows() []window {
	return []window{{l.begin.Add(-5 * time.Minute), time.Now().Add(time.Hour)}}
}

// retried runs a step that only reads up to three times: one failed docker or API call must not void a
// day. The last failure is passed on.
func retried(what string, step func()) {
	for try := 1; ; try++ {
		var failure any
		func() {
			defer func() { failure = recover() }()
			step()
		}()
		if failure == nil {
			return
		}
		if try == 3 {
			panic(failure)
		}
		log.Printf("%s failed, again in a minute: %v", what, failure)
		time.Sleep(time.Minute)
	}
}

// keepAwake stops the Mac from sleeping when idle for as long as this process runs.
func keepAwake() error {
	if runtime.GOOS != "darwin" {
		return nil
	}
	cmd := exec.CommandContext(context.Background(), "caffeinate", "-i", "-w", strconv.Itoa(os.Getpid())) //nolint:gosec // own PID
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("caffeinate: %w", err)
	}
	go func() { _ = cmd.Wait() }()
	return nil
}

func (d *driver) longCaseRun() *run {
	return &run{driver: d, name: longCase, patience: 3 * time.Minute, requests: map[string]*request{},
		omit: map[string]bool{}, unattended: true}
}

// freeze copies the files of the commit that is checked out into dir and names that commit.
func freeze(repo, dir string) (string, error) {
	commit, err := command(repo, nil, "git", "rev-parse", "HEAD")
	if err != nil {
		return "", err
	}
	commit = strings.TrimSpace(commit)
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return "", err
	}
	archive := dir + ".tar"
	if _, err := command(repo, nil, "git", "archive", "--output", archive, commit); err != nil {
		return "", err
	}
	if _, err := command(dir, nil, "tar", "-xf", archive); err != nil {
		return "", err
	}
	return commit, os.Remove(archive)
}

// long runs T16 and reports it. An interrupted run has no verdict on BlazeLog.
func (d *driver) long(title string) (ok bool, err error) {
	if err := keepAwake(); err != nil {
		return false, err
	}
	if *seed == 0 {
		*seed = 1 + rand.Uint64N(1<<32) // #nosec G404
	}
	c := d.longCaseRun()
	l := &longRun{d: d, c: c, stop: make(chan struct{}), memory: map[string][]sample{},
		restarted: map[string]string{},
		state:     &stateFile{path: filepath.Join(d.work, "state.json")}, begin: time.Now().Round(0)}
	plan, disruptions := planErrors(d.platform, *seed, *duration, *gap), planDisruptions(*seed, *duration)
	if err := l.state.update(func(s *runState) {
		*s = runState{State: stateRunning, Title: title, PID: os.Getpid(), Seed: *seed, Duration: duration.String(),
			Started: l.begin, Heartbeat: l.begin, Work: d.work, Commit: d.commit}
	}); err != nil {
		return false, err
	}
	defer func() {
		if err != nil && !errors.Is(err, errInterrupted) && !l.fail(err.Error()) {
			log.Print(err)
			ok, err = false, errInterrupted
		}
	}()
	l.progress("T16: %d errors in %s, seed %d, commit %s", len(plan), *duration, *seed, d.commit)
	for _, x := range disruptions {
		l.progress("planned: %s at %s for %s", x.what, l.begin.Add(x.at).Format(time.RFC3339), x.length)
	}

	signals := make(chan os.Signal, 1)
	signal.Notify(signals, syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP)
	defer signal.Stop(signals)
	done := make(chan struct{})
	defer close(done)
	go func() {
		select {
		case s := <-signals:
			l.interrupt("stopped by signal: " + s.String())
		case <-done:
		}
	}()
	started, err := l.shopStarted()
	if err != nil {
		return false, err
	}
	go l.watchClock(done)
	go l.watchDocker(done, started)

	finished := make(chan struct{})
	go func() {
		defer close(finished)
		results := l.drive(plan, disruptions)
		if l.interrupted() {
			return
		}
		d.add(results)
		if len(d.runs) > 0 {
			var err error
			for try := 0; try < 3; try++ {
				if err = d.audit(); err == nil {
					break
				}
				log.Print(err)
			}
			if err != nil {
				d.add([]*result{{Case: "all entries", Notes: []string{err.Error()}, Failed: true}})
			}
		}
		l.checkRestarts(true) // after the audit, during which BlazeLog can still crash
		c.mu.Lock()
		notes, failed := slices.Clone(c.notes), c.failed || len(results) == 0
		c.mu.Unlock()
		if broken := l.broken(); len(broken) > 0 {
			notes, failed = append(notes, broken...), true
		}
		if failed || len(notes) > 0 {
			d.add([]*result{{Case: longCase, Notes: notes, Failed: failed}})
		}
	}()
	select {
	case <-finished:
	case <-l.stop:
		// Let a running step end before the shop is removed.
		select {
		case <-finished:
		case <-time.After(2 * time.Minute):
		}
	}
	// Docker may have stopped or the Mac slept since the last look.
	if !l.interrupted() {
		if now, err := l.shopStarted(); err != nil || now != started {
			l.interrupt(fmt.Sprintf("Docker or the shop stopped before the verdict: %s %v", now, err))
		}
		last := l.state.get().Heartbeat
		l.look(&last)
	}
	return l.verdict(title)
}

func (l *longRun) verdict(title string) (ok bool, err error) {
	var b strings.Builder
	l.mu.Lock()
	for _, service := range slices.Sorted(maps.Keys(l.memory)) {
		fmt.Fprintf(&b, "- memory of %s: %s\n", service, summarize(l.memory[service]))
	}
	l.mu.Unlock()
	memory := b.String()

	interrupted := func() (bool, error) {
		s := l.state.get()
		report := fmt.Sprintf("# %s: T16 INTERRUPTED\n\nNeither passed nor lost: %s\n\nCommit %s, seed %d, %d errors asked for, done: %v\n\n",
			title, s.Reason, s.Commit, s.Seed, s.Errors, s.Done)
		if len(s.Checkpoint) > 0 {
			report += fmt.Sprintf("Compared up to %s:\n\n```\n%s\n```\n\n", s.CheckpointUpTo.Format(time.RFC3339), strings.Join(s.Checkpoint, "\n"))
		} else {
			report += "Nothing was compared yet.\n\n"
		}
		report += memory
		for _, why := range l.broken() {
			report += "- noted before: " + why + "\n"
		}
		if l.c != nil {
			l.c.mu.Lock()
			for _, note := range l.c.notes {
				report += "- noted before: " + note + "\n"
			}
			l.c.mu.Unlock()
		}
		fmt.Print("\n", report)
		// Results written just before the interruption would read like a verdict.
		if err := os.Remove(filepath.Join(l.d.work, "report.json")); err != nil && !errors.Is(err, fs.ErrNotExist) {
			log.Print(err)
		}
		if err := os.WriteFile(filepath.Join(l.d.work, "report.md"), []byte(report), 0o600); err != nil {
			log.Print(err) // still no verdict
		}
		// Removing the shop may block for ever when Docker froze.
		time.AfterFunc(10*time.Minute, func() { os.Exit(3) })
		return false, errInterrupted
	}
	if l.interrupted() {
		return interrupted()
	}

	if ok, err = l.d.report(title); err != nil {
		if l.interrupted() {
			log.Print(err)
			return interrupted()
		}
		return false, err
	}
	state := statePassed
	if !ok {
		state = stateFailed
	}
	s := l.state.get()
	summary := fmt.Sprintf("- T16 %s: commit %s, seed %d, %s, %d errors asked for, done: %s\n%s", strings.ToUpper(state), s.Commit, s.Seed, s.Duration,
		s.Errors, strings.Join(s.Done, ", "), memory)
	// An interruption can come while the reports are written.
	decided, err := l.decide(state, summary)
	if !decided {
		return interrupted()
	}
	if err != nil {
		return false, err
	}
	fmt.Print(summary)
	return ok, nil
}
