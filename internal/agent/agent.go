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
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/good-yellow-bee/blazelog/internal/agent/buffer"
	"github.com/good-yellow-bee/blazelog/internal/models"
	"github.com/good-yellow-bee/blazelog/internal/position"
	blazelogv1 "github.com/good-yellow-bee/blazelog/internal/proto/blazelog/v1"
	"github.com/good-yellow-bee/blazelog/pkg/config"
	"github.com/google/uuid"
	"google.golang.org/protobuf/proto"
)

// Config contains agent configuration.
type Config struct {
	ID            string
	Name          string
	ProjectID     string // Project this agent belongs to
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
	buffer      *buffer.DiskBuffer
	positions   *position.Store
	collectors  []*Collector

	entriesChan chan *models.LogEntry
	stored      chan struct{} // signals new entries in the buffer
	freed       chan struct{} // signals new room in the buffer

	// Metrics for heartbeat status
	entriesProcessed uint64
	entriesSent      uint64
	entriesRefused   uint64
	bufferFull       uint64 // how often reading had to wait for room in the buffer
	errorCount       uint64
}

const (
	// storeEntries and storeBytes end the collecting of entries for one buffer write.
	storeEntries = 1000
	storeBytes   = 4 * 1024 * 1024

	// drainTimeout is how long a stopping agent goes on sending. It is longer than
	// the server's default flush interval, and shorter than the 10 s Docker gives.
	drainTimeout = 6 * time.Second
)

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
		bufCfg.Dir = cfg.BufferDir
	}
	if cfg.BufferMaxSize > 0 {
		bufCfg.MaxSize = cfg.BufferMaxSize
	}

	buf, err := buffer.NewDiskBuffer(bufCfg)
	if err != nil {
		return nil, fmt.Errorf("create buffer: %w", err)
	}

	fail := func(err error) (*Agent, error) {
		buf.Close()
		return nil, err
	}
	positions, err := position.Open(filepath.Join(bufCfg.Dir, "positions.json"))
	if err != nil {
		return fail(err)
	}
	if cfg.ID == "" {
		if cfg.ID, err = savedAgentID(filepath.Join(bufCfg.Dir, "agent_id")); err != nil {
			return fail(err)
		}
	}

	return &Agent{
		config:      cfg,
		buffer:      buf,
		positions:   positions,
		entriesChan: make(chan *models.LogEntry, 1000),
		stored:      make(chan struct{}, 1),
		freed:       make(chan struct{}, 1),
	}, nil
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
	if err := os.WriteFile(path, []byte(id+"\n"), 0600); err != nil {
		return "", fmt.Errorf("save agent ID: %w", err)
	}
	return id, nil
}

// Run starts the agent and blocks until the context is canceled.
//
// Entries go from the collectors to the disk buffer, and only then is their read
// position saved. The sender takes them from there, whether or not a server is
// connected, and they stay until the server has stored them.
func (a *Agent) Run(ctx context.Context) error {
	defer a.buffer.Close()

	if n := a.buffer.Len(); n > 0 {
		log.Printf("[agent] found %d buffered entries from previous run", n)
	}

	// Read files first: logs must not wait for the server.
	if err := a.startCollectors(ctx); err != nil {
		return fmt.Errorf("start collectors: %w", err)
	}
	go a.mergeEntries(ctx)
	allStored := make(chan struct{})
	go func() {
		defer close(allStored)
		a.storeCollected(ctx)
	}()

	a.connMgr = NewConnManager(ConnManagerConfig{
		ServerAddress:  a.config.ServerAddress,
		TLS:            a.config.TLS,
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
			case <-hbReconnectCh:
				a.connMgr.TriggerReconnect()
			}
		}
	}()

	senderDone := make(chan struct{})
	go func() {
		defer close(senderDone)
		a.sendEntries(sendCtx)
	}()

	<-ctx.Done()
	a.logf("shutting down...")
	for _, c := range a.collectors {
		c.Stop()
	}
	<-allStored
	a.drain()
	stopSending()
	a.connMgr.Close()
	<-senderDone
	return nil
}

// drain waits until the buffered entries are sent, as long as a server is connected.
func (a *Agent) drain() {
	deadline := time.Now().Add(drainTimeout)
	for a.buffer.Len() > 0 && a.connMgr.IsConnected() && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if n := a.buffer.Len(); n > 0 {
		log.Printf("[agent] %d entries wait on disk for the next start", n)
	}
}

