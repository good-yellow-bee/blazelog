//go:build bench

// Command runner puts blazelog into known situations and counts what was caused, written and read.
// Start it through ../run.sh.
package main

import (
	"flag"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/good-yellow-bee/blazelog/test/bench/ledger"
)

var binDir string

type outcome struct {
	name    string
	res     ledger.Result
	verdict string
	red     bool
	note    string
}

func main() {
	full := flag.Bool("full", false, "run the full part too")
	only := flag.String("only", "", "run only the cases whose name matches this pattern, from both parts")
	parallel := flag.Int("parallel", 8, "cases at the same time")
	bin := flag.String("bin", "", "folder with the server and agent binaries")
	work := flag.String("work", "", "folder for the cases; on a real Linux disk, shared folders send wrong file events")
	out := flag.String("out", "", "folder for the report and the agent and server logs of each case")
	dbHost := flag.String("clickhouse", "clickhouse", "ClickHouse host")
	knownPath := flag.String("known", "", "list of cases expected to fail")
	flag.Parse()
	log.SetFlags(log.Ltime)

	binDir = *bin
	pattern, err := regexp.Compile(*only)
	if err != nil {
		log.Fatal(err)
	}
	known, err := ledger.LoadKnown(*knownPath)
	if err != nil {
		log.Fatal(err)
	}
	all := append(cases, webCases...)
	if err := checkNames(all, known); err != nil {
		log.Fatal(err)
	}
	var selected []testCase
	for _, c := range all {
		if pattern.MatchString(c.name) && (*full || *only != "" || !c.full) {
			selected = append(selected, c)
		}
	}
	if len(selected) == 0 {
		log.Fatal("no case selected")
	}

	db := clickhouse{*dbHost}
	begin := time.Now()
	outcomes := make([]outcome, len(selected))
	slots := make(chan struct{}, *parallel)
	var wg sync.WaitGroup
	for i, c := range selected {
		wg.Add(1)
		slots <- struct{}{}
		go func() {
			defer wg.Done()
			defer func() { <-slots }()
			outcomes[i] = runCase(i, c, db, *work, *out, known[c.name])
			log.Printf("%-32s %s", c.name, outcomes[i].verdict)
		}()
	}
	wg.Wait()

	table := report(outcomes)
	fmt.Print("\n" + table)
	if err := os.WriteFile(filepath.Join(*out, "report.md"), []byte(table), 0o644); err != nil {
		log.Fatal(err)
	}
	red := 0
	for _, o := range outcomes {
		if o.red {
			red++
		}
	}
	fmt.Printf("\n%d cases in %s, %d red\n", len(outcomes), time.Since(begin).Round(time.Second), red)
	if red > 0 {
		os.Exit(1)
	}
}

// checkNames refuses repeated cases and list entries without a case.
func checkNames(all []testCase, known map[string]bool) error {
	names := map[string]bool{}
	for _, c := range all {
		if names[c.name] {
			return fmt.Errorf("two cases are named %s", c.name)
		}
		names[c.name] = true
	}
	for name := range known {
		if !names[name] {
			return fmt.Errorf("the list of expected failures names an unknown case: %s", name)
		}
	}
	return nil
}

func runCase(index int, c testCase, db clickhouse, work, out string, known bool) (o outcome) {
	o.name = c.name
	var e *env
	defer func() {
		if e != nil {
			e.close()
			if err := e.keepLogs(out); err != nil {
				log.Printf("%s: %v", c.name, err)
			}
			o.note = strings.Join(append(e.notes, o.note), "; ")
		}
		if p := recover(); p != nil {
			f, ok := p.(failure)
			if !ok {
				panic(p)
			}
			o.red, o.verdict, o.note = true, "BROKEN", f.err.Error()
		}
	}()
	e = newEnv(index, c.name, db, work)
	c.run(e)
	o.res = e.result()
	o.note = o.res.Example
	switch ok := o.res.OK(); {
	case ok && known:
		o.red, o.verdict = true, "PASSES, take it off the list"
	case ok:
		o.verdict = "ok"
	case known:
		o.verdict = "known failure"
	default:
		o.red, o.verdict = true, "FAILED"
	}
	return o
}

func report(outcomes []outcome) string {
	var b strings.Builder
	b.WriteString("| Case | Caused | Written | Read | Lost | Doubled | Damaged | Verdict | Note |\n|---|---|---|---|---|---|---|---|---|\n")
	for _, o := range outcomes {
		note := strings.NewReplacer("\n", " ", "|", "/").Replace(strings.Trim(o.note, "; "))
		fmt.Fprintf(&b, "| %s | %d | %d | %d | %d | %d | %d | %s | %s |\n", o.name,
			o.res.Caused, o.res.Written, o.res.Read, o.res.Lost, o.res.Doubled, o.res.Damaged, o.verdict, note)
	}
	return b.String()
}
