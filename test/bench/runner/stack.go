//go:build bench

package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/good-yellow-bee/blazelog/test/bench/ledger"
)

const clickhouseUser = "bench"

// clickhouse queries the database directly, past the server under test.
type clickhouse struct{ host string }

func (c clickhouse) query(db, sql string) (io.ReadCloser, error) {
	req, err := http.NewRequest(http.MethodPost, "http://"+c.host+":8123/", strings.NewReader(sql))
	if err != nil {
		return nil, err
	}
	req.Header.Set("X-ClickHouse-User", clickhouseUser)
	req.Header.Set("X-ClickHouse-Key", os.Getenv("CLICKHOUSE_PASSWORD"))
	req.Header.Set("X-ClickHouse-Database", db)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		defer resp.Body.Close()
		body, _ := io.ReadAll(resp.Body)
		return nil, fmt.Errorf("clickhouse: %s: %s", resp.Status, body)
	}
	return resp.Body, nil
}

func (c clickhouse) exec(db, sql string) error {
	body, err := c.query(db, sql)
	if err != nil {
		return err
	}
	return body.Close()
}

func (c clickhouse) count(db string) (int, error) {
	body, err := c.query(db, "SELECT count() FROM logs FORMAT TSV")
	if err != nil {
		return 0, err
	}
	defer body.Close()
	var n int
	_, err = fmt.Fscan(body, &n)
	return n, err
}

// rows returns the stored entries, with onlyIDs without those nobody caused.
func (c clickhouse) rows(db string, onlyIDs bool) ([]ledger.Row, error) {
	where := ""
	if onlyIDs {
		where = "WHERE position(raw, 'BLZ-') + position(message, 'BLZ-') + position(fields, 'BLZ-') > 0 "
	}
	body, err := c.query(db, "SELECT raw, message, fields, toUnixTimestamp64Milli(timestamp) AS ms FROM logs "+where+"FORMAT JSONEachRow SETTINGS output_format_json_quote_64bit_integers = 0")
	if err != nil {
		return nil, err
	}
	defer body.Close()
	var rows []ledger.Row
	dec := json.NewDecoder(bufio.NewReaderSize(body, 1<<20))
	for {
		var r struct {
			Raw, Message, Fields string
			MS                   int64
		}
		if err := dec.Decode(&r); errors.Is(err, io.EOF) {
			return rows, nil
		} else if err != nil {
			return nil, err
		}
		row := ledger.Row{Raw: r.Raw, Message: r.Message, Time: time.UnixMilli(r.MS)}
		if r.Fields != "" {
			var fields map[string]any
			if err := json.Unmarshal([]byte(r.Fields), &fields); err != nil {
				return nil, fmt.Errorf("fields column: %w", err)
			}
			row.Extra = texts(fields, nil)
			if trace, ok := fields["stack_trace"]; ok {
				if row.Trace, ok = trace.(string); !ok {
					return nil, fmt.Errorf("stack_trace is not a text: %v", trace)
				}
			}
		}
		rows = append(rows, row)
	}
}

func texts(v any, out []string) []string {
	switch v := v.(type) {
	case string:
		return append(out, v)
	case []any:
		for _, x := range v {
			out = texts(x, out)
		}
	case map[string]any:
		for _, x := range v {
			out = texts(x, out)
		}
	}
	return out
}

// process is one run of the server or the agent, logging to a file. Its secrets come from run.sh through the environment.
type process struct {
	cmd     *exec.Cmd
	logPath string
	done    chan struct{}
}

func startProcess(dir, name, logPath string, args ...string) (*process, error) {
	out, err := os.OpenFile(logPath, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return nil, err
	}
	defer out.Close()
	cmd := exec.Command(name, args...)
	cmd.Dir, cmd.Stdout, cmd.Stderr = dir, out, out
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	p := &process{cmd: cmd, logPath: logPath, done: make(chan struct{})}
	go func() {
		_ = cmd.Wait() // the exit code is read from ProcessState
		close(p.done)
	}()
	return p, nil
}

func (p *process) running() bool {
	select {
	case <-p.done:
		return false
	default:
		return true
	}
}

// stop signals the process and waits; one that ignores the signal is killed, as a service manager does.
func (p *process) stop(sig syscall.Signal) (obeyed bool) {
	_ = p.cmd.Process.Signal(sig) // it may exit in between
	select {
	case <-p.done:
		return true
	case <-time.After(20 * time.Second):
		p.kill()
		return false
	}
}

// crashed reports an end that is neither a normal one (0) nor a refusal with an error (1).
func (p *process) crashed() bool {
	return !p.running() && p.cmd.ProcessState.ExitCode() != 0 && p.cmd.ProcessState.ExitCode() != 1
}

func (p *process) kill() {
	_ = p.cmd.Process.Kill() // it may have exited
	<-p.done
}

type server struct {
	dir, grpc, http string
	clickhouse      string // address given to the server, normally a proxy
	db              string
	flush           string // empty: the product default
	maxBuffer       int    // 0: the product default
	proc            *process
}

func (s *server) logPath() string { return filepath.Join(s.dir, "server.log") }

