package agent

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/good-yellow-bee/blazelog/internal/agent/buffer"
	"github.com/good-yellow-bee/blazelog/internal/position"
	blazelogv1 "github.com/good-yellow-bee/blazelog/internal/proto/blazelog/v1"
	"github.com/good-yellow-bee/blazelog/pkg/config"
	"github.com/google/uuid"
)

// Config contains agent configuration.
type Config struct {
	ID            string
	Name          string
	ProjectID     string // Project of the sources that name none
	Key           Key
	ServerAddress string
	BatchSize     int
	FlushInterval time.Duration
	Sources       []SourceConfig
	Labels        map[string]string
	Verbose       bool
	TLS           *TLSConfig // nil = insecure mode

	// Reliability settings
	BufferDir         string        // Buffer directory (default: ~/.blazelog/buffer)
	BufferMaxSize     int64         // Max buffer size in bytes (default: 100MB)
	HeartbeatInterval time.Duration // Heartbeat interval (default: 15s)
	ReconnectInitial  time.Duration // Initial reconnect delay (default: 1s)
	ReconnectMax      time.Duration // Max reconnect delay (default: 30s)
}

// Agent is the main BlazeLog agent with reliability features.
type Agent struct {
	config      *Config
	connMgr     *ConnManager
	heartbeater *Heartbeater
	lanes        []*lane
	positions    *position.Store
	collectorsMu sync.Mutex
	collectors   []*Collector

	// Metrics for heartbeat status
	entriesProcessed uint64
	entriesSent      uint64
	entriesRefused   uint64
	bufferFull       uint64 // how often reading had to wait for room in the buffer
	saveFailures     uint64 // how often reading had to wait because of a disk error
	errorCount       uint64
}

const (
	// storeEntries and storeBytes end the collecting of entries for one buffer write.
	// A write waits for the disk twice, so small ones would limit the speed.
	storeEntries = 5000
	storeBytes   = 4 * 1024 * 1024

	// drainTimeout is how long a stopping agent goes on sending. It is longer than
	// the server's default flush interval, and shorter than the 10 s Docker gives.
	drainTimeout = 6 * time.Second
)

// maxRecoveryNoteBytes bounds each consolidated recovery note kept in the disk buffer.
// Replaced in tests to exercise multi-note splitting without allocating 64 MiB.
var maxRecoveryNoteBytes = buffer.MaxRecordSize

// New creates a new agent with the given configuration.
func New(cfg *Config) (*Agent, error) {
	// Apply defaults
	if cfg.BatchSize <= 0 {
		cfg.BatchSize = maxBatchSize
	}
	if cfg.BatchSize > maxBatchSize {
		log.Printf("[agent] warning: batch_size %d is over the server's limit, using %d", cfg.BatchSize, maxBatchSize)
		cfg.BatchSize = maxBatchSize
	}
	if cfg.FlushInterval <= 0 {
		cfg.FlushInterval = time.Second
	}
	if cfg.HeartbeatInterval <= 0 {
		cfg.HeartbeatInterval = 15 * time.Second
	}
	if cfg.ReconnectInitial <= 0 {
		cfg.ReconnectInitial = time.Second
	}
	if cfg.ReconnectMax <= 0 {
		cfg.ReconnectMax = 30 * time.Second
	}

	// Initialize buffer
	bufCfg := buffer.DefaultConfig()
	if cfg.BufferDir != "" {
		dir, err := expandHome(cfg.BufferDir)
		if err != nil {
			return nil, fmt.Errorf("buffer_dir %q: %w", cfg.BufferDir, err)
		}
		bufCfg.Dir = dir
	}
	if cfg.BufferMaxSize > 0 {
		bufCfg.MaxSize = cfg.BufferMaxSize
	}

	lanes, err := openLanes(cfg, bufCfg)
	if err != nil {
		return nil, err
	}

	fail := func(err error) (*Agent, error) {
		closeLanes(lanes)
		return nil, err
	}
	positions, err := position.Open(filepath.Join(bufCfg.Dir, "positions.json"))
	if err != nil {
		return fail(err)
	}
	// A crash can come between writing entries and saving their read positions.
	// Per lane: the last note of one can be older than the last of another.
	laneEnds := make([][]position.Position, len(lanes))
	laneEarliestNote := make([]int, len(lanes))
	var restoreErr error
	for i, l := range lanes {
		rawNotes := l.buffer.Notes()
		noteEnds := make([][]position.Position, len(rawNotes))
		for j, note := range rawNotes {
			noted, err := decodeEnds(note)
			if err != nil {
				return fail(fmt.Errorf("restore read positions: %w", err))
			}
			noteEnds[j] = noted
		}
		ends, earliest := lastEndsFromNotes(noteEnds)
		laneEnds[i] = ends
		laneEarliestNote[i] = earliest
		if err := positions.Commit(ends...); err != nil && restoreErr == nil {
			restoreErr = err
		}
	}
	if positions.Unsaved() {
		log.Printf("[agent] warning: cannot save restored read positions, sending buffered entries first: %v", restoreErr)
		for i, l := range lanes {
			if len(laneEnds[i]) == 0 {
				continue
			}
			if laneEarliestNote[i] > 0 {
				l.buffer.AdvanceFirstNote(laneEarliestNote[i])
			}
			notes, err := encodeEndsBounded(laneEnds[i], maxRecoveryNoteBytes)
			if err != nil {
				return fail(fmt.Errorf("encode restored read positions: %w", err))
			}
			if err := l.buffer.KeepNotes(notes); err != nil {
				return fail(fmt.Errorf("keep restored read positions: %w", err))
			}
			if l.buffer.Len() == 0 {
				if err := l.buffer.Shrink(); err != nil {
					log.Printf("[agent] warning: cannot shrink drained buffer of %s: %v", l, err)
				}
			}
		}
	} else {
		for _, l := range lanes {
			if err := l.buffer.ClearKeepNote(); err != nil {
				return fail(fmt.Errorf("reset empty buffer: %w", err))
			}
		}
	}
	if lanes, err = sortEntries(cfg, bufCfg, lanes); err != nil {
		return fail(err)
	}
	if cfg.ID == "" {
		if cfg.ID, err = savedAgentID(filepath.Join(bufCfg.Dir, "agent_id")); err != nil {
			return fail(err)
		}
	}

	return &Agent{
		config:    cfg,
		lanes:     lanes,
		positions: positions,
	}, nil
}

