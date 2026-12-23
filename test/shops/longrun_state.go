package main

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// Verdicts of a long run. "running" without a fresh heartbeat means interrupted.
const (
	stateRunning     = "running"
	statePassed      = "passed"
	stateFailed      = "failed"
	stateInterrupted = "interrupted"
)

// runState is state.json of a long run, which -status reads.
type runState struct {
	State, Reason      string
	Title              string
	Commit             string // of the agent and server that run
	PID                int
	Seed               uint64
	Duration           string
	Started, Heartbeat time.Time
	Errors             int      // asked for so far
	Done               []string // disruptions that happened
	Checkpoint         []string // the last comparison, one line per source
	CheckpointUpTo     time.Time
	Work               string
	Agent, Server      string // memory
}

type stateFile struct {
	mu    sync.Mutex
	path  string
	state runState
}

func (f *stateFile) update(change func(*runState)) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	change(&f.state)
	data, err := json.MarshalIndent(f.state, "", "  ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(f.path+".new", data, 0o600); err != nil {
		return err
	}
	return os.Rename(f.path+".new", f.path)
}

func (f *stateFile) get() runState {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.state
}

// asOf says what a state means at a moment: a run whose driver no longer writes was interrupted.
func (s *runState) asOf(now time.Time) runState {
	out := *s
	if _, gone := stopped(s.Heartbeat, now); s.State == stateRunning && gone {
		out.State = stateInterrupted
		out.Reason = "no sign of the driver since " + s.Heartbeat.Format(time.RFC3339)
	}
	return out
}

func (s *runState) print(w io.Writer) {
	fmt.Fprintf(w, "%s: %s", s.Title, s.State)
	if s.Reason != "" {
		fmt.Fprintf(w, " (%s)", s.Reason)
	}
	fmt.Fprintf(w, "\n  commit %s", s.Commit)
	fmt.Fprintf(w, "\n  started %s for %s, seed %d, pid %d, last sign %s\n", s.Started.Format(time.RFC3339), s.Duration,
		s.Seed, s.PID, s.Heartbeat.Format(time.RFC3339))
	fmt.Fprintf(w, "  errors asked for: %d, done: %v\n", s.Errors, s.Done)
	if len(s.Checkpoint) > 0 {
		fmt.Fprintf(w, "  compared up to %s:\n", s.CheckpointUpTo.Format(time.RFC3339))
		for _, line := range s.Checkpoint {
			fmt.Fprintf(w, "    %s\n", line)
		}
	}
	fmt.Fprintf(w, "  memory of agent: %s\n  memory of server: %s\n  %s\n", s.Agent, s.Server, s.Work)
}

func printStatus(w io.Writer, root string) error {
	paths, err := filepath.Glob(filepath.Join(root, "*", "state.json"))
	if err != nil {
		return err
	}
	if len(paths) == 0 {
		return fmt.Errorf("no long run under %s", root)
	}
	for _, path := range paths {
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		var s runState
		if err := json.Unmarshal(data, &s); err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}
		now := s.asOf(time.Now())
		now.print(w)
	}
	return nil
}
