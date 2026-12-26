package agent

import (
	"errors"
	"fmt"
	"io/fs"
	"log"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"

	"github.com/good-yellow-bee/blazelog/internal/agent/buffer"
	"github.com/good-yellow-bee/blazelog/internal/models"
	blazelogv1 "github.com/good-yellow-bee/blazelog/internal/proto/blazelog/v1"
	"google.golang.org/protobuf/encoding/protowire"
)

// laneDirPrefix starts the name of a project's folder in the buffer directory.
const laneDirPrefix = "project-"

// maxLanes keeps the streams of an agent, one per lane, under the 100 a server takes on
// one connection, with room for the other calls. A stream over that would wait forever.
const maxLanes = 90

// laneQueueSize bounds how many decoded entries wait in memory per lane when storage stalls.
const laneQueueSize = 100

// lane carries the entries of one project from its sources over a disk buffer of
// its own to the server, so a project the server refuses does not hold up others.
type lane struct {
	project    string // "" lets the server take the agent's only project
	configured bool   // a source of the configuration belongs to it
	collectors []*Collector
	buffer     *buffer.DiskBuffer

	entries chan *models.LogEntry
	stored  chan struct{} // signals new entries in the buffer
	freed   chan struct{} // signals new room in the buffer

	refusal atomic.Pointer[string] // why the server does not store the entries now
}

func (l *lane) String() string {
	if l.project == "" {
		return "the agent's project"
	}
	return fmt.Sprintf("project %q", l.project)
}

// openLane opens the lane of a project with its buffer in dir.
func openLane(project, dir string, bufCfg buffer.Config) (*lane, error) {
	bufCfg.Dir = dir
	buf, err := buffer.NewDiskBuffer(bufCfg)
	if err != nil {
		return nil, fmt.Errorf("create buffer: %w", err)
	}
	return &lane{
		project: project,
		buffer:  buf,
		entries: make(chan *models.LogEntry, laneQueueSize),
		stored:  make(chan struct{}, 1),
		freed:   make(chan struct{}, 1),
	}, nil
}

// openLanes opens a lane for each project of the configuration, and one for each project
// that still has a folder. The first lane belongs to the agent's own project and has its
// buffer directly in the buffer directory.
func openLanes(cfg *Config, bufCfg buffer.Config) (lanes []*lane, err error) {
	defer func() {
		if err != nil {
			closeLanes(lanes)
			lanes = nil
		}
	}()

	own, err := openLane(cfg.ProjectID, bufCfg.Dir, bufCfg)
	if err != nil {
		return lanes, err
	}
	lanes = append(lanes, own)

	folders := make(map[string]bool) // opened for the projects of the sources
	for i := range cfg.Sources {
		project := cfg.projectOf(&cfg.Sources[i])
		folder := laneFolder(project)
		if folders[folder] {
			continue
		}
		if project == cfg.ProjectID {
			own.configured = true
			continue
		}
		folders[folder] = true
		l, err := openLane(project, filepath.Join(bufCfg.Dir, folder), bufCfg)
		if err != nil {
			return lanes, err
		}
		l.configured = true
		lanes = append(lanes, l)
	}

	dirs, err := os.ReadDir(bufCfg.Dir)
	if err != nil {
		return lanes, fmt.Errorf("read buffer directory: %w", err)
	}
	for _, dir := range dirs {
		name, isLane := strings.CutPrefix(dir.Name(), laneDirPrefix)
		if !isLane || !dir.IsDir() || folders[dir.Name()] {
			continue
		}
		project, err := url.PathUnescape(name)
		if err != nil {
			return lanes, fmt.Errorf("folder %s in the buffer directory: %w", dir.Name(), err)
		}
		l, err := openLane(project, filepath.Join(bufCfg.Dir, dir.Name()), bufCfg)
		if err != nil {
			return lanes, err
		}
		lanes = append(lanes, l)
	}
	return lanes, nil
}

func laneFolder(project string) string { return laneDirPrefix + url.PathEscape(project) }