// expandHome replaces a leading "~/" with the home directory.
func expandHome(dir string) (string, error) {
	if dir != "~" && !strings.HasPrefix(dir, "~/") {
		return dir, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	expanded := filepath.Join(home, dir[1:])
	// Older versions made a folder named "~". Leaving it would lose its entries and positions.
	_, err = os.Stat(filepath.Join(dir, "buffer.dat"))
	if err == nil {
		old, err := filepath.Abs(dir)
		if err != nil {
			return "", err
		}
		return "", fmt.Errorf("an older version of the agent used %s; move its files to %s", old, expanded)
	}
	if !errors.Is(err, fs.ErrNotExist) {
		return "", fmt.Errorf("check the current directory for a folder \"~\" of an older version: %w", err)
	}
	return expanded, nil
}

// savedAgentID returns the ID in the file, or puts a new one there. Entry IDs are
// made from it, so an agent without a configured ID must keep the one it got.
func savedAgentID(path string) (string, error) {
	data, err := os.ReadFile(path)
	if err == nil {
		if id := strings.TrimSpace(string(data)); id != "" {
			return id, nil
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return "", fmt.Errorf("read agent ID: %w", err)
	}
	id := uuid.NewString()
	if err := writeSynced(path, id+"\n"); err != nil {
		return "", fmt.Errorf("save agent ID: %w", err)
	}
	return id, nil
}

// writeSynced writes a file that is whole or missing after a power failure.
func writeSynced(path, content string) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name()) // fails after the rename, as it should
	_, err = tmp.WriteString(content)
	if err == nil {
		err = tmp.Sync()
	}
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		return err
	}
	// Not every system can sync a directory.
	if dir, err := os.Open(filepath.Dir(path)); err == nil {
		_ = dir.Sync()
		dir.Close()
	}
	return nil
}

