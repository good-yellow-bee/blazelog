//go:build bench

package main

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"
	_ "time/tzdata" // the zone cases must not depend on the machine
)

// testCase is one situation. Its run function ends with everything up again, so what is
// missing afterwards is lost and not merely late.
type testCase struct {
	name string
	full bool // only in the full part
	run  func(e *env)
}

// First lines of entries, per log layout.
var (
	bracket    = regexp.MustCompile(`^\[`)
	nginxStart = regexp.MustCompile(`^\d{4}/`)
)

var cases = []testCase{
	// Reading files
	{"append-one-line", false, func(e *env) {
		w := e.file("magento")
		e.up()
		w.pace(2000, 1000)
	}},
	{"existing-content-at-start", false, func(e *env) {
		w := e.file("magento")
		e.agent.startAt = "beginning"
		w.burst(500)
		e.up()
		w.burst(500)
	}},
	{"missing-file-at-start", false, func(e *env) {
		w := e.file("magento")
		e.source("magento", e.path("late.log"))
		e.mayMiss(e.path("late.log"))
		e.up()
		w.burst(100)
		e.writer("late.log").burst(100)
	}},
	{"path-pattern", false, func(e *env) {
		w := e.writer("x.log")
		e.source("magento", e.path("*.log"))
		e.mayMiss(e.path("*.log"))
		e.up()
		w.burst(100)
	}},
	{"daily-new-file", false, func(e *env) {
		w := e.writer("prod-2026-01-01.log")
		e.source("magento", e.path("prod-*.log"))
		e.mayMiss(e.path("prod-*.log"))
		e.up()
		w.burst(100)
		e.writer("prod-2026-01-02.log").burst(100)
	}},
	{"rotate-rename", false, func(e *env) {
		w := e.file("magento")
		e.up()
		for i := range 10 {
			w.pace(300, 600)
			w.rename(i).Close()
		}
		w.pace(300, 600)
	}},
	{"rotate-rename-late-lines", false, func(e *env) {
		w := e.file("magento")
		e.up()
		for i := range 10 {
			w.pace(100, 600)
			old := w.rename(i)
			fresh := w.f
			w.f = old // the program has not reopened the file yet
			w.write(20)
			time.Sleep(300 * time.Millisecond)
			old.Close()
			w.f = fresh
		}
		w.pace(100, 600)
	}},
	{"rotate-rename-burst", false, func(e *env) {
		w := e.file("magento")
		e.up()
		w.burst(20000)
		w.rename(1).Close()
		w.burst(100)
	}},
	{"rotate-rename-inside-trace", false, func(e *env) {
		w := e.traces()
		e.up()
		for i := range 5 {
			w.burst(5)
			head, rest, _ := strings.Cut(w.entry(), "\n")
			w.raw(head + "\n")
			old := w.rename(i)
			_, err := old.WriteString(rest)
			check(err)
			time.Sleep(300 * time.Millisecond)
			old.Close()
		}
		w.burst(5)
	}},
	{"rotate-rename-no-file-events", false, func(e *env) {
		// A linked file gives no events in the watched folder, like a network mount.
		w := e.writer("x.log")
		link := filepath.Join(e.dir, "links", "x.log")
		check(os.MkdirAll(filepath.Dir(link), 0o755))
		check(os.Symlink(w.path, link))
		e.source("magento", link)
		e.up()
		w.burst(1000)
		time.Sleep(time.Second)
		w.rename(1).Close()
		w.burst(100)
		time.Sleep(time.Second)
		w.burst(100)
	}},
	{"rotate-copytruncate", false, func(e *env) {
		w := e.file("magento")
		e.up()
		for i := range 10 {
			w.pace(300, 600)
			time.Sleep(50 * time.Millisecond)
			w.copyTruncate(i)
		}
		w.pace(300, 600)
	}},
	{"rotate-copytruncate-burst", false, func(e *env) {
		w := e.file("magento")
		e.up()
		w.burst(20000)
		w.copyTruncate(1)
		w.burst(100)
	}},
	{"copytruncate-quick-regrowth", false, func(e *env) {
		w := e.file("magento")
		e.up()
		w.burst(50)
		time.Sleep(time.Second)
		w.copyTruncate(1)
		w.burst(150)
	}},
	{"last-entry-then-silence", false, func(e *env) {
		w := e.file("magento")
		e.up()
		w.write(1)
	}},
	{"slow-write", false, func(e *env) {
		w := e.file("magento")
		e.up()
		w.slow(1)
	}},
	{"slow-write-trace", false, func(e *env) {
		w := e.traces()
		e.up()
		w.slow(2)
	}},
	{"parallel-writers", false, func(e *env) {
		w := e.file("magento")
		e.up()
		w.parallel(20, 10)
	}},
	{"parallel-writers-trace", false, func(e *env) {
		w := e.traces()
		e.up()
		w.parallel(20, 10)
	}},

	// Stops of the agent
	{"agent-stop-gap", false, func(e *env) {
		w := e.file("magento")
		e.up()
		w.burst(200)
		e.waitStored(200)
		e.stop(e.agent.proc, syscall.SIGTERM)
		w.burst(300)
		e.startAgent()
		w.burst(200)
	}},
	{"agent-stop-midstream", false, func(e *env) {
		w := e.file("magento")
		e.up()
		// One stop loses entries only about every fifth time, sixty show it in every run.
		for range 60 {
			w.pace(50, 1300)
			time.Sleep(50 * time.Millisecond)
			e.stop(e.agent.proc, syscall.SIGTERM)
			e.startAgent()
		}
	}},
	{"agent-kill-midstream", false, func(e *env) {
		w := e.file("magento")
		e.up()
		w.burst(200)
		e.waitStored(200)
		w.burst(50)
		e.stop(e.agent.proc, syscall.SIGKILL) // the last lines may be read, on disk or sent, but not stored
		e.startAgent()
	}},
	{"agent-kill-early-in-resend", false, func(e *env) { e.killDuringResend(3000) }},
	{"agent-kill-late-in-resend", false, func(e *env) { e.killDuringResend(1000) }},
	{"agent-buffer-cut", false, func(e *env) {
		w := e.file("magento")
		e.up()
		e.network.cut()
		time.Sleep(500 * time.Millisecond)
		w.burst(50)
		time.Sleep(2500 * time.Millisecond)
		e.stop(e.agent.proc, syscall.SIGKILL)
		info, err := os.Stat(e.agent.bufferPath())
		check(err)
		if info.Size() < 1000 {
			check(fmt.Errorf("agent buffer holds only %d bytes, nothing to cut", info.Size()))
		}
		check(os.Truncate(e.agent.bufferPath(), info.Size()-5))
		check(e.network.open())
		e.startAgent()
	}},
	{"agent-start-before-server", false, func(e *env) {
		w := e.file("magento")
		check(e.agent.start())
		time.Sleep(time.Second)
		w.burst(300)
		time.Sleep(4 * time.Second)
		check(e.server.start())
		e.waitAgent(0)
		w.burst(100)
	}},

	// Stops of the server, the database and the network
	{"server-stop-quiet", false, func(e *env) { e.serverStop(syscall.SIGTERM, 300, 0) }},
	{"server-stop-outage", false, func(e *env) { e.serverStop(syscall.SIGTERM, 1500, 500) }},
	{"server-kill-outage", false, func(e *env) { e.serverStop(syscall.SIGKILL, 1500, 500) }},
	{"server-kill-during-resend", false, func(e *env) {
		w := e.file("magento")
		w.format = magentoText(strings.Repeat("x", 300))
		e.server.flush = "60s" // full batches of 1000 only, so the rest is surely unsaved
		e.up()
		e.network.cut()
		time.Sleep(500 * time.Millisecond)
		w.burst(10000)
		time.Sleep(4 * time.Second)
		check(e.network.open())
		e.network.limit(3 << 20)
		e.waitStored(1000)
		time.Sleep(2 * time.Second)
		e.stop(e.server.proc, syscall.SIGKILL)
		e.network.cut()
		check(e.network.open())
		e.server.flush = "1s"
		check(e.server.start())
	}},
	{"database-outage", false, func(e *env) {
		w := e.file("magento")
		e.quiet = storeRetry
		e.up()
		w.burst(100)
		e.store.cut()
		w.pace(2000, 200)
		check(e.store.open())
		w.pace(200, 200)
	}},
	{"database-outage-long", false, func(e *env) {
		w := e.file("magento")
		e.quiet = storeRetry
		e.server.maxBuffer = 2000 // a long outage in short time
		e.up()
		e.store.cut()
		w.pace(5000, 1000)
		time.Sleep(3 * time.Second)
		check(e.store.open())
	}},
	{"database-outage-server-stop", false, func(e *env) {
		w := e.file("magento")
		e.quiet = storeRetry
		e.up()
		e.store.cut()
		w.burst(500)
		time.Sleep(3 * time.Second)
		e.stop(e.server.proc, syscall.SIGTERM)
		check(e.server.launch()) // it may refuse to run without its database
		time.Sleep(5 * time.Second)
		check(e.store.open())
		if !e.server.proc.running() {
			if e.server.proc.crashed() {
				check(fmt.Errorf("server crashed without its database: %s", tail(e.server.logPath())))
			}
			check(e.server.start())
		}
	}},
	{"network-silent", false, func(e *env) {
		w := e.file("magento")
		e.up()
		w.burst(100)
		e.waitStored(100)
		e.network.stall(true)
		w.pace(500, 100)
		e.network.stall(false)
	}},
	{"network-cut", false, func(e *env) {
		w := e.file("magento")
		e.up()
		w.burst(100)
		e.waitStored(100)
		e.network.stall(true) // what was sent last never arrives
		w.pace(200, 100)
		time.Sleep(1500 * time.Millisecond)
		e.network.cut()
		w.pace(500, 100)
		check(e.network.open())
	}},
	{"network-cut-agent-stop", false, func(e *env) {
		w := e.file("magento")
		e.up()
		w.burst(100)
		e.waitStored(100)
		e.network.cut()
		time.Sleep(500 * time.Millisecond)
		w.burst(300)
		time.Sleep(2 * time.Second)
		e.stop(e.agent.proc, syscall.SIGTERM)
		check(e.network.open())
		e.startAgent()
	}},
	{"agent-batch-500", false, func(e *env) {
		w := e.file("magento")
		e.agent.batch = 500
		e.quiet = 12 * time.Second
		e.up()
		w.burst(5000)
	}},

	// Content of the lines
	{"long-lines-60k", false, longLines(5, 60_000)},
	{"long-lines-100k", false, longLines(5, 100_000)},
	{"long-lines-900k", false, longLines(5, 900_000)},
	{"long-lines-1500k", false, longLines(5, 1_500_000)},
	{"long-lines-5m", false, longLines(3, 5_000_000)},
	{"many-lines-50k", false, longLines(100, 50_000)},
	{"polish-text", false, func(e *env) {
		w := e.file("magento")
		w.format = magentoText("Zażółć gęślą jaźń ŁÓDŹ 😀")
		e.up()
		w.burst(100)
	}},
	{"other-encoding", false, func(e *env) {
		w := e.file("magento")
		e.quiet = 12 * time.Second
		e.up()
		var b strings.Builder
		for i := range 1000 {
			w.format = magento
			if i%100 == 50 {
				w.format = magentoText("Za\xbf\xf3\xb3\xe6") // ISO-8859-2
			}
			b.WriteString(w.entry())
		}
		w.raw(b.String())
		w.format = magento
		time.Sleep(5 * time.Second)
		w.burst(100)
	}},
	{"windows-line-ends", false, func(e *env) {
		w := e.file("magento")
		e.up()
		for range 50 {
			w.raw(strings.TrimSuffix(w.entry(), "\n") + "\r\n")
		}
	}},
	{"last-line-without-end", false, func(e *env) {
		w := e.file("magento")
		e.up()
		w.burst(50)
		w.raw(strings.TrimSuffix(w.entry(), "\n"))
	}},
	{"unreadable-lines", false, func(e *env) {
		w := e.file("magento")
		w.age, e.tolerance = 0, time.Minute // such a line has no time of its own
		e.start = bracket
		e.up()
		unreadable := func(id string) string { return "PHP Warning: " + id + " something" }
		w.format = func(id string, _ time.Time) string { return unreadable(id) }
		w.burst(1) // nothing before it: an entry of its own
		w.format = func(id string, t time.Time) string { return magento(id, t) + "\n" + unreadable(id) }
		w.burst(50) // like a trace, it belongs to the entry before it
	}},
	{"trace-5000-lines", false, func(e *env) {
		w := e.traces()
		w.format = func(id string, t time.Time) string {
			var b strings.Builder
			b.WriteString("[" + t.UTC().Format(monologTime) + "] main.CRITICAL: " + id + " Deep\nStack trace:")
			for i := range 5000 {
				fmt.Fprintf(&b, "\n#%d /srv/shop/deep.php(%d): step('%s')", i, i, id)
			}
			return b.String()
		}
		e.up()
		w.burst(2)
	}},

	// Entries of several lines, per source type
	{"multiline-magento", false, typed("magento", bracket, magentoTrace)},
	{"multiline-prestashop", false, typed("prestashop", bracket, func(id string, t time.Time) string {
		return withTrace("["+t.UTC().Format(symfonyTime)+"] request.CRITICAL: "+id+" Uncaught PHP Exception", id) + "\n  [] []"
	})},
	{"multiline-wordpress", false, typed("wordpress", bracket, func(id string, t time.Time) string {
		return withTrace("["+t.UTC().Format(phpTime)+" UTC] PHP Fatal error:  Uncaught Error: "+id+" in /srv/shop/a.php:12", id) + "\n  thrown in /srv/shop/a.php on line 12"
	})},
	{"multiline-custom", false, func(e *env) {
		e.agent.parsers = `parsers:
  - name: bench
    pattern: '^(?P<timestamp>\S+) (?P<level>\w+) (?P<message>.*)$'
    start_pattern: '^\d{4}-'
    level_field: level
    message_field: message
`
		typed("bench", regexp.MustCompile(`^\d{4}-`), func(id string, t time.Time) string {
			return withTrace(t.UTC().Format(time.RFC3339)+" ERROR "+id+" boom", id)
		})(e)
	}},
	{"multiline-nginx-error", false, typed("nginx", nginxStart, nginxError)},
	{"multiline-nginx-error-named", false, typed("nginx-error", nginxStart, nginxError)},
	{"multiline-apache-error-named", false, typed("apache-error", bracket, func(id string, t time.Time) string {
		return withTrace("["+t.UTC().Format("Mon Jan 02 15:04:05.000000 2006")+"] [php:error] [pid 12:tid 13] [client 192.0.2.4:55] PHP Fatal error: "+id, id)
	})},
	{"one-line-nginx-access", false, typed("nginx", nil, access)},
	{"one-line-apache-access", false, typed("apache", nil, access)},
	{"one-line-prestashop-iso-time", false, typed("prestashop", nil, func(id string, t time.Time) string {
		return "[" + t.UTC().Format(monologTime) + "] request.CRITICAL: " + id + " Uncaught PHP Exception [] []"
	})},

	// Time zones
	{"time-magento-offset", false, typed("magento", nil, func(id string, t time.Time) string {
		return "[" + t.In(warsaw).Format(monologTime) + "] main.ERROR: " + id + " x [] []"
	})},
	{"time-nginx-offset", false, typed("nginx", nil, func(id string, t time.Time) string {
		return strings.Replace(access(id, t), t.UTC().Format(accessTime), t.In(warsaw).Format(accessTime), 1)
	})},
	{"time-prestashop-local", false, func(e *env) {
		e.agent.timezone = "Europe/Warsaw"
		typed("prestashop", nil, func(id string, t time.Time) string {
			return "[" + t.In(warsaw).Format(symfonyTime) + "] app.ERROR: " + id + " x [] []"
		})(e)
	}},
	{"time-wordpress-utc", false, typed("wordpress", nil, phpWarning(time.UTC, "UTC"))},
	{"time-wordpress-short-name", false, typed("wordpress", nil, phpWarning(time.FixedZone("CET", 3600), "CET"))},
	{"time-wordpress-zone-name", false, typed("wordpress", nil, phpWarning(warsaw, "Europe/Warsaw"))},

	// The same faults with the default settings and real durations
	{"server-stop-60s", true, func(e *env) { e.outage(syscall.SIGTERM) }},
	{"server-kill-60s", true, func(e *env) { e.outage(syscall.SIGKILL) }},
	{"database-outage-60s", true, func(e *env) { e.databaseOutage(200) }},
	{"database-outage-60s-heavy", true, func(e *env) { e.databaseOutage(5000) }},
	{"network-silent-5min", true, func(e *env) { e.networkOutage(func() { e.network.stall(true) }) }},
	{"network-cut-5min", true, func(e *env) { e.networkOutage(e.network.cut) }},
	{"quiet-shop-5min", true, func(e *env) {
		w := e.defaults()
		e.up()
		w.burst(50)
		time.Sleep(303 * time.Second)
		w.pace(200, 30)
	}},
	{"existing-log-2gb", true, func(e *env) {
		w := e.file("magento")
		line := strings.TrimSuffix(magento("old", time.Now()), "[] []") + strings.Repeat("x", 100) + " [] []\n"
		block := strings.Repeat(line, 1<<20/len(line))
		for range 2048 {
			w.raw(block)
		}
		e.background = true // the old lines carry no ID
		e.up()
		w.pace(200, 100)
	}},
}