func (s *server) launch() error {
	cfg := fmt.Sprintf(`server:
  grpc_address: %q
  http_address: %q
  allow_insecure: true
metrics: {enabled: false}
database: {path: %q}
clickhouse:
  enabled: true
  addresses: [%q]
  database: %q
  username: %s
  password_env: CLICKHOUSE_PASSWORD
`, s.grpc, s.http, filepath.Join(s.dir, "server.db"), s.clickhouse, s.db, clickhouseUser)
	if s.flush != "" {
		cfg += "  flush_interval: " + s.flush + "\n"
	}
	if s.maxBuffer > 0 {
		cfg += fmt.Sprintf("  max_buffer_size: %d\n", s.maxBuffer)
	}
	path := filepath.Join(s.dir, "server.yaml")
	if err := os.WriteFile(path, []byte(cfg), 0o600); err != nil {
		return err
	}
	dbPath := filepath.Join(s.dir, "server.db")
	dbExists := false
	for _, p := range []string{dbPath, dbPath + "-wal", dbPath + "-shm", dbPath + "-journal"} {
		if _, err := os.Stat(p); err == nil {
			dbExists = true
			break
		}
	}
	if !dbExists {
		initCmd := exec.Command(filepath.Join(binDir, "server"), "init-db", "-c", path)
		if out, err := initCmd.CombinedOutput(); err != nil {
			return fmt.Errorf("init-db: %w: %s", err, out)
		}
	}
	var err error
	s.proc, err = startProcess(s.dir, filepath.Join(binDir, "server"), s.logPath(), "-c", path, "-a", s.grpc)
	return err
}

func (s *server) start() error {
	if err := s.launch(); err != nil {
		return err
	}
	for deadline := time.Now().Add(60 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		if !s.proc.running() {
			return fmt.Errorf("server exited: %s", tail(s.logPath()))
		}
		if c, err := net.DialTimeout("tcp", s.grpc, time.Second); err == nil {
			_ = c.Close()
			return s.registerAgent()
		}
	}
	return errors.New("server does not listen after 60 s")
}

func keyPath(dir string) string { return filepath.Join(dir, "agent.key") }

// registerAgent makes the key of the agent at the first start of its server.
func (s *server) registerAgent() error {
	if _, err := os.Stat(keyPath(s.dir)); !errors.Is(err, os.ErrNotExist) {
		return err
	}
	var key []byte
	for _, args := range [][]string{
		{"project", "create", "--name", "bench"},
		{"agent", "create", "--name", "bench", "--id", "bench", "--project", "bench"},
	} {
		cmd := exec.Command(filepath.Join(binDir, "blazectl"), append(args, "--db", filepath.Join(s.dir, "server.db"))...)
		var err error
		if key, err = cmd.Output(); err != nil {
			var exit *exec.ExitError
			if errors.As(err, &exit) {
				return fmt.Errorf("%s: %w: %s", strings.Join(args, " "), err, exit.Stderr)
			}
			return err
		}
	}
	return os.WriteFile(keyPath(s.dir), key, 0o600)
}

type source struct{ typ, path string }

type agent struct {
	dir, server string
	sources     []source
	batch       int  // 0: the product default
	reconnect   bool // reconnect fast, so a short outage does not need a long wait
	parsers     string
	startAt     string // empty: the product default
	timezone    string // of all sources; empty: the product default
	proc        *process
}

func (a *agent) logPath() string    { return filepath.Join(a.dir, "agent.log") }
func (a *agent) bufferPath() string { return filepath.Join(a.dir, "buffer", "buffer.dat") }

func (a *agent) start() error {
	cfg := fmt.Sprintf("server: {address: %q, tls: {enabled: false}}\nagent:\n  id: bench\n  name: bench\n  key_file: %q\n", a.server, keyPath(a.dir))
	if a.batch > 0 {
		cfg += fmt.Sprintf("  batch_size: %d\n", a.batch)
	}
	cfg += fmt.Sprintf("reliability:\n  buffer_dir: %q\n", filepath.Join(a.dir, "buffer"))
	if a.reconnect {
		cfg += "  heartbeat_interval: 2s\n  reconnect_initial: 500ms\n  reconnect_max: 2s\n"
	}
	cfg += "masking: {enabled: false}\n" + a.parsers + "sources:\n" // texts are compared word for word
	for i, s := range a.sources {
		cfg += fmt.Sprintf("  - {name: s%d, type: %q, path: %q, follow: true, start_at: %q, timezone: %q}\n", i, s.typ, s.path, a.startAt, a.timezone)
	}
	path := filepath.Join(a.dir, "agent.yaml")
	if err := os.WriteFile(path, []byte(cfg), 0o600); err != nil {
		return err
	}
	var err error
	a.proc, err = startProcess(a.dir, filepath.Join(binDir, "agent"), a.logPath(), "-c", path, "-v")
	return err
}

func tail(path string) string {
	data, err := os.ReadFile(path)
	if err != nil {
		return err.Error()
	}
	if len(data) > 600 {
		data = data[len(data)-600:]
	}
	return string(data)
}
