//go:build bench

package main

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/good-yellow-bee/blazelog/test/bench/ledger"
)

// env is the world of one case: its own server, agent, proxies, database and log folder.
type env struct {
	run     string // ID part, unique per case
	dir     string
	logs    string
	logFile string // the only file that counts; empty: all files in logs
	db      clickhouse
	dbName  string
	server  *server
	agent   *agent
	network *proxy // agent -> server
	store   *proxy // server -> ClickHouse

	mu     sync.Mutex
	caused []ledger.Caused

	start      *regexp.Regexp // first line of an entry; nil: every line
	background bool           // the log also holds entries nobody caused
	quiet      time.Duration  // silence that ends the wait for stored rows
	tolerance  time.Duration
	mayExit    bool // the agent refusing to run is the failure under test, not a broken bench
	notes      []string
}

// failure is a broken bench, as opposed to a lost entry. It always turns the run red.
type failure struct{ err error }

func check(err error) {
	if err != nil {
		panic(failure{err})
	}
}

func newEnv(index int, name string, db clickhouse, root string) *env {
	port := func(k int) string { return fmt.Sprintf("127.0.0.1:%d", 20000+10*index+k) }
	run := strings.ReplaceAll(name, "-", "")
	dir := filepath.Join(root, name)
	e := &env{
		run: run, dir: dir, logs: filepath.Join(dir, "logs"), db: db, dbName: "bench_" + run,
		quiet: 6 * time.Second, tolerance: 1500 * time.Millisecond,
	}
	check(os.MkdirAll(e.logs, 0o755))
	check(db.exec("default", "CREATE DATABASE "+e.dbName))
	var err error
	e.store, err = newProxy(port(2), db.host+":9000")
	check(err)
	e.network, err = newProxy(port(3), port(0))
	check(err)
	e.server = &server{dir: dir, grpc: port(0), http: port(1), clickhouse: port(2), db: e.dbName, flush: "1s"}
	e.agent = &agent{dir: dir, server: port(3), reconnect: true}
	return e
}

func (e *env) close() {
	if e.agent.proc != nil {
		e.agent.proc.stop(syscall.SIGKILL)
	}
	if e.server.proc != nil {
		e.server.proc.stop(syscall.SIGKILL)
	}
	e.network.cut()
	e.store.cut()
}

func (e *env) keepLogs(out string) error {
	for _, path := range []string{e.agent.logPath(), e.server.logPath()} {
		data, err := os.ReadFile(path)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(out, filepath.Base(e.dir)+"."+filepath.Base(path)), data, 0o644); err != nil {
			return err
		}
	}
	return nil
}

func (e *env) path(name string) string { return filepath.Join(e.logs, name) }

// file creates an empty log file and makes it a source of the agent.
func (e *env) file(typ string) *writer {
	w := e.writer("x.log")
	e.source(typ, w.path)
	return w
}

func (e *env) source(typ, path string) {
	e.agent.sources = append(e.agent.sources, source{typ, path})
}

// up starts the server and then the agent, and waits until the agent watches its files.
func (e *env) up() {
	check(e.server.start())
	e.startAgent()
}

func (e *env) startAgent() {
	started := e.agentLogCount(startedLine)
	check(e.agent.start())
	e.waitAgent(started)
}

const startedLine = "started collector:"

func (e *env) agentLogCount(text string) int {
	data, err := os.ReadFile(e.agent.logPath())
	if os.IsNotExist(err) {
		return 0
	}
	check(err)
	return strings.Count(string(data), text)
}

// waitAgent waits until every source of this start is watched, given the count of started ones before.
func (e *env) waitAgent(before int) {
	e.waitFor("the agent to open its files", 30*time.Second, func() bool {
		return !e.agent.proc.running() || e.agentLogCount(startedLine) >= before+len(e.agent.sources)
	})
	if !e.agent.proc.running() {
		if !e.mayExit {
			check(fmt.Errorf("agent exited: %s", tail(e.agent.logPath())))
		}
		e.notes = append(e.notes, fmt.Sprintf("agent exited with code %d", e.agent.proc.cmd.ProcessState.ExitCode()))
	}
}

func (e *env) waitFor(what string, limit time.Duration, done func() bool) {
	for deadline := time.Now().Add(limit); !done(); time.Sleep(50 * time.Millisecond) {
		if time.Now().After(deadline) {
			check(fmt.Errorf("waited %s for %s; agent log: %s", limit, what, tail(e.agent.logPath())))
		}
	}
}

func (e *env) stored() int {
	n, err := e.db.count(e.dbName)
	check(err)
	return n
}

func (e *env) waitStored(n int) {
	e.waitFor(fmt.Sprintf("%d stored entries", n), 60*time.Second, func() bool { return e.stored() >= n })
}

func (e *env) cause(t time.Time) string {
	e.mu.Lock()
	defer e.mu.Unlock()
	id := ledger.ID(e.run, len(e.caused))
	e.caused = append(e.caused, ledger.Caused{ID: id, Time: t})
	return id
}

// written reads the log folder again: the files are the only truth about what was written.
func (e *env) written() map[string]ledger.Written {
	found := map[string]ledger.Written{}
	files, err := os.ReadDir(e.logs)
	check(err)
	for _, f := range files {
		if f.Type().IsRegular() && (e.logFile == "" || e.logFile == f.Name()) {
			check(ledger.ScanFile(filepath.Join(e.logs, f.Name()), e.start, found))
		}
	}
	return found
}

// result waits until no more rows arrive, then compares the three sides.
func (e *env) result() ledger.Result {
	written := e.written()
	want := 0
	for _, w := range written {
		want += w.Count
	}
	const step, slow = 200 * time.Millisecond, 500 * time.Millisecond
	last, quiet, stalled := -1, time.Duration(0), time.Duration(0)
	for deadline := time.Now().Add(15 * time.Minute); time.Now().Before(deadline); {
		begin := time.Now()
		n := e.stored()
		time.Sleep(step)
		// On a stalled machine silence proves nothing, so that time does not count.
		if took := time.Since(begin); took > slow {
			stalled += took
		} else {
			quiet += took
		}
		if n != last {
			last, quiet = n, 0
		}
		// Complete is not enough to stop: a second copy may still come.
		if quiet > e.quiet || (n >= want && quiet > 3*time.Second) {
			break
		}
	}
	if stalled > 5*time.Second {
		e.notes = append(e.notes, fmt.Sprintf("machine stalled for %s", stalled.Round(time.Second)))
	}
	written = e.written() // a web server may log only after it answered
	rows, err := e.db.rows(e.dbName)
	check(err)
	res := ledger.Compare(e.caused, written, rows, ledger.Options{TimeTolerance: e.tolerance, Background: e.background})
	if res.Written == 0 {
		check(fmt.Errorf("nothing was written, the case proves nothing"))
	}
	return res
}
