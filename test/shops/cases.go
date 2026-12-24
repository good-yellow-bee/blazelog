package main

import (
	"fmt"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// testCase is one situation of the test plan. It ends with everything running again.
type testCase struct {
	name, what string
	run        func(c *run)
	afterAudit bool // it tears entries or replaces files, so the numbers of all entries would not match
}

var anything = regexp.MustCompile(`^`)

// The cases, in an order that lets T10 find a shop without errors and T11 replace the agent last.
var cases = []testCase{
	{"T10", "files missing when the agent starts", func(c *run) {
		for name := range c.platform.Sources {
			if !c.missing[name] {
				c.note("%s is left out, its file was there before the agent started", name)
				c.omit[name] = true
			}
		}
		for _, to := range c.platform.outputKeys() {
			c.cause("exception", to)
		}
	}, false},
	{"T1", "errors of all kinds with traces", func(c *run) {
		c.many(200, 2, "exception", "")
		for _, to := range c.platform.otherOutputs() {
			c.many(20, 2, "exception", to)
		}
		for _, kind := range c.platform.Cases.T1 {
			c.many(20, 2, kind, "")
		}
		if c.platform.hasKind("cli") {
			c.many(5, 1, "cli", "")
		}
		if c.platform.hasKind("cron") {
			c.cause("cron", "")
		}
		if c.platform.hasKind("down") {
			c.outage(20)
		}
	}, false},
	{"T2", "one error, then a minute of silence", func(c *run) {
		for _, to := range c.platform.outputKeys() {
			c.cause("exception", to)
		}
	}, false},
	{"T3", "20 errors at the same time", func(c *run) {
		c.many(200, 20, "exception", "")
		if to := c.platform.Cases.OtherOutput; to != "" {
			c.many(100, 20, "exception", to)
		}
	}, false},
	{"T4", "an entry written in two parts", func(c *run) { c.halves("\n#1 /srv/", "blz.php(2): b()") }, false},
	{"T4-line", "the same, with the pause at a line end", func(c *run) { c.halves("\n", "#1 /srv/blz.php(2): b()") }, true},
	{"T12", "Polish letters and one line in ISO 8859-2", func(c *run) {
		hasPolish, hasLatin2 := c.platform.hasKind("polish"), c.platform.hasKind("latin2")
		if !hasPolish && !hasLatin2 && len(c.platform.Cases.T12PerOutput) == 0 && len(c.platform.Cases.T12Extra) == 0 {
			c.na("no non-ASCII kinds configured")
			return
		}
		for _, to := range c.platform.outputKeys() {
			if hasPolish {
				c.many(5, 1, "polish", to)
			}
			if hasLatin2 {
				c.cause("latin2", to)
			}
			for _, kind := range c.platform.Cases.T12PerOutput {
				c.many(5, 1, kind, to)
			}
		}
		for _, kind := range c.platform.Cases.T12Extra {
			c.many(5, 1, kind, "")
		}
	}, false},
	{"T14-spring", "time zone, the hour that is left out", func(c *run) {
		c.clockChange(time.Date(2027, 3, 28, 0, 58, 30, 0, time.UTC))
	}, false},
	{"T14-autumn", "time zone, the hour that comes twice", func(c *run) {
		c.clockChange(time.Date(2027, 10, 31, 0, 58, 30, 0, time.UTC))
	}, false},
	{"T15", "errors between other lines", func(c *run) {
		if len(c.platform.Cases.T15) == 0 {
			c.na("no noise kinds configured")
			return
		}
		for range 10 {
			for _, kind := range c.platform.Cases.T15 {
				c.cause(kind, "")
			}
			if c.platform.Trigger.Static != "" {
				for range 5 {
					must(c.shop.get(c.platform.Trigger.Static))
				}
			}
		}
		time.Sleep(time.Minute) // the agent logs its counts once a minute
		out := must(c.blazelog.compose("logs", "--no-log-prefix", "agent"))
		for line := range strings.Lines(out) {
			if c.matchesT15Source(line) {
				c.note("agent: %s", strings.TrimSpace(line))
			}
		}
	}, false},
	{"T17", "PHP-FPM that writes to stderr, as in Docker", func(c *run) {
		to := c.platform.Cases.StderrOutput
		if to == "" {
			c.na("no PHP-FPM that writes to stderr")
			return
		}
		c.many(20, 2, "exception", to)
		c.many(5, 1, "warning", to)
		c.many(5, 1, "payment", to)
	}, false},
	{"T5", "rotation by rename", func(c *run) {
		outputs := c.platform.rotateOutputs()
		if len(outputs) == 0 {
			c.na("no fixed-path log file to rotate")
			return
		}
		for _, to := range outputs {
			wait := c.meanwhile(200, 4, 80*time.Second, "exception", to)
			var deep func()
			if c.platform.hasKind("deep") {
				deep = c.meanwhile(20, 2, 80*time.Second, "deep", to) // long entries, so that some are cut by the rotation
			}
			for range 4 {
				time.Sleep(15 * time.Second)
				c.rotate(renameScript, to)
			}
			wait()
			if deep != nil {
				deep()
			}
		}
	}, false},
	{"T6", "rotation by copy and truncate", func(c *run) {
		outputs := c.platform.rotateOutputs()
		if len(outputs) == 0 {
			c.na("no fixed-path log file to rotate")
			return
		}
		for _, to := range outputs {
			wait := c.meanwhile(200, 4, 80*time.Second, "exception", to)
			for range 4 {
				time.Sleep(15 * time.Second)
				c.rotate(copyScript, to)
			}
			wait()
		}
	}, false},
	{"T6-grow", "a truncated file that outgrows its old size at once", func(c *run) {
		path := c.platform.Sources[c.platform.Outputs[""]].Path
		if strings.Contains(path, "*") {
			c.na("default log uses a file pattern, not a fixed path")
			return
		}
		smallKind := "exception"
		if c.platform.hasKind("warning") {
			smallKind = "warning"
		}
		growKind := "exception"
		if c.platform.hasKind("deep") {
			growKind = "deep"
		}
		c.many(10, 2, smallKind, "")
		time.Sleep(15 * time.Second)
		c.rotate(copyScript, "")
		c.many(3, 1, smallKind, "")
		time.Sleep(5 * time.Second)
		size := func() (n int) {
			_, err := fmt.Sscan(must(c.shop.sh("shop", `stat -c %s "$1"`, path)), &n)
			check(err)
			return n
		}
		old := size()
		defer func() {
			if now := size(); now <= old {
				c.fail("the new file has %d bytes, not more than the old one with %d", now, old)
			}
		}()
		c.rotate(copyScript, "")
		c.many(20, 1, growKind, "") // one by one: some shops overwrite files when parallel requests rotate them
	}, false},
	{"T7", "a new daily file, and a size limit where the platform has one", func(c *run) {
		daily := c.platform.Cases.Daily
		if daily.Source == "" {
			reason := daily.Reason
			if reason == "" {
				reason = "no daily log file in this platform"
			}
			c.na("%s", reason)
			return
		}
		src := c.platform.Sources[daily.Source]
		defer func() { check(c.shop.setClock(time.Time{})) }()
		midnight := nextMidnight(time.Now(), src.zone)
		c.at(midnight.Add(-40*time.Second), 15*time.Minute)
		c.cause("exception", "") // ensure the pre-midnight day's file exists before counting
		if daily.ExtraKind != "" {
			c.cause(daily.ExtraKind, "")
		}
		first := must(c.shop.files(src))
		wait := c.meanwhile(80, 4, 80*time.Second, "exception", "")
		if daily.ExtraKind != "" {
			c.steady(80, 4, 80*time.Second, daily.ExtraKind, "")
		}
		wait()
		before := must(c.shop.files(src))
		if daily.ChunkKind != "" {
			c.many(100, 4, daily.ChunkKind, "")
			if daily.AfterKind != "" {
				c.many(20, 4, daily.AfterKind, "")
			}
			after := must(c.shop.files(src))
			if len(before) <= len(first) || len(after) <= len(before) {
				label := daily.SizeLimit
				if label == "" {
					label = "the size limit"
				}
				c.fail("no new file: %d at first, %d after midnight, %d after more than %s", len(first), len(before), len(after), label)
			}
		} else if len(before) <= len(first) {
			c.fail("no new file after midnight: %d at first, %d after (did T7 run on this shop before?)", len(first), len(before))
		}
	}, false},
	{"T8-stop", "agent stopped, 50 errors, started", func(c *run) {
		wait := c.meanwhile(100, 4, 40*time.Second, "exception", "")
		time.Sleep(10 * time.Second)
		c.agent("stop")
		wait()
		c.many(50, 4, "exception", c.platform.Cases.OtherOutput)
		c.agent("start")
		c.many(10, 2, "exception", "")
	}, false},
	{"T8-kill", "agent killed, 50 errors, started; three times", func(c *run) {
		for range 3 {
			wait := c.meanwhile(100, 4, 40*time.Second, "exception", "")
			time.Sleep(20 * time.Second)
			c.agent("kill")
			wait()
			c.agent("start")
			c.many(10, 2, "exception", c.platform.Cases.OtherOutput)
		}
	}, false},
	{"T9", "5 minutes without network, 500 errors", func(c *run) { c.cut(func() {}) }, false},
	{"T9-server", "the same, the server restarts meanwhile", func(c *run) {
		c.cut(func() {
			must(c.blazelog.compose("restart", "server"))
		})
	}, false},
	{"T9-agent", "the same, the agent restarts meanwhile", func(c *run) { c.cut(func() { c.agent("restart") }) }, false},
	{"T11", "a log of 2 GB before the first start of the agent, then new errors", func(c *run) {
		source := c.platform.Outputs[""]
		path := c.platform.Sources[source].Path
		if strings.Contains(path, "*") {
			c.na("default log uses a file pattern, not a fixed path")
			return
		}
		c.agent("rm", "-f", "-s")
		must(command("", nil, "docker", "volume", "rm", c.blazelog.name+"-agent-data"))
		// Real entries of the cases before, over and over.
		size := must(c.shop.sh("shop", `
			[ -s "$1" ] || { echo "no entries in $1" >&2; exit 1; }
			while [ "$(stat -c %s "$1")" -lt 2147483648 ]; do cat "$1" > /state/big; cat /state/big >> "$1"; done
			rm /state/big; stat -c %s "$1"`, path))
		var bytes int64
		_, err := fmt.Sscan(size, &bytes)
		check(err)
		c.skip[path] = bytes
		old := []window{{time.Now().Add(-84 * time.Hour), time.Now()}}
		before := len(must(c.blazelog.rows(old)))
		check(c.blazelog.startAgent())
		time.Sleep(10 * time.Second)
		c.many(200, 4, "exception", "")
		if c.platform.hasKind("big") {
			c.cause("big", "")
		}
		if c.platform.hasKind("deep") {
			c.cause("deep", "")
		}
		c.many(5, 1, "exception", "")
		memory := c.memory()
		c.note("%d bytes before the start; memory %s", bytes, memory)
		if !strings.Contains(memory, "killed for memory: false, restarts: 0") {
			c.fail("the agent did not keep its memory limit")
		}
		c.after = func() {
			if after := len(must(c.blazelog.rows(old))); after != before {
				c.fail("the old content was read again: %d entries of that time are stored instead of %d", after, before)
			}
		}
	}, true},
}

// nextMidnight begins a day that has no log file yet, even on a shop that wrote today.
func nextMidnight(now time.Time, zone *time.Location) time.Time {
	now = now.In(zone)
	return time.Date(now.Year(), now.Month(), now.Day()+1, 0, 0, 0, 0, zone)
}

const (
	renameScript = `mv "$1" "$1.$2"; install -m 644 -o "$(stat -c %U "$1.$2")" /dev/null "$1"`
	copyScript   = `cp -p "$1" "$1.$2"; : > "$1"`
)

// rotate does the steps of logrotate for each log that has one fixed file. As there, a renamed log of
// Apache gets lines until Apache was told.
func (c *run) rotate(script, to string) {
	number := fmt.Sprint(time.Now().Unix())
	rotated := ""
	// After a rename nothing would reopen the file that keeps PHP-FPM's stderr, so it stays for T17.
	stderr := c.platform.Outputs[c.platform.Cases.StderrOutput]
	for name, src := range c.platform.Sources {
		if !strings.Contains(src.Path, "*") && (c.platform.Cases.StderrOutput == "" || name != stderr) {
			rotated += must(c.shop.sh("shop", `[ ! -s "$1" ] || { `+script+`; echo "$1"; }`, src.Path, number))
		}
	}
	if !strings.Contains(rotated, c.platform.Sources[c.platform.Outputs[to]].Path) {
		c.fail("the log was empty at a rotation")
	}
	if script == renameScript {
		time.Sleep(3 * time.Second)
		must(c.shop.compose("kill", "-s", "USR1", "shop"))
	}
}

func (c *run) matchesT15Source(line string) bool {
	if c.platform.Cases.T15Source != "" {
		return strings.Contains(line, "source "+c.platform.Cases.T15Source+": ")
	}
	for name := range c.platform.Sources {
		if strings.Contains(line, "source "+name+": ") {
			return true
		}
	}
	return false
}

// halves writes entries in two parts, the only ones that no shop wrote.
func (c *run) halves(first, second string) {
	src := c.platform.halfSource()
	if !c.platform.hasKind("half") || src == nil {
		c.na("no half-entry source configured")
		return
	}
	for range 5 {
		id, req := c.add("half", "")
		now := time.Now()
		req.fact = fact{ID: id, Time: now.Unix(), Class: "RuntimeException", File: "/srv/blz.php", Line: 3}
		head := "[" + now.UTC().Format("02-Jan-2006 15:04:05") + " UTC] PHP Fatal error:  Uncaught RuntimeException: " + id +
			" half in /srv/blz.php:3\nStack trace:\n#0 /srv/blz.php(1): a()"
		must(c.shop.sh("shop", `[ -f "$1" ] || install -m 666 /dev/null "$1"; printf %s "$2" >> "$1"; sleep 2; printf '%s\n' "$3" >> "$1"`,
			src.Path, head+first, second+"\n#2 {main}\n  thrown in /srv/blz.php on line 3"))
		time.Sleep(3 * time.Second)
	}
}

// clockChange causes errors in the minutes around a change of the clock, which is at one o'clock UTC.
func (c *run) clockChange(from time.Time) {
	defer func() { check(c.shop.setClock(time.Time{})) }()
	c.at(from, 30*time.Minute)
	c.cause("exception", "")                                                  // alone: of two at once in a new day some shops write only one
	c.windows = []window{{from.Add(-2 * time.Hour), from.Add(2 * time.Hour)}} // finds a time that is an hour off too
	outputs := c.platform.outputKeys()
	waits := make([]func(), 0, len(outputs))
	for _, to := range outputs {
		waits = append(waits, c.meanwhile(20, 2, 3*time.Minute, "exception", to))
	}
	if c.platform.hasKind("plain") {
		c.steady(20, 2, 3*time.Minute, "plain", "")
	}
	for _, wait := range waits {
		wait()
	}
}

func (c *run) agent(args ...string) {
	must(c.blazelog.compose(append(append([]string{"--profile", "agent"}, args...), "agent")...))
}

func (c *run) network(verb string) {
	must(command("", nil, "docker", "network", verb, c.blazelog.name, c.blazelog.container("agent")))
}

// cut takes the agent off its network for 5 minutes, with 500 errors meanwhile.
func (c *run) cut(halfway func()) {
	c.patience = 3 * time.Minute
	begin := time.Now()
	c.network("disconnect")
	func() {
		defer c.network("connect")
		wait := c.meanwhile(500, 6, 4*time.Minute, "exception", "")
		time.Sleep(2 * time.Minute)
		halfway()
		wait()
		time.Sleep(time.Until(begin.Add(5 * time.Minute)))
	}()
	c.many(10, 2, "exception", "")
}

// memory says how much the agent uses and whether its limit was ever hit.
func (c *run) memory() string {
	name := c.blazelog.container("agent")
	used := must(command("", nil, "docker", "stats", "--no-stream", "--format", "{{.MemUsage}}", name))
	state := must(command("", nil, "docker", "inspect", "--format", "killed for memory: {{.State.OOMKilled}}, restarts: {{.RestartCount}}", name))
	return strings.TrimSpace(used) + ", " + strings.TrimSpace(state)
}

// missingSources names the sources that have no file yet.
func missingSources(s *shop, p *platform) (map[string]bool, error) {
	out := map[string]bool{}
	for name, src := range p.Sources {
		files, err := s.files(src)
		if err != nil {
			return nil, err
		}
		out[name] = len(files) == 0
	}
	return out, nil
}

// saveLogs keeps the logs of both sides for the search after a failure.
func (d *driver) saveLogs() {
	save := func(p *project, service string) {
		out, err := p.compose("--profile", "*", "logs", "--no-log-prefix", service)
		if err != nil {
			out += err.Error()
		}
		if err := os.WriteFile(filepath.Join(d.work, service+".log"), []byte(out), 0o600); err != nil {
			log.Print(err)
		}
	}
	if d.shop != nil {
		save(&d.shop.project, "shop")
		if service := d.platform.Trigger.Outage.Service; service != "" {
			save(&d.shop.project, service)
		}
	}
	if d.blazelog != nil {
		save(&d.blazelog.project, "agent")
		save(&d.blazelog.project, "server")
	}
}
