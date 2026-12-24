package main

import (
	"encoding/json"
	"fmt"
	"log"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/good-yellow-bee/blazelog/test/bench/ledger"
)

// driver runs cases against one shop and one install.
type driver struct {
	platform *platform
	blazelog *blazelog
	shop     *shop
	work     string
	commit   string           // of the frozen source, only for the long run
	tag      string           // tells the IDs of this run from others
	missing  map[string]bool  // sources without a file when the agent started
	before   map[string]int   // entries each source had then
	runs     []*run           // compared so far
	skip     map[string]int64 // bytes at the begin of a file that hold no entry of a case
	results  []*result
}

// result is one line of the report.
type result struct {
	Case, Source string // without a source: notes of the whole case
	ledger.Result
	Notes  []string
	Failed bool // the case did not do what it is there for
	NA     bool // the case does not apply to this platform
}

func (r *result) ok() bool {
	return !r.Failed && (r.NA || r.Source == "" || r.Lost+r.Doubled+r.Damaged+r.Silent == 0 && r.Caused > 0)
}

// counts is the line of a source in the log and in a checkpoint.
func (r *result) counts() string {
	return fmt.Sprintf("%-14s caused %d written %d read %d lost %d doubled %d damaged %d %s",
		r.Source, r.Caused, r.Written, r.Read, r.Lost, r.Doubled, r.Damaged, r.Example)
}

// request is one error the driver asked for.
type request struct {
	kind, to string
	status   int // of the answer; 0: not caused by a request
	fact     fact
}

// run is one case while it runs.
type run struct {
	*driver
	name     string
	patience time.Duration // how long a missing entry is waited for
	windows  []window      // times the errors may have; empty: now
	notes    []string
	failed   bool
	naReason string
	after    func()          // runs when the entries were compared
	omit     map[string]bool // sources this case says nothing about
	// A few errors may be lost on the way to the shop without failing the case, see expected.
	unattended bool

	expect   map[string]map[string]string // source: ID: level
	written  map[string]map[string]ledger.Written
	triggers sync.WaitGroup // errors caused in the background

	mu       sync.Mutex
	number   int
	requests map[string]*request
}

func check(err error) {
	if err != nil {
		panic(err)
	}
}

func must[T any](value T, err error) T {
	check(err)
	return value
}

func (c *run) note(format string, args ...any) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.notes = append(c.notes, fmt.Sprintf(format, args...))
}

// fail notes why the case did not do what it is there for.
func (c *run) fail(format string, args ...any) {
	c.note(format, args...)
	c.mu.Lock()
	defer c.mu.Unlock()
	c.failed = true
}

// na marks the case as not applicable to this platform with a reason.
func (c *run) na(format string, args ...any) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.naReason = fmt.Sprintf(format, args...)
}