// Run starts the agent and blocks until the context is canceled.
//
// Entries go from the collectors to the disk buffer, and only then is their read
// position saved. The sender takes them from there, whether or not a server is
// connected, and they stay until the server has stored them.
func (a *Agent) Run(ctx context.Context) error {
	defer closeLanes(a.lanes)

	if n := a.BufferLen(); n > 0 {
		log.Printf("[agent] found %d buffered entries from previous run", n)
	}

	a.connMgr = NewConnManager(&ConnManagerConfig{
		ServerAddress:  a.config.ServerAddress,
		TLS:            a.config.TLS,
		Key:            a.config.Key,
		AgentInfo:      a.buildAgentInfo(),
		InitialBackoff: a.config.ReconnectInitial,
		MaxBackoff:     a.config.ReconnectMax,
	})
	a.connMgr.SetVerbose(a.config.Verbose)
	a.connMgr.SetCallbacks(nil,
		func(err error) { a.logf("disconnected: %v", err) },
		func(state ConnState) { a.logf("connection state: %s", state) },
	)

	// Sending goes on for a moment after ctx ends.
	sendCtx, stopSending := context.WithCancel(context.WithoutCancel(ctx))
	defer stopSending()
	go a.connMgr.Run(sendCtx)

	hbCfg := HeartbeatConfig{
		Interval:  a.config.HeartbeatInterval,
		Timeout:   5 * time.Second,
		MaxMissed: 3,
	}
	a.heartbeater = NewHeartbeater(a.connMgr, hbCfg, a.buildStatus)
	a.heartbeater.SetVerbose(a.config.Verbose)
	hbReconnectCh := a.heartbeater.Start(sendCtx)
	go func() {
		for {
			select {
			case <-sendCtx.Done():
				return
			case broken := <-hbReconnectCh:
				a.connMgr.TriggerReconnect(broken)
			}
		}
	}()

	var senders sync.WaitGroup
	for _, l := range a.lanes {
		senders.Go(func() { a.sendEntries(sendCtx, l) })
	}

	var allStored sync.WaitGroup
	if a.waitPositionsSaved(ctx) {
		// Read files without waiting for the server.
		if err := a.startCollectors(ctx); err != nil {
			stopSending()
			a.connMgr.Close()
			senders.Wait()
			return fmt.Errorf("start collectors: %w", err)
		}
		for _, l := range a.lanes {
			go a.mergeEntries(ctx, l)
			allStored.Go(func() { a.storeCollected(ctx, l) })
		}
		<-ctx.Done()
	}

	a.logf("shutting down...")
	a.collectorsMu.Lock()
	collectors := slices.Clone(a.collectors)
	a.collectorsMu.Unlock()
	for _, c := range collectors {
		c.Stop()
	}
	allStored.Wait()
	a.drain()
	stopSending()
	a.connMgr.Close()
	senders.Wait()
	return nil
}

// waitPositionsSaved retries saving restored read positions while buffered entries drain.
// It returns false if ctx is canceled before positions can be saved.
func (a *Agent) waitPositionsSaved(ctx context.Context) bool {
	if !a.positions.Unsaved() {
		return true
	}
	ticker := time.NewTicker(200 * time.Millisecond)
	defer ticker.Stop()
	var logged time.Time
	for {
		for _, l := range a.lanes {
			if l.buffer.Len() == 0 {
				if err := l.buffer.Shrink(); err != nil && time.Since(logged) >= repeatLogAfter {
					log.Printf("[agent] warning: cannot shrink drained buffer of %s: %v", l, err)
				}
			}
		}
		if err := a.positions.Commit(); err == nil {
			for _, l := range a.lanes {
				if err := l.buffer.ClearKeepNote(); err != nil {
					log.Printf("[agent] warning: cannot reset drained buffer of %s: %v", l, err)
				}
			}
			log.Printf("[agent] restored read positions saved, resuming log reading")
			return true
		} else if time.Since(logged) >= repeatLogAfter {
			logged = time.Now()
			log.Printf("[agent] ERROR: cannot save restored read positions, reading waits: %v", err)
		}
		select {
		case <-ctx.Done():
			return false
		case <-ticker.C:
		}
	}
}

// drain waits until the buffered entries are sent, as long as a server is connected
// and stores them.
func (a *Agent) drain() {
	deadline := time.Now().Add(drainTimeout)
	sending := func() bool {
		return slices.ContainsFunc(a.lanes, func(l *lane) bool { return l.buffer.Len() > 0 && l.refusal.Load() == nil })
	}
	for sending() && a.connMgr.IsConnected() && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if n := a.BufferLen(); n > 0 {
		log.Printf("[agent] %d entries wait on disk for the next start", n)
	}
}

