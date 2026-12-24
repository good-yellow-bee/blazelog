package main

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"log"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
)

// resend is a little more than the time after which the agent sends a batch without an answer again.
const resend = 130 * time.Second

// audit judges all cases once more when nothing can arrive any more, and compares the number of all
// entries, also of those without an ID: it finds late copies and torn pieces, which no case sees.
func (d *driver) audit() (err error) {
	if len(d.runs) == 0 {
		return nil
	}
	log.Printf("audit of the whole run, after %s", resend)
	time.Sleep(resend)
	defer func() {
		if p := recover(); p != nil {
			err = fmt.Errorf("audit: %v", p)
		}
	}()

	var windows []window
	for _, c := range d.runs {
		windows = append(windows, c.windows...)
	}
	rows := must(d.blazelog.rows(merge(windows)))
	// Before the results change, so that an audit that fails here can be repeated.
	written := must(d.countEntries("audit"))
	for _, c := range d.runs {
		for _, late := range c.judge(rows) {
			for i, first := range d.results {
				if first.Case == late.Case && first.Source == late.Source {
					if first.Result != late.Result {
						late.Notes = append(late.Notes, fmt.Sprintf("the audit changed this line, before it was read %d", first.Read))
					}
					late.Failed = late.Failed || first.Failed
					d.results[i] = late
				}
			}
		}
	}

	stored := map[string]int{}
	for i := range rows {
		stored[rows[i].Source]++
	}
	var results []*result
	for _, name := range slices.Sorted(maps.Keys(d.platform.Sources)) {
		r := &result{Case: "all entries", Source: name}
		r.Caused = written[name] - d.before[name]
		r.Written, r.Read = r.Caused, stored[name]
		r.Lost, r.Doubled = max(0, r.Written-r.Read), max(0, r.Read-r.Written)
		if r.Written > 0 || r.Read > 0 {
			results = append(results, r)
		}
	}
	d.runs = nil
	d.add(results)
	return nil
}

// merge joins windows that overlap, so that no row is counted twice.
func merge(windows []window) []window {
	windows = slices.SortedFunc(slices.Values(windows), func(a, b window) int { return a.from.Compare(b.from) })
	var out []window
	for _, w := range windows {
		if last := len(out) - 1; last >= 0 && !w.from.After(out[last].to) {
			if w.to.After(out[last].to) {
				out[last].to = w.to
			}
			continue
		}
		out = append(out, w)
	}
	return out
}

func (d *driver) countEntries(folder string) (map[string]int, error) {
	out := map[string]int{}
	for name, src := range d.platform.Sources {
		files, err := d.shop.files(src)
		if err != nil {
			return nil, err
		}
		folder := filepath.Join(d.work, "written", folder, name)
		if err := os.MkdirAll(folder, 0o755); err != nil {
			return nil, err
		}
		for i, path := range files {
			local := filepath.Join(folder, fmt.Sprintf("%d-%s", i, filepath.Base(path)))
			if err := d.shop.copyOut("shop", path, 0, local); err != nil {
				return nil, err
			}
			n, err := countFile(local, src.start)
			if err != nil {
				return nil, err
			}
			out[name] += n
		}
	}
	return out, nil
}

// Lines before the first known beginning are entries of their own.
func countFile(path string, start *regexp.Regexp) (int, error) {
	f, err := os.Open(path)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	n, open := 0, false
	r := bufio.NewReader(f)
	for {
		line, err := r.ReadString('\n')
		begins := start == nil || start.MatchString(line)
		if strings.TrimSpace(line) != "" && (begins || !open) {
			n++
		}
		open = open || begins && start != nil
		if errors.Is(err, io.EOF) {
			return n, nil
		}
		if err != nil {
			return 0, err
		}
	}
}
