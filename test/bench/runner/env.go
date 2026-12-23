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
	mayRefuse  string // agent log text; refusing to start with it is the failure under test, not a broken bench
	refused    bool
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
	for _, p := range []*process{e.agent.proc, e.server.proc} {
		if p != nil {
			p.kill()
		}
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

// retryPause is more than the agent waits between two tries while the server cannot store.
const retryPause = 15 * time.Second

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
		if e.mayRefuse == "" || e.agent.proc.crashed() || e.agentLogCount(e.mayRefuse) == 0 {
			check(fmt.Errorf("agent exited: %s", tail(e.agent.logPath())))
		}
		e.refused = true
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

// mayMiss allows the agent to refuse to start because this path does not exist.
func (e *env) mayMiss(path string) { e.mayRefuse = "file does not exist: " + path }

// stop ends a process that must still be running; one that crashed before is a broken case.
func (e *env) stop(p *process, sig syscall.Signal) {
	if !p.running() {
		check(fmt.Errorf("%s had exited before it was stopped: %s", filepath.Base(p.cmd.Path), tail(p.logPath)))
	}
	obeyed := p.stop(sig)
	if obeyed && sig != syscall.SIGKILL && p.crashed() {
		check(fmt.Errorf("%s crashed while stopping: %s", filepath.Base(p.cmd.Path), tail(p.logPath)))
	}
	if !obeyed {
		e.notes = append(e.notes, filepath.Base(p.cmd.Path)+" ignored the stop signal for 20 s and was killed")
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
// Reaching the expected number is no reason to stop: a second copy may still come.
func (e *env) result() ledger.Result {
	count := func() (int, error) { return e.db.count(e.dbName) }
	stalled, err := ledger.Settle(count, 200*time.Millisecond, 500*time.Millisecond, e.quiet, 15*time.Minute)
	if stalled > 5*time.Second {
		e.notes = append(e.notes, fmt.Sprintf("machine stalled for %s", stalled.Round(time.Second)))
	}
	check(err)
	if !e.server.proc.running() {
		check(fmt.Errorf("server is not running at the end: %s", tail(e.server.logPath())))
	}
	if !e.refused && !e.agent.proc.running() {
		check(fmt.Errorf("agent is not running at the end: %s", tail(e.agent.logPath())))
	}

	rows, err := e.db.rows(e.dbName, e.background)
	check(err)
	res := ledger.Compare(e.caused, e.written(), rows, ledger.Options{TimeTolerance: e.tolerance, Background: e.background})
	if res.Caused == 0 || res.Silent > 0 || res.Written != res.Caused {
		check(fmt.Errorf("caused %d errors, the log holds %d, %d are missing (%s)", res.Caused, res.Written, res.Silent, res.Example))
	}
	return res
}