var warsaw = func() *time.Location {
	loc, err := time.LoadLocation("Europe/Warsaw")
	if err != nil {
		panic(err)
	}
	return loc
}()

func typed(typ string, start *regexp.Regexp, f format) func(*env) {
	return func(e *env) {
		w := e.file(typ)
		w.format = f
		e.start = start
		e.up()
		w.burst(20)
	}
}

func nginxError(id string, t time.Time) string {
	return withTrace(t.UTC().Format("2006/01/02 15:04:05")+` [error] 12#12: *3 FastCGI sent in stderr: "PHP message: `+id+" Fatal", id) +
		`" while reading response header from upstream, client: 192.0.2.4, server: shop.example.com`
}

func phpWarning(loc *time.Location, zone string) format {
	return func(id string, t time.Time) string {
		return "[" + t.In(loc).Format(phpTime) + " " + zone + "] PHP Warning:  " + id + " in /srv/shop/a.php on line 12"
	}
}

func longLines(n, size int) func(*env) {
	return func(e *env) {
		w := e.file("magento")
		e.quiet = 12 * time.Second
		e.up()
		w.format = magentoText(strings.Repeat("ż", size/2))
		w.burst(n)
		time.Sleep(1500 * time.Millisecond) // the short lines go into the next batch
		w.format = magento
		w.burst(20)
	}
}