// buildAgentInfo creates the AgentInfo for registration.
func (a *Agent) buildAgentInfo() *blazelogv1.AgentInfo {
	hostname, _ := os.Hostname()

	sources := make([]*blazelogv1.LogSource, len(a.config.Sources))
	for i, src := range a.config.Sources {
		sources[i] = &blazelogv1.LogSource{
			Name:   src.Name,
			Path:   src.Path,
			Type:   src.Type,
			Follow: src.Follow,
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

	return &blazelogv1.AgentStatus{
		Errors:           a.problems(),
		EntriesProcessed: atomic.LoadUint64(&a.entriesProcessed),
		BufferSize:       uint64(a.buffer.Len()),
		ActiveSources:    int32(len(a.collectors)),
		MemoryBytes:      memStats.Alloc,
	}
}

// problems describes what went wrong since the start, for the server's log.
func (a *Agent) problems() []string {
	var problems []string
	if n := atomic.LoadUint64(&a.bufferFull); n > 0 {
		problems = append(problems, fmt.Sprintf("disk buffer was full %d times, reading waited", n))
	}
	if n := a.buffer.Damaged(); n > 0 {
		problems = append(problems, fmt.Sprintf("%d damaged records skipped in the disk buffer", n))
	}
	if n := atomic.LoadUint64(&a.entriesRefused); n > 0 {
		problems = append(problems, fmt.Sprintf("%d entries refused by the server", n))
	}
	for _, c := range a.collectors {
		if p := c.Problems(); p != "" {
			problems = append(problems, p)
		}
	}
	return problems
}

// startCollectors creates and starts all log collectors.
func (a *Agent) startCollectors(ctx context.Context) error {
	for _, src := range a.config.Sources {
		collector, err := NewCollector(src, a.config.Labels, a.positions)
		if err != nil {
			return fmt.Errorf("create collector for %s: %w", src.Name, err)
		}

		if err := collector.Start(ctx); err != nil {
			return fmt.Errorf("start collector for %s: %w", src.Name, err)
		}

		a.collectors = append(a.collectors, collector)
		a.logf("started collector: %s (%s)", src.Name, src.Path)
	}

	return nil
}

// mergeEntries reads from all collector channels and sends to a single channel.
func (a *Agent) mergeEntries(ctx context.Context) {
	var wg sync.WaitGroup

	for _, c := range a.collectors {
		wg.Add(1)
		go func(collector *Collector) {
			defer wg.Done()
			for entry := range collector.Entries() {
				atomic.AddUint64(&a.entriesProcessed, 1)
				select {
				case a.entriesChan <- entry:
				case <-ctx.Done():
					return
				}
			}
		}(c)
	}

	wg.Wait()
	close(a.entriesChan)
}

// storeCollected moves the collected entries to the disk buffer until the collectors end.
func (a *Agent) storeCollected(ctx context.Context) {
	ticker := time.NewTicker(a.config.FlushInterval)
	defer ticker.Stop()

	recent := a.buffer.Recent()
	var entries [][]byte
	var ends []position.Position
	size := 0

	for open := true; open; {
		full := false
		select {
		case entry, ok := <-a.entriesChan:
			if !ok {
				open = false
				break
			}
			protoEntry := ToProtoLogEntry(entry)
			protoEntry.Id = entryID(a.config.ID, entry.Position)
			if entry.Position != nil {
				ends = append(ends, *entry.Position)
			}
			if recent[protoEntry.Id] {
				continue
			}
			data, err := proto.Marshal(protoEntry)
			if err != nil {
				// ToProtoLogEntry leaves nothing that cannot be marshaled.
				atomic.AddUint64(&a.errorCount, 1)
				log.Printf("[agent] ERROR: left out an entry from %s: %v", entry.Source, err)
				continue
			}
			entries = append(entries, data)
			size += len(data)
			full = len(entries) >= storeEntries || size >= storeBytes
		case <-ticker.C:
			full = true
		}

		if (full || !open) && len(entries)+len(ends) > 0 {
			if !a.store(ctx, entries, ends) {
				// Nothing after these entries may be stored either: its position
				// would skip them. All of it is read again after the next start.
				for range a.entriesChan { //nolint:revive // lets the collectors end
				}
				return
			}
			entries, ends, size = nil, nil, 0
		}
	}
}

// store writes entries to the disk buffer, saves how far the files were read, and only
// then lets the entries be sent. So an entry read again after a crash is still in the
// buffer and is recognized there, even if it has no time of its own and got a new one.
// While the buffer is full or the disk fails, store waits, and reading waits with it.
// It returns false if ctx ended before that.
func (a *Agent) store(ctx context.Context, entries [][]byte, ends []position.Position) bool {
	written := len(entries) == 0
	for attempt := 0; ; attempt++ {
		var err error
		if !written {
			err = a.buffer.Write(entries)
			written = err == nil
		}
		if written {
			if err = a.positions.Commit(ends...); err == nil {
				break
			}
		}
		if attempt == 0 {
			atomic.AddUint64(&a.errorCount, 1)
			if errors.Is(err, buffer.ErrBufferFull) {
				total := atomic.AddUint64(&a.bufferFull, 1)
				log.Printf("[agent] warning: disk buffer is full (%d entries), reading waits for room; %d times since start", a.buffer.Len(), total)
			} else {
				log.Printf("[agent] ERROR: cannot save %d entries and their read positions, trying again: %v", len(entries), err)
			}
		}
		select {
		case <-ctx.Done():
			return false
		case <-a.freed:
		case <-time.After(time.Second):
		}
	}

	a.buffer.Release()
	notify(a.stored)
	return true
}

// BufferLen returns the current buffer length.
func (a *Agent) BufferLen() int {
	return a.buffer.Len()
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