// sortEntries moves waiting entries to the lane of the project their source has now, so
// every lane holds one project. Entries of a source no longer configured keep their
// project. It closes the lanes nothing needs any more.
func sortEntries(cfg *Config, bufCfg buffer.Config, lanes []*lane) ([]*lane, error) {
	projects := make(map[string]string, len(cfg.Sources))
	for i := range cfg.Sources {
		projects[cfg.Sources[i].Name] = cfg.projectOf(&cfg.Sources[i])
	}
	own := lanes[0]
	ownFile := filepath.Join(bufCfg.Dir, "project") // the project the own lane had
	saved, err := os.ReadFile(ownFile)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return lanes, fmt.Errorf("read the project of the buffer: %w", err)
	}
	ownBefore := cfg.ProjectID
	if err == nil {
		ownBefore = strings.TrimSuffix(string(saved), "\n")
	}

	laneOf := func(project string) (*lane, error) {
		if i := slices.IndexFunc(lanes, func(l *lane) bool { return l.project == project }); i >= 0 {
			return lanes[i], nil
		}
		l, err := openLane(project, filepath.Join(bufCfg.Dir, laneFolder(project)), bufCfg)
		if err == nil {
			lanes = append(lanes, l)
		}
		return l, err
	}
	for _, l := range slices.Clone(lanes) {
		before := l.project
		if l == own {
			before = ownBefore
		}
		err := l.sort(func(entry []byte) (*lane, error) {
			project, ok := projects[sourceOf(entry)]
			if !ok {
				project = before
			}
			return laneOf(project)
		})
		if err != nil {
			return lanes, fmt.Errorf("sort the waiting entries of %s: %w", l, err)
		}
		if l != own || string(saved) == cfg.ProjectID+"\n" {
			continue // an agent on a full disk has to start too, so nothing is written without need
		}
		// Now, before entries of other lanes come in, and after the moved ones are gone for good.
		if err := own.buffer.Sync(); err != nil {
			return lanes, err
		}
		if err := writeSynced(ownFile, cfg.ProjectID+"\n"); err != nil {
			return lanes, fmt.Errorf("save the project of the buffer: %w", err)
		}
	}

	used := 0
	lanes = slices.DeleteFunc(lanes, func(l *lane) bool {
		l.buffer.Release()
		l.buffer.Rewind()
		waiting := l.buffer.Len()
		if l.configured || waiting > 0 {
			used++
			if !l.configured {
				log.Printf("[agent] %d entries of %s, which no source names any more, still wait on disk", waiting, l)
			}
			return false
		}
		if l == own {
			return false
		}
		l.buffer.Close()
		return true
	})
	if used > maxLanes {
		return lanes, fmt.Errorf("%d projects in this agent, some may only have entries of an earlier configuration: one agent can serve %d, move some sources to another agent",
			used, maxLanes)
	}
	return lanes, nil
}

// sort moves the entries that belong to another lane. The buffer is a queue, so then all
// of them are written again. After a crash some are in it twice, with the same ID.
func (l *lane) sort(laneOf func(entry []byte) (*lane, error)) error {
	const maxEntries, maxBytes = 10000, 16 * 1024 * 1024
	read := func(handle func(buffer.Batch, map[*lane][][]byte) error) error {
		for {
			batch, err := l.buffer.Next(maxEntries, maxBytes)
			if err != nil || batch.Size == 0 {
				return err
			}
			parts := make(map[*lane][][]byte)
			for _, entry := range batch.Entries {
				target, err := laneOf(entry)
				if err != nil {
					return err
				}
				parts[target] = append(parts[target], entry)
			}
			if err := handle(batch, parts); err != nil {
				return err
			}
		}
	}

	sorted := true
	err := read(func(_ buffer.Batch, parts map[*lane][][]byte) error {
		sorted = sorted && len(parts) == 1 && parts[l] != nil
		return nil
	})
	if err != nil || sorted {
		return err
	}
	l.buffer.Rewind()
	// Ends at the entries added here: Next returns them only after Release.
	return read(func(batch buffer.Batch, parts map[*lane][][]byte) error {
		var undos []func() error
		for target, part := range parts {
			undo, err := target.buffer.Take(part)
			if err != nil {
				// The entries stay here: every later start would add the other parts again.
				for _, undo := range undos {
					err = errors.Join(err, undo())
				}
				return err
			}
			undos = append(undos, undo)
		}
		return l.buffer.Ack(batch)
	})
}

func closeLanes(lanes []*lane) {
	for _, l := range lanes {
		l.buffer.Close()
	}
}

// projectOf returns the project the entries of a source belong to.
func (c *Config) projectOf(src *SourceConfig) string {
	if src.ProjectID != "" {
		return src.ProjectID
	}
	return c.ProjectID
}

// sourceNumber is the field number of LogEntry.source.
var sourceNumber = (&blazelogv1.LogEntry{}).ProtoReflect().Descriptor().Fields().ByName("source").Number()

// sourceOf returns the source of a marshaled entry without decoding the rest.
func sourceOf(entry []byte) string {
	for len(entry) > 0 {
		number, wireType, n := protowire.ConsumeTag(entry)
		if n < 0 {
			return ""
		}
		entry = entry[n:]
		if number == sourceNumber && wireType == protowire.BytesType {
			source, n := protowire.ConsumeString(entry)
			if n < 0 {
				return ""
			}
			return source
		}
		if n = protowire.ConsumeFieldValue(number, wireType, entry); n < 0 {
			return ""
		}
		entry = entry[n:]
	}
	return ""
}