func (e *env) traces() *writer {
	w := e.file("magento")
	w.format = magentoTrace
	e.start = bracket
	return w
}

// slow writes 5 entries, each in two parts with a pause; it splits in the middle of the given line.
func (w *writer) slow(line int) {
	for range 5 {
		text := w.entry()
		cut := 0
		for range line - 1 {
			cut += strings.Index(text[cut:], "\n") + 1
		}
		cut += strings.Index(text[cut:], "\n") / 2
		w.raw(text[:cut])
		time.Sleep(2 * time.Second)
		w.raw(text[cut:])
	}
}

func (w *writer) parallel(writers, each int) {
	broken := make(chan any)
	for range writers {
		go func() {
			defer func() { broken <- recover() }()
			for range each {
				w.raw(w.entry())
				time.Sleep(10 * time.Millisecond)
			}
		}()
	}
	var first any
	for range writers {
		if p := <-broken; first == nil {
			first = p
		}
	}
	if first != nil {
		panic(first)
	}
}

// killDuringResend kills the agent after it sent about 500 of n buffered entries.
func (e *env) killDuringResend(n int) {
	w := e.file("magento")
	w.format = magentoText(strings.Repeat("x", 1000))
	e.up()
	w.burst(100)
	e.waitStored(100)
	e.network.cut()
	time.Sleep(500 * time.Millisecond)
	w.burst(n)
	time.Sleep(2500 * time.Millisecond)
	check(e.network.open())
	e.network.limit(1 << 20)
	e.waitStored(200)
	time.Sleep(2 * time.Second)
	e.stop(e.agent.proc, syscall.SIGKILL)
	e.network.cut()
	check(e.network.open())
	e.startAgent()
}