// buildAgentInfo creates the AgentInfo for registration.
func (a *Agent) buildAgentInfo() *blazelogv1.AgentInfo {
	hostname, _ := os.Hostname()

	sources := make([]*blazelogv1.LogSource, len(a.config.Sources))
	for i := range a.config.Sources {
		src := &a.config.Sources[i]
		sources[i] = &blazelogv1.LogSource{
			Name:      src.Name,
			Path:      src.Path,
			Type:      src.Type,
			Follow:    src.Follow,
			ProjectId: a.config.projectOf(src),
		}
	}

	return &blazelogv1.AgentInfo{
		AgentId:   a.config.ID,
		Name:      a.config.Name,
		ProjectId: a.config.ProjectID,
		Hostname:  hostname,
		Version:   config.Version,
		Os:        runtime.GOOS,
		Arch:      runtime.GOARCH,
		Labels:    a.config.Labels,
		Sources:   sources,
	}
}

// buildStatus creates the AgentStatus for heartbeats.
func (a *Agent) buildStatus() *blazelogv1.AgentStatus {
	var memStats runtime.MemStats
	runtime.ReadMemStats(&memStats)

	a.collectorsMu.Lock()
	activeSources := int32(len(a.collectors))
	a.collectorsMu.Unlock()

	return &blazelogv1.AgentStatus{
		Errors:           a.problems(),
		EntriesProcessed: atomic.LoadUint64(&a.entriesProcessed),
		BufferSize:       uint64(a.BufferLen()),
		ActiveSources:    activeSources,
		MemoryBytes:      memStats.Alloc,
	}
}

// problems describes what went wrong since the start, for the server's log.
func (a *Agent) problems() []string {
	var problems []string
	if n := atomic.LoadUint64(&a.bufferFull); n > 0 {
		problems = append(problems, fmt.Sprintf("disk buffer was full %d times, reading waited", n))
	}
	if n := atomic.LoadUint64(&a.saveFailures); n > 0 {
		problems = append(problems, fmt.Sprintf("entries could not be saved on disk %d times, reading waited", n))
	}
	if a.positions != nil && a.positions.Unsaved() {
		problems = append(problems, "read positions could not be saved on disk")
	}
	damaged := 0
	for _, l := range a.lanes {
		damaged += l.buffer.Damaged()
		if reason := l.refusal.Load(); reason != nil {
			problems = append(problems, fmt.Sprintf("entries of %s wait on disk: %s", l, *reason))
		}
	}
	if damaged > 0 {
		problems = append(problems, fmt.Sprintf("%d damaged records skipped in the disk buffer", damaged))
	}
	if n := atomic.LoadUint64(&a.entriesRefused); n > 0 {
		problems = append(problems, fmt.Sprintf("%d entries refused by the server", n))
	}
	a.collectorsMu.Lock()
	collectors := slices.Clone(a.collectors)
	a.collectorsMu.Unlock()
	for _, c := range collectors {
		if p := c.Problems(); p != "" {
			problems = append(problems, p)
		}
	}
	return problems
}

// startCollectors creates and starts all log collectors.
func (a *Agent) startCollectors(ctx context.Context) error {
	for i := range a.config.Sources {
		src := &a.config.Sources[i]
		collector, err := NewCollector(src, a.config.Labels, a.positions)
		if err != nil {
			return fmt.Errorf("create collector for %s: %w", src.Name, err)
		}

		if err := collector.Start(ctx); err != nil {
			return fmt.Errorf("start collector for %s: %w", src.Name, err)
		}

		a.collectorsMu.Lock()
		a.collectors = append(a.collectors, collector)
		a.collectorsMu.Unlock()
		l := a.laneOf(a.config.projectOf(src))
		l.collectors = append(l.collectors, collector)
		a.logf("started collector: %s (%s)", src.Name, src.Path)
	}

	return nil
}

// laneOf returns the lane of a configured project.
func (a *Agent) laneOf(project string) *lane {
	for _, l := range a.lanes {
		if l.project == project {
			return l
		}
	}
	panic("agent: no lane for project " + project) // New opens one for each
}

// mergeEntries reads from all collector channels of a lane and sends to a single channel.
func (a *Agent) mergeEntries(ctx context.Context, l *lane) {
	var wg sync.WaitGroup

	for _, c := range l.collectors {
		wg.Add(1)
		go func(collector *Collector) {
			defer wg.Done()
			for entry := range collector.Entries() {
				atomic.AddUint64(&a.entriesProcessed, 1)
				select {
				case l.entries <- entry:
				case <-ctx.Done():
					return
				}
			}
		}(c)
	}

	wg.Wait()
	close(l.entries)
}

