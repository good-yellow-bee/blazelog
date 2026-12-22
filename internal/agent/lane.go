package agent

import (
	"fmt"
	"log"
	"net/url"
	"os"
	"path/filepath"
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

// lane carries the entries of one project from its sources over a disk buffer of
// its own to the server, so a project the server refuses does not hold up others.
type lane struct {
	project    string // "" lets the server take the agent's only project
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
		entries: make(chan *models.LogEntry, 1000),
		stored:  make(chan struct{}, 1),
		freed:   make(chan struct{}, 1),
	}, nil
}

// openLanes opens a lane for each project of the configuration. A project no longer
// there keeps its lane as long as entries wait in it. The first lane belongs to the
// agent's own project and has its buffer directly in the buffer directory.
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
	named := make(map[string]bool)
	for i := range cfg.Sources {
		project := cfg.projectOf(&cfg.Sources[i])
		if named[project] {
			continue
		}
		named[project] = true
		if project == cfg.ProjectID {
			continue
		}
		folder := laneDirPrefix + url.PathEscape(project)
		folders[folder] = true
		l, err := openLane(project, filepath.Join(bufCfg.Dir, folder), bufCfg)
		if err != nil {
			return lanes, err
		}
		lanes = append(lanes, l)
	}

	dirs, err := os.ReadDir(bufCfg.Dir)
	if err != nil {
		return lanes, fmt.Errorf("read buffer directory: %w", err)
	}
	leftOver := 0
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
		if l.buffer.Len() == 0 {
			l.buffer.Close()
			continue
		}
		lanes = append(lanes, l)
		leftOver++
		log.Printf("[agent] %d entries of %s from an earlier configuration still wait on disk", l.buffer.Len(), l)
	}
	used := len(lanes)
	if !named[cfg.ProjectID] && own.buffer.Len() == 0 {
		used-- // without entries it opens no stream
	}
	if used > maxLanes {
		return lanes, fmt.Errorf("%d projects in this agent, %d of them only with entries of an earlier configuration: one agent can serve %d, move some sources to another agent",
			used, leftOver, maxLanes)
	}
	return lanes, nil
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

// projectBatch is what of a batch goes to one project.
type projectBatch struct {
	project string
	entries [][]byte
}

// byProject splits entries by the project their source has now. That is more than
// one only after a change of the configuration: entries go where it says today.
func (a *Agent) byProject(l *lane, entries [][]byte) []projectBatch {
	var batches []projectBatch
	index := make(map[string]int, 1)
	for _, entry := range entries {
		project, ok := a.projects[sourceOf(entry)]
		if !ok {
			project = l.project
		}
		i, ok := index[project]
		if !ok {
			i = len(batches)
			index[project] = i
			batches = append(batches, projectBatch{project: project})
		}
		batches[i].entries = append(batches[i].entries, entry)
	}
	return batches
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