// serverStop stops the server while its last entries are not in the database yet.
func (e *env) serverStop(sig syscall.Signal, before, during int) {
	w := e.file("magento")
	e.server.flush = "60s"
	e.up()
	w.burst(before)
	e.waitStored(before / 1000 * 1000)
	time.Sleep(2500 * time.Millisecond)
	e.stop(e.server.proc, sig)
	w.burst(during)
	time.Sleep(5 * time.Second)
	e.server.flush = "1s"
	check(e.server.start())
}

// storeRetry is longer than the agent waits before it tries again when the server cannot store.
const storeRetry = 15 * time.Second

// defaults takes the product's own settings instead of the quick ones.
func (e *env) defaults() *writer {
	e.server.flush = ""
	e.agent.reconnect = false
	e.quiet = 60 * time.Second // the longest pause before a new connection is 30 s
	return e.file("magento")
}

func (e *env) outage(sig syscall.Signal) {
	w := e.defaults()
	e.up()
	stop := w.background(200)
	time.Sleep(13 * time.Second) // between two flushes, which come every 5 s
	e.stop(e.server.proc, sig)
	time.Sleep(60 * time.Second)
	check(e.server.start())
	time.Sleep(45 * time.Second)
	stop()
}

func (e *env) databaseOutage(rate int) {
	w := e.defaults()
	e.up()
	stop := w.background(rate)
	time.Sleep(8 * time.Second)
	e.store.cut()
	time.Sleep(60 * time.Second)
	check(e.store.open())
	time.Sleep(30 * time.Second)
	stop()
}

func (e *env) networkOutage(begin func()) {
	w := e.defaults()
	e.up()
	w.burst(100)
	e.waitStored(100)
	begin()
	w.pace(500, 2)
	time.Sleep(50 * time.Second)
	check(e.network.open())
}