// storeCollected moves the collected entries to the disk buffer until the collectors end.
func (a *Agent) storeCollected(ctx context.Context, l *lane) {
	ticker := time.NewTicker(a.config.FlushInterval)
	defer ticker.Stop()

	maxStoreBytes := storeBytes
	if a.config.BufferMaxSize > 0 && a.config.BufferMaxSize < int64(maxStoreBytes) {
		maxStoreBytes = int(a.config.BufferMaxSize)
	}

	var entries [][]byte
	var ends []position.Position
	size := 0

	for open := true; open; {
		full := false
		select {
		case entry, ok := <-l.entries:
			if !ok {
				open = false
				break
			}
			protoEntry := ToProtoLogEntry(entry)
			protoEntry.Id = entryID(a.config.ID, entry.Position)
			data, err := marshalEntry(protoEntry)
			if err != nil {
				// ToProtoLogEntry leaves nothing that cannot be marshaled.
				atomic.AddUint64(&a.errorCount, 1)
				log.Printf("[agent] ERROR: left out an entry from %s: %v", entry.Source, err)
				continue
			}
			if len(entries) > 0 && size+len(data) > maxStoreBytes {
				if !a.store(ctx, l, entries, ends) {
					for range l.entries { //nolint:revive // lets the collectors end
					}
					return
				}
				entries, ends, size = nil, nil, 0
			}
			if entry.Position != nil {
				ends = append(ends, *entry.Position)
			}
			entries = append(entries, data)
			size += len(data)
			full = len(entries) >= storeEntries || size >= maxStoreBytes
		case <-ticker.C:
			full = true
		}

		if (full || !open) && len(entries)+len(ends) > 0 {
			if !a.store(ctx, l, entries, ends) {
				// Nothing after these entries may be stored either: its position
				// would skip them. All of it is read again after the next start.
				for range l.entries { //nolint:revive // lets the collectors end
				}
				return
			}
			entries, ends, size = nil, nil, 0
		} else if full && a.positions.Unsaved() {
			_ = a.positions.Commit()
		}
	}
}

// store writes entries and how far the files were read to the disk buffer, saves the
// same positions in their own file, and only then lets the entries be sent: once they
// have left the buffer, their positions must be known. So no crash makes the agent
// read an entry again that it has on disk.
// While the buffer is full or the disk fails, store waits, and reading waits with it.
// It returns false if ctx ended before that.
func (a *Agent) store(ctx context.Context, l *lane, entries [][]byte, ends []position.Position) bool {
	ends = lastEnds(ends)
	note, err := encodeEnds(ends)
	if err != nil {
		log.Printf("[agent] ERROR: cannot encode read positions: %v", err)
		return false
	}
	written := len(entries) == 0
	var full, failed bool
	var logged time.Time
	for {
		var err error
		if !written {
			err = l.buffer.Write(entries, note)
			written = err == nil
		}
		if written {
			if err = a.positions.Commit(ends...); err == nil {
				break
			}
		}
		if errors.Is(err, buffer.ErrBufferFull) {
			if !full {
				full = true
				atomic.AddUint64(&a.errorCount, 1)
				total := atomic.AddUint64(&a.bufferFull, 1)
				log.Printf("[agent] warning: disk buffer of %s is full (%d entries), reading waits for room; %d times since start", l, l.buffer.Len(), total)
			}
		} else {
			if !failed {
				failed = true
				atomic.AddUint64(&a.errorCount, 1)
				atomic.AddUint64(&a.saveFailures, 1)
			}
			if time.Since(logged) >= repeatLogAfter {
				logged = time.Now()
				log.Printf("[agent] ERROR: cannot save %d entries and their read positions, reading waits: %v", len(entries), err)
			}
		}
		select {
		case <-ctx.Done():
			return false
		case <-l.freed:
		case <-time.After(time.Second):
		}
	}

	if failed {
		log.Printf("[agent] entries can be saved again")
	}
	l.buffer.Release()
	notify(l.stored)
	return true
}

// BufferLen returns how many entries wait on disk.
func (a *Agent) BufferLen() int {
	n := 0
	for _, l := range a.lanes {
		n += l.buffer.Len()
	}
	return n
}

// Stats returns current agent statistics.
func (a *Agent) Stats() (processed, sent, errors uint64) {
	return atomic.LoadUint64(&a.entriesProcessed),
		atomic.LoadUint64(&a.entriesSent),
		atomic.LoadUint64(&a.errorCount)
}

// logf logs a message if verbose mode is enabled.
func (a *Agent) logf(format string, args ...interface{}) {
	if a.config.Verbose {
		log.Printf("[agent] "+format, args...)
	}
}