// add registers one error under a new ID.
func (c *run) add(kind, to string) (string, *request) {
	if _, ok := c.platform.Outputs[to]; !ok || c.platform.Kinds[kind] == nil {
		panic(fmt.Sprintf("platform.yaml has no kind %q or no output %q", kind, to))
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.number++
	id := ledger.ID(c.tag+strings.ToLower(strings.ReplaceAll(c.name, "-", "")), c.number)
	req := &request{kind: kind, to: to}
	c.requests[id] = req
	return id, req
}

// cause makes the shop fail once. An answer that does not come is noted: what counts is the log.
func (c *run) cause(kind, to string) {
	id, req := c.add(kind, to)
	switch kind {
	case "cli":
		args := make([]string, 0, len(c.platform.Trigger.CLI)+4)
		args = append(args, "run", "--rm", "-T", "cli")
		for _, arg := range c.platform.Trigger.CLI {
			args = append(args, expandTemplate(arg, id, kind, to))
		}
		if _, err := c.shop.compose(args...); err == nil {
			c.fail("%s: the command did not fail", id)
		}
		return
	case "plain":
		c.request(req, expandTemplate(c.platform.Trigger.Plain, id, kind, to))
		return
	}
	c.request(req, expandTemplate(c.platform.Trigger.Request, id, kind, to))
	if kind == "cron" {
		path := expandTemplate(c.platform.Trigger.Cron, id, kind, to)
		for range 20 { // cron may wait up to a minute after a job that crashed
			must(c.shop.get(path))
			if _, ran := must(c.shop.facts())[id]; ran {
				return
			}
			time.Sleep(5 * time.Second)
		}
		c.fail("%s: the job did not run", id)
	}
}

func (c *run) request(req *request, path string) {
	status, err := c.shop.get(path)
	switch {
	case err == nil:
	case c.unattended:
		c.note("no answer: %v", err)
	default:
		c.fail("no answer: %v", err)
	}
	// Without PHP-FPM nothing is noted, which alone does not say why. The long run counts instead.
	if status == http.StatusBadGateway && req.kind != "down" && !c.unattended {
		c.fail("answered 502: is PHP-FPM running?")
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	req.status = status
}

// outage asks n times while a service is stopped: nothing notes these errors but the logs.
func (c *run) outage(n int) {
	o := c.platform.Trigger.Outage
	in := func(args []string) {
		must(c.shop.compose(append([]string{"exec", "-T", o.Service}, args...)...))
	}
	defer in(o.Start) // also after a stop that fails, which may have stopped a part
	in(o.Stop)
	for range n {
		id, req := c.add("down", "")
		req.fact = fact{ID: id, Time: time.Now().Unix()}
		c.request(req, expandTemplate(c.platform.Trigger.Request, id, "down", ""))
		if req.status != http.StatusBadGateway {
			c.fail("%s: answered %d without %s", id, req.status, o.Service)
		}
	}
}

// many causes n errors, at most parallel at once.
func (c *run) many(n, parallel int, kind, to string) { c.steady(n, parallel, 0, kind, to) }

// steady causes n errors spread over a time.
func (c *run) steady(n, parallel int, over time.Duration, kind, to string) {
	slots, failed := make(chan struct{}, parallel), make(chan any, n)
	var wg sync.WaitGroup
	begin := time.Now()
	for i := range n {
		time.Sleep(time.Until(begin.Add(over * time.Duration(i) / time.Duration(n))))
		slots <- struct{}{}
		wg.Go(func() {
			defer func() {
				if p := recover(); p != nil {
					failed <- p
				}
				<-slots
			}()
			c.cause(kind, to)
		})
	}
	wg.Wait()
	if len(failed) > 0 {
		panic(<-failed)
	}
}

// meanwhile causes errors in the background; the returned function waits for the last one.
func (c *run) meanwhile(n, parallel int, over time.Duration, kind, to string) (wait func()) {
	done := make(chan any, 1)
	c.triggers.Go(func() {
		defer func() { done <- recover() }()
		c.steady(n, parallel, over, kind, to)
	})
	return func() {
		if p := <-done; p != nil {
			panic(p)
		}
	}
}

// at moves the clock of the shop for the errors that follow.
func (c *run) at(t time.Time, length time.Duration) {
	check(c.shop.setClock(t))
	c.windows = append(c.windows, window{t.Add(-time.Minute), t.Add(length)})
}

func (c *run) readFiles() map[string]map[string]ledger.Written {
	out := map[string]map[string]ledger.Written{}
	for name, src := range c.platform.Sources {
		out[name] = map[string]ledger.Written{}
		folder := filepath.Join(c.work, "written", c.name, name)
		check(os.MkdirAll(folder, 0o755))
		for i, path := range must(c.shop.files(src)) {
			local := filepath.Join(folder, fmt.Sprintf("%d-%s", i, filepath.Base(path)))
			check(c.shop.copyOut("shop", path, c.skip[path], local))
			check(ledger.ScanFile(local, src.start, out[name]))
		}
	}
	return out
}

// expected notes what each source must hold, from the requests and what the trigger noted.
func (c *run) expected(facts map[string]fact) {
	c.expect = map[string]map[string]string{}
	access := c.platform.access()
	missed, unanswered := 0, 0
	for id, req := range c.requests {
		if f, ok := facts[id]; ok {
			req.fact = f
		} else if req.fact.ID == "" {
			// The trigger notes an error before it causes it: without a note nothing was caused.
			if c.unattended {
				missed++
				c.note("%s: not caused, the trigger did not note %s", id, req.kind)
				continue
			}
			c.fail("%s: the trigger did not note %s", id, req.kind)
		}
		if c.unattended && req.status == 0 && req.kind != "cli" {
			unanswered++ // its line in the access log is not compared, as the status is not known
		}
		levels := c.platform.levels(req.kind, req.to)
		if access != "" && req.status != 0 {
			switch {
			case req.status >= http.StatusInternalServerError:
				levels[access] = "error"
			case req.status >= http.StatusBadRequest:
				levels[access] = "warning"
			default:
				levels[access] = "info"
			}
		}
		for name, level := range levels {
			if c.omit[name] {
				continue
			}
			if c.expect[name] == nil {
				c.expect[name] = map[string]string{}
			}
			c.expect[name][id] = level
		}
	}
	allowed := max(3, len(c.requests)/100)
	if missed > allowed {
		c.fail("%d of %d errors were not caused", missed, len(c.requests))
	}
	if unanswered > allowed {
		c.fail("%d of %d requests had no answer", unanswered, len(c.requests))
	}
}

// compare waits until the count of stored entries rests and compares the three sides.
func (c *run) compare() []*result {
	c.expected(must(c.shop.facts()))
	if len(c.expect) == 0 {
		c.fail("nothing was compared")
	}
	c.written = c.readFiles()
	if len(c.windows) == 0 {
		begin := time.Now()
		for _, req := range c.requests {
			if t := time.Unix(req.fact.Time, 0); req.fact.Time > 0 && t.Before(begin) {
				begin = t
			}
		}
		c.windows = []window{{begin.Add(-5 * time.Minute), time.Now().Add(time.Hour)}}
	}

	const step, quiet = 5 * time.Second, 15 * time.Second
	last, resting := -1, time.Now()
	for begin := time.Now(); ; time.Sleep(step) {
		rows := must(c.blazelog.rows(c.windows))
		results := c.judge(rows)
		if len(rows) != last {
			last, resting = len(rows), time.Now()
		}
		missing := slices.ContainsFunc(results, func(r *result) bool { return r.Lost > 0 })
		rest := time.Since(resting)
		if late := time.Since(begin) > 15*time.Minute; rest >= quiet && !missing || rest >= c.patience || late {
			if late {
				c.fail("the count of stored entries did not come to rest")
			}
			c.save("rows.json", rows)
			c.save("expected.json", c.expect)
			c.runs = append(c.runs, c)
			return results
		}
	}
}

// save keeps one side of the comparison beside the copied log files.
func (c *run) save(name string, data any) {
	check(os.WriteFile(filepath.Join(c.work, "written", c.name, name), must(json.MarshalIndent(data, "", " ")), 0o600))
}

func (c *run) judge(rows []shownRow) []*result {
	bySource := map[string][]ledger.Row{}
	for i := range rows {
		row := &rows[i]
		bySource[row.Source] = append(bySource[row.Source], row.Row)
	}
	out := make([]*result, 0, len(c.expect))
	for _, name := range slices.Sorted(maps.Keys(c.expect)) {
		src, levels := c.platform.Sources[name], c.expect[name]
		var caused []ledger.Caused
		for _, id := range slices.Sorted(maps.Keys(levels)) {
			caused = append(caused, ledger.Caused{ID: id})
		}
		problems := map[string]string{}
		res := ledger.Compare(caused, c.written[name], bySource[name], ledger.Options{
			Background: true,
			Same: func(id, text string, row *ledger.Row) bool {
				problem := c.problem(src, levels[id], c.requests[id], text, row)
				if problem != "" && problems[problem] == "" {
					problems[problem] = id
				}
				return problem == ""
			},
		})
		r := &result{Case: c.name, Source: name, Result: res}
		for _, problem := range slices.Sorted(maps.Keys(problems)) {
			r.Notes = append(r.Notes, problems[problem]+": "+problem)
		}
		if r.Written > r.Caused {
			r.Notes = append(r.Notes, fmt.Sprintf("%d entries stand more than once in the log, their text was not compared", r.Written-r.Caused))
			r.Failed = true
		}
		out = append(out, r)
	}
	return out
}

// problem says what is wrong with a stored row, if anything.
func (c *run) problem(src *source, level string, req *request, text string, row *ledger.Row) string {
	text, err := src.unwrap(text)
	if err != nil {
		return err.Error()
	}
	text = c.platform.masked(text)
	known := src.head.MatchString(text)
	head := src.head
	if !known && level == "unknown" { // a line in no known format is stored as it stands
		head = anything
	}
	if problem := ledger.SameShown(text, head, row, ledger.PersonalData(c.platform.Personal...)); problem != "" {
		return problem
	}
	for _, personal := range c.platform.Personal {
		if strings.Contains(strings.Join(append(row.Extra, row.Message), "\n"), personal) {
			return fmt.Sprintf("personal data is not masked: %q", personal)
		}
	}
	if row.Level != level {
		return fmt.Sprintf("level %s instead of %s", row.Level, level)
	}
	if row.Type != src.storedType() {
		return fmt.Sprintf("type %s instead of %s", row.Type, src.storedType())
	}
	if known && !src.Untimed {
		at, err := src.writtenTime(text)
		if err != nil {
			return err.Error()
		}
		if off := at.Truncate(time.Second).Sub(row.Time).Abs(); off > 0 { // the API shows whole seconds
			return fmt.Sprintf("time %s off", off)
		}
	}
	f := req.fact
	if off := row.Time.Sub(time.Unix(f.Time, 0)); f.Time > 0 && off.Abs() > 2*time.Minute {
		return fmt.Sprintf("time %s from when it happened", off.Round(time.Minute))
	}
	if !src.Place || f.File == "" {
		return ""
	}
	if f.Class != "" && !strings.Contains(row.Message, f.Class) {
		return "the class is not in the message"
	}
	file, line := placeField(row.Fields)
	if file != f.File || line != fmt.Sprint(f.Line) {
		return fmt.Sprintf("place %v:%s instead of %s:%d", file, line, f.File, f.Line)
	}
	return ""
}

func placeField(fields map[string]any) (any, string) {
	if fields["php_file"] != nil || fields["php_line"] != nil {
		return fields["php_file"], formatLine(fields["php_line"])
	}
	if fields["exception_file"] != nil || fields["exception_line"] != nil {
		return fields["exception_file"], formatLine(fields["exception_line"])
	}
	return nil, "<nil>"
}

func formatLine(v any) string {
	if f, ok := v.(float64); ok {
		return strconv.FormatFloat(f, 'f', -1, 64)
	}
	return fmt.Sprint(v)
}

// runCase runs a case and adds its results. A case that could not run counts as failed.
func (d *driver) runCase(tc testCase) {
	log.Printf("%s: %s", tc.name, tc.what)
	if reason, ok := d.platform.Skip[tc.name]; ok {
		d.add([]*result{{Case: tc.name, NA: true, Notes: []string{reason}}})
		return
	}
	begin := time.Now()
	c := &run{driver: d, name: tc.name, patience: time.Minute, requests: map[string]*request{}, omit: map[string]bool{}}
	var results []*result
	func() {
		defer func() {
			if p := recover(); p != nil {
				c.fail("the case broke: %v", p)
				c.triggers.Wait()
				if err := d.blazelog.startAgent(); err != nil { // the case may have stopped it
					c.note("%v", err)
				}
			}
		}()
		tc.run(c)
		if c.naReason != "" && !c.failed {
			results = []*result{{Case: tc.name, NA: true, Notes: []string{c.naReason}}}
			return
		}
		results = c.compare()
		if c.after != nil {
			c.after()
		}
	}()
	if (c.naReason == "" || c.failed) && (len(results) == 0 || len(c.notes) > 0) {
		results = append(results, &result{Case: tc.name, Notes: c.notes, Failed: c.failed})
	}
	d.add(results)
	log.Printf("  %s took %s", tc.name, time.Since(begin).Round(time.Second))
}

func (d *driver) add(results []*result) {
	for _, r := range results {
		if r.Source != "" {
			log.Printf("  %s", r.counts())
		} else if r.NA {
			log.Printf("  n/a: %s", strings.Join(r.Notes, "; "))
			continue
		}
		for _, note := range r.Notes {
			log.Printf("    %.400s", note)
		}
	}
	d.results = append(d.results, results...)
}
