package agent

import (
	"context"
	"fmt"
	"log"
	"sync"
	"sync/atomic"
	"time"

	"github.com/good-yellow-bee/blazelog/internal/models"
	"github.com/good-yellow-bee/blazelog/internal/parser"
	"github.com/good-yellow-bee/blazelog/internal/position"
	"github.com/good-yellow-bee/blazelog/internal/privacy"
	"github.com/good-yellow-bee/blazelog/internal/tailer"
)

// StartAtBeginning makes the first start of a source read what its files already hold.
const StartAtBeginning = "beginning"

// countInterval is how often the agent's log repeats counts that grew.
const countInterval = time.Minute

// SourceConfig defines a log source to collect.
type SourceConfig struct {
	Name    string
	Type    string
	Path    string // file path or glob pattern
	Follow  bool
	StartAt string          // where the first start begins: StartAtBeginning, else at the end
	Masking *bool           // nil or true = mask personal data (default); false = disable masking
	Masker  *privacy.Masker // optional custom masker; defaults to privacy.Default() when masking is on
}

// Collector collects log entries from a single source.
type Collector struct {
	source     SourceConfig
	tailer     *tailer.MultiTailer
	joiner     *joiner
	entries    chan *models.LogEntry
	labels     map[string]string
	lineNumber int64

	unparsed atomic.Uint64
	cut      atomic.Uint64

	mu     sync.Mutex
	closed bool
}

// NewCollector creates a new collector for the given source. With positions, reading goes
// on where the committed entries end; without (nil), it always starts anew.
func NewCollector(source SourceConfig, labels map[string]string, positions *position.Store) (*Collector, error) {
	// Find parser by type name
	p, ok := parser.DefaultRegistry.GetByName(source.Type)
	if !ok {
		// Try to find by log type
		logType := stringToLogType(source.Type)
		p, ok = parser.Get(logType)
		if !ok {
			return nil, fmt.Errorf("unknown parser type: %s", source.Type)
		}
	}

	opts := tailer.DefaultOptions()
	opts.Follow = source.Follow
	opts.MustExist = false
	opts.QuietAfter = entryQuiet
	opts.MaxLineBytes = MaxEntryBytes
	opts.Positions = positions
	opts.Source = source.Name
	t, err := tailer.NewMultiTailer([]string{source.Path}, opts)
	if err != nil {
		return nil, fmt.Errorf("create tailer for %s: %w", source.Path, err)
	}

	if positions != nil {
		if _, known := positions.Files(source.Name, source.Path); !known {
			start := "end"
			if source.StartAt == StartAtBeginning {
				start = StartAtBeginning
			}
			log.Printf("[agent] source %s: no saved position, starting at the %s", source.Name, start)
		}
	}

	var masker *privacy.Masker
	if source.Masking == nil || *source.Masking {
		if source.Masker != nil {
			masker = source.Masker
		} else {
			masker = privacy.Default()
		}
	}

	return &Collector{
		source:  source,
		tailer:  t,
		joiner:  newJoiner(p, masker),
		entries: make(chan *models.LogEntry, 100),
		labels:  labels,
	}, nil
}

// Start begins collecting log entries.
func (c *Collector) Start(ctx context.Context) error {
	var err error
	if c.source.StartAt == StartAtBeginning {
		err = c.tailer.StartFromBeginning(ctx)
	} else {
		err = c.tailer.Start(ctx)
	}
	if err != nil {
		return fmt.Errorf("start tailer: %w", err)
	}

	go c.collect(ctx)
	return nil
}

// collect reads lines from the tailer, joins and parses them, and sends entries.
func (c *Collector) collect(ctx context.Context) {
	defer close(c.entries)

	ticker := time.NewTicker(countInterval)
	defer ticker.Stop()
	logged := ""
	logCounts := func() {
		if counts := c.Problems(); counts != logged {
			logged = counts
			log.Printf("[agent] source %s", counts)
		}
	}

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			logCounts()
		case line, ok := <-c.tailer.Lines():
			if !ok {
				// When following, open entries are left: not committed, they are read again.
				if !c.source.Follow && !c.send(ctx, c.joiner.closeAll()) {
					return
				}
				logCounts()
				return
			}
			if line.Err != nil {
				log.Printf("[agent] source %s: %v", c.source.Name, line.Err)
				continue
			}
			if !c.send(ctx, c.joiner.add(&line)) {
				return
			}
			if logged == "" {
				logCounts() // the first one at once
			}
		}
	}
}

// send completes entries with what the source knows and passes them on.
func (c *Collector) send(ctx context.Context, done []joined) bool {
	for _, d := range done {
		if d.unparsed {
			c.unparsed.Add(1)
		}
		if d.cut {
			c.cut.Add(1)
		}

		entry := d.entry
		entry.Source = c.source.Name
		c.lineNumber++
		entry.LineNumber = c.lineNumber
		for k, v := range c.labels {
			entry.SetLabel(k, v)
		}
		entry.SetLabel("source", c.source.Name)

		select {
		case c.entries <- entry:
		case <-ctx.Done():
			return false
		}
	}
	return true
}

// Problems describes the entries of this source that were not understood or were cut
// since the agent started. It is empty when there are none.
func (c *Collector) Problems() string {
	unparsed, cut := c.unparsed.Load(), c.cut.Load()
	if unparsed == 0 && cut == 0 {
		return ""
	}
	return fmt.Sprintf("%s: %d entries not understood (kept with level unknown), %d entries cut to %d bytes",
		c.source.Name, unparsed, cut, MaxEntryBytes)
}

// Entries returns the channel for reading parsed log entries.
func (c *Collector) Entries() <-chan *models.LogEntry {
	return c.entries
}

// Stop stops the collector.
func (c *Collector) Stop() {
	c.mu.Lock()
	defer c.mu.Unlock()

	if c.closed {
		return
	}
	c.closed = true

	c.tailer.Stop()
}

// Source returns the source configuration.
func (c *Collector) Source() SourceConfig {
	return c.source
}

// stringToLogType converts a string type name to models.LogType.
func stringToLogType(s string) models.LogType {
	switch s {
	case "nginx", "nginx-access", "nginx-error":
		return models.LogTypeNginx
	case "apache", "apache-access", "apache-error":
		return models.LogTypeApache
	case "magento":
		return models.LogTypeMagento
	case "prestashop":
		return models.LogTypePrestaShop
	case "wordpress":
		return models.LogTypeWordPress
	default:
		return models.LogTypeUnknown
	}
}
