package main

import (
	"fmt"
	"maps"
	"math/rand/v2"
	"slices"
	"strconv"
	"strings"
	"time"
)

// The parts of T16 that need no shop: what happens when, whether the driver was stopped, and what
// the memory samples say.

const (
	clockStep = 10 * time.Second // between two looks of the driver at its clock
	clockGap  = time.Minute      // more between two of them: the Mac slept or the driver was stopped
	settle    = 3 * time.Minute  // the agent sends a batch without an answer again after 2 minutes
)

type plannedError struct {
	at       time.Duration
	kind, to string
}

// disruption is what happens to BlazeLog or the logs during the long run.
type disruption struct {
	at, length time.Duration
	what       string // "rotation", "agent restart" or "network cut"
}

// randomKinds lists the kinds of errors the long run draws from, each as often as its weight. Left out
// are those that need the driver's help (half, down, cron), those made to fill a log (big, chunk) and
// lines of no known format, which join the entry before them unless it was stored meanwhile.
func randomKinds(p *platform) []string {
	var out []string
	for _, kind := range slices.Sorted(maps.Keys(p.Kinds)) {
		if slices.Contains([]string{"half", "down", "cron", "big", "chunk"}, kind) {
			continue
		}
		if slices.Contains(slices.Collect(maps.Values(p.Kinds[kind])), "unknown") {
			continue
		}
		weight := 5
		// cli starts a container each time, a deep entry has half a megabyte.
		if kind == "cli" || kind == "deep" {
			weight = 1
		}
		for range weight {
			out = append(out, kind)
		}
	}
	return out
}

// planErrors spreads errors over the duration at random moments, gap apart on average.
func planErrors(p *platform, seed uint64, duration, gap time.Duration) []plannedError {
	r := rand.New(rand.NewPCG(seed, 1)) // #nosec G404 -- a test plan that must be repeatable
	kinds := randomKinds(p)
	outputs := p.outputKeys()
	var out []plannedError
	// WooCommerce deletes its oldest file beyond 55 MB of a day, and a deep entry has half a megabyte.
	// A calendar day overlaps at most two blocks of 24 hours.
	const mostDeep = 40
	deep := map[time.Duration]int{} // by block
	for at := time.Duration(0); ; {
		at += max(time.Second, time.Duration(r.ExpFloat64()*float64(gap)))
		if at >= duration {
			return out
		}
		e := plannedError{at: at, kind: kinds[r.IntN(len(kinds))]}
		if e.kind == "deep" {
			if block := at / (24 * time.Hour); deep[block] < mostDeep {
				deep[block]++
			} else {
				e.kind = "exception"
			}
		}
		// Another output than PHP's default one only for the kinds that the cases send there too.
		if e.kind == "exception" || slices.Contains(p.Cases.T12PerOutput, e.kind) {
			e.to = outputs[r.IntN(len(outputs))]
		}
		out = append(out, e)
	}
}

// planDisruptions puts one rotation, one restart of the agent and one network cut in random order
// into three parts of the run that do not overlap.
func planDisruptions(seed uint64, duration time.Duration) []disruption {
	r := rand.New(rand.NewPCG(seed, 2)) // #nosec G404
	out := []disruption{
		{what: "rotation"},
		{what: "agent restart", length: min(2*time.Minute, duration/20)},
		{what: "network cut", length: min(5*time.Minute, duration/8)},
	}
	r.Shuffle(len(out), func(i, j int) { out[i], out[j] = out[j], out[i] })
	begin, part := duration/10, duration/4
	for i := range out {
		out[i].at = begin + time.Duration(i)*part + time.Duration(r.Int64N(int64(part-out[i].length)))
	}
	return out
}

func checkpointEvery(duration time.Duration) time.Duration {
	return min(time.Hour, max(5*time.Minute, duration/24))
}

// provenUpTo is the moment up to which errors must all be stored: not the last minutes, and not what
// happened around a disruption that has not settled yet.
func provenUpTo(now time.Time, done []span) time.Time {
	upTo := now
	for _, d := range slices.Backward(done) {
		if d.to.Add(settle).After(upTo) {
			upTo = d.from
		}
	}
	return upTo.Add(-settle)
}

type span struct{ from, to time.Time }

// stopped says whether so much time passed between two looks at the clock that the driver cannot
// have run. It compares wall clock times: the monotonic clock stands still while a Mac sleeps.
func stopped(before, now time.Time) (time.Duration, bool) {
	gap := now.Round(0).Sub(before.Round(0))
	return gap, gap > clockGap
}

// sample is the memory of one container at one moment.
type sample struct {
	at    time.Time
	bytes int64
}

// memorySummary gives the medians of the first and the last part of the samples and their maximum.
type memorySummary struct {
	Samples          int
	Window           time.Duration
	First, Last, Max int64
}

// summarize takes the first and last hour, or a quarter each of a run shorter than 4 hours.
func summarize(samples []sample) memorySummary {
	if len(samples) == 0 {
		return memorySummary{}
	}
	begin, end := samples[0].at, samples[len(samples)-1].at
	s := memorySummary{Samples: len(samples), Window: max(0, min(time.Hour, end.Sub(begin)/4))} // the wall clock may be set back
	var first, last []int64
	for _, x := range samples {
		s.Max = max(s.Max, x.bytes)
		if x.at.Sub(begin) <= s.Window {
			first = append(first, x.bytes)
		}
		if end.Sub(x.at) <= s.Window {
			last = append(last, x.bytes)
		}
	}
	s.First, s.Last = median(first), median(last)
	return s
}

func median(values []int64) int64 {
	slices.Sort(values)
	n := len(values)
	return (values[(n-1)/2] + values[n/2]) / 2
}

func (s memorySummary) String() string {
	if s.Samples == 0 {
		return "no samples"
	}
	mib := func(b int64) float64 { return float64(b) / (1 << 20) }
	return fmt.Sprintf("first %s median %.1f MiB, last %s median %.1f MiB, maximum %.1f MiB (%d samples)",
		s.Window.Round(time.Second), mib(s.First), s.Window.Round(time.Second), mib(s.Last), mib(s.Max), s.Samples)
}

// usedBytes reads the used part of docker's "12.3MiB / 256MiB".
func usedBytes(usage string) (int64, error) {
	used, _, _ := strings.Cut(usage, "/")
	used = strings.TrimSpace(used)
	number := strings.TrimRight(used, "BKMGTik")
	factor, ok := map[string]float64{"B": 1, "KiB": 1 << 10, "MiB": 1 << 20, "GiB": 1 << 30}[used[len(number):]]
	value, err := strconv.ParseFloat(number, 64)
	if !ok || err != nil {
		return 0, fmt.Errorf("unknown memory use %q", usage)
	}
	return int64(value * factor), nil
}
