// Shops runs full trials: a real shop writes errors, a documented install of BlazeLog reads them,
// and three sides are compared: caused, written, read. See README.md.
package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log"
	"math/rand/v2"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

var (
	only   = flag.String("only", "", "run the cases whose whole name matches this pattern")
	keep   = flag.Bool("keep", false, "leave everything running at the end")
	prefix = flag.String("prefix", "blz-shops", "begin of the names of images, containers, volumes and networks")
	port   = flag.Int("port", 18940, "first of four ports on 127.0.0.1")
	subnet = flag.String("subnet", "10.213", "first two numbers of the networks")
)

func main() {
	flag.Usage = func() {
		fmt.Fprintln(os.Stderr, "usage: go run ./test/shops [flags] <platform> <version>")
		flag.PrintDefaults()
	}
	flag.Parse()
	if *status {
		if err := printStatus(os.Stdout, filepath.Join("build", "shops")); err != nil {
			log.Fatal(err)
		}
		return
	}
	if flag.NArg() != 2 || *only == longCase && (*duration <= 0 || *duration > longestRun || *gap <= 0) {
		flag.Usage()
		os.Exit(2)
	}
	ok, err := trial(flag.Arg(0), flag.Arg(1))
	if errors.Is(err, errInterrupted) {
		os.Exit(3)
	}
	if err != nil {
		log.Fatal(err)
	}
	if !ok {
		os.Exit(1)
	}
}

var errInterrupted = errors.New("interrupted")

func trial(platformName, version string) (ok bool, err error) {
	pattern, err := regexp.Compile("^(?:" + *only + ")$")
	if err != nil {
		return false, err
	}
	if *only != longCase && strings.Contains(*only, longCase) {
		return false, fmt.Errorf("%s runs alone", longCase)
	}
	if *only != "" && *only != longCase && !slices.ContainsFunc(cases, func(tc testCase) bool { return pattern.MatchString(tc.name) }) {
		return false, fmt.Errorf("no case matches %q", *only)
	}
	repo, err := os.Getwd()
	if err != nil {
		return false, err
	}
	folder := filepath.Join("test", "shops", platformName)
	platformName = strings.ReplaceAll(platformName, "/", "-") // of a folder in a folder
	name := *prefix + "-" + platformName + strings.ReplaceAll(version, ".", "")
	root := filepath.Join(repo, "build", "shops")
	work := filepath.Join(root, time.Now().Format("20060102-150405")+"-"+platformName+"-"+version)
	if err := os.MkdirAll(work, 0o755); err != nil {
		return false, err
	}
	log.Printf("report and logs: %s", work)
	source, commit := repo, ""
	if *only == longCase {
		// The worktree may change during a day: the run has a copy of one commit.
		source = filepath.Join(work, "source")
		if commit, err = freeze(repo, source); err != nil {
			return false, err
		}
		log.Printf("agent, server and shop are of commit %s", commit)
	}
	p, err := loadPlatform(filepath.Join(source, folder))
	if err != nil {
		return false, err
	}

	d := &driver{platform: p, work: work, commit: commit, tag: strconv.FormatInt(36+rand.Int64N(36*35), 36), skip: map[string]int64{}}
	defer func() {
		d.saveLogs()
		if !*keep {
			d.remove()
		}
	}()
	log.Printf("starting %s %s", platformName, version)
	if d.shop, err = startShop(p, version, name, filepath.Join(root, "downloads"), *port+3, *subnet); err != nil {
		return false, err
	}
	log.Print("starting BlazeLog")
	if d.blazelog, err = installBlazelog(source, filepath.Join(work, "install"), name+"-log", *port, *subnet, &d.shop.project, p); err != nil {
		return false, err
	}
	if d.missing, err = missingSources(d.shop, p); err != nil {
		return false, err
	}
	if d.before, err = d.countEntries("before"); err != nil {
		return false, err
	}
	if err := d.blazelog.startAgent(); err != nil {
		return false, err
	}
	time.Sleep(5 * time.Second)
	if *only == longCase {
		return d.long(platformName + " " + version)
	}

	for _, afterAudit := range []bool{false, true} {
		for _, tc := range cases {
			if tc.afterAudit == afterAudit && (*only == "" || pattern.MatchString(tc.name)) {
				d.runCase(tc)
			}
		}
		if !afterAudit {
			if err := d.audit(); err != nil {
				d.add([]*result{{Case: "all entries", Notes: []string{err.Error()}, Failed: true}})
			}
		}
	}
	return d.report(platformName + " " + version)
}

// remove takes down what this run started. The images stay for the next run.
func (d *driver) remove() {
	if d.blazelog != nil {
		if _, err := d.blazelog.compose("--profile", "agent", "down", "-v"); err != nil {
			log.Print(err)
		}
	}
	if d.shop != nil {
		if _, err := d.shop.compose("--profile", "cli", "down", "-v"); err != nil {
			log.Print(err)
		}
	}
}

func (d *driver) report(title string) (ok bool, err error) {
	var b strings.Builder
	fmt.Fprintf(&b, "# %s\n\n| Case | Source | Caused | Written | Read | Lost | Doubled | Damaged | |\n|---|---|---|---|---|---|---|---|---|\n", title)
	ok = true
	for _, r := range d.results {
		if r.Source == "" {
			if r.Failed {
				ok = false
				fmt.Fprintf(&b, "| %s | | | | | | | | FAILED, see below |\n", r.Case)
			} else if r.NA {
				fmt.Fprintf(&b, "| %s | | | | | | | | n/a: %s |\n", r.Case, strings.Join(r.Notes, "; "))
			}
			continue
		}
		verdict := "ok"
		if !r.ok() {
			verdict, ok = "FAILED", false
		}
		fmt.Fprintf(&b, "| %s | %s | %d | %d | %d | %d | %d | %d | %s |\n", r.Case, r.Source, r.Caused, r.Written, r.Read, r.Lost, r.Doubled, r.Damaged, verdict)
	}
	b.WriteString("\n")
	for _, r := range d.results {
		if r.NA {
			continue
		}
		for _, note := range r.Notes {
			fmt.Fprintf(&b, "- %s: %s\n", strings.TrimSpace(r.Case+" "+r.Source), note)
		}
	}
	fmt.Print("\n", b.String())
	if err := os.WriteFile(filepath.Join(d.work, "report.md"), []byte(b.String()), 0o600); err != nil {
		return false, err
	}
	data, err := json.MarshalIndent(d.results, "", "  ")
	if err != nil {
		return false, err
	}
	return ok, os.WriteFile(filepath.Join(d.work, "report.json"), data, 0o600)
}
