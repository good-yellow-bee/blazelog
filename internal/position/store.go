package position

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"
)

const (
	formatVersion = 1
	noteAge       = 30 * 24 * time.Hour
)

// Store keeps the read positions of all sources in one JSON file.
type Store struct {
	path string

	mu      sync.Mutex
	sources map[sourceKey][]Position
	unsaved bool // sources holds changes that could not be saved
}

type sourceKey struct{ name, pattern string }

type storedSource struct {
	Name    string     `json:"name"`
	Pattern string     `json:"pattern"`
	Files   []Position `json:"files"`
}

type storedPositions struct {
	Version int            `json:"version"`
	Sources []storedSource `json:"sources"`
}

// Open loads the positions saved at path. A missing file is an empty store.
// An unreadable one is an error: going on without it would skip or repeat logs.
func Open(path string) (*Store, error) {
	s := &Store{path: path, sources: make(map[sourceKey][]Position)}

	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read positions: %w", err)
	}

	var stored storedPositions
	if err := json.Unmarshal(data, &stored); err != nil {
		return nil, fmt.Errorf("parse positions file %s: %w", path, err)
	}
	if stored.Version != formatVersion {
		return nil, fmt.Errorf("positions file %s has unknown version %d", path, stored.Version)
	}
	for _, src := range stored.Sources {
		for i := range src.Files {
			src.Files[i].Source, src.Files[i].Pattern = src.Name, src.Pattern
		}
		s.sources[sourceKey{src.Name, src.Pattern}] = src.Files
	}
	return s, nil
}

// Commit records that the entries at these positions are safely stored elsewhere.
// When it returns nil, the positions are on disk. Pass the positions of a source in
// the order its entries came; one call for many entries costs one write.
func (s *Store) Commit(positions ...Position) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	for _, p := range positions {
		if s.put(p) {
			s.unsaved = true
		}
	}
	if !s.unsaved {
		return nil
	}
	return s.save()
}

// put stores p unless the file was already read further, and reports a change.
func (s *Store) put(p Position) bool {
	key := sourceKey{p.Source, p.Pattern}
	files := s.sources[key]
	for i := range files {
		if files[i].File == p.File {
			if files[i].Offset >= p.Offset {
				return false
			}
			files[i] = p
			return true
		}
	}
	// The real file takes over from the note that Begin left for its path.
	files = slices.DeleteFunc(files, func(old Position) bool { return old.File.HeadLen == 0 && old.Path == p.Path })
	s.sources[key] = append(files, p)
	return true
}

// Files returns the saved positions of a source, and whether the source was started before.
func (s *Store) Files(source, pattern string) (files []Position, known bool) {
	s.mu.Lock()
	defer s.mu.Unlock()

	saved, known := s.sources[sourceKey{source, pattern}]
	return append([]Position(nil), saved...), known
}

// Begin registers a source on its first start, with the positions reading starts from.
// A path without content yet is noted by a position without File.Head.
func (s *Store) Begin(source, pattern string, start []Position) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.sources[sourceKey{source, pattern}] = append([]Position{}, start...)
	return s.save()
}

// Forget drops files that no longer exist. A path left without any keeps a position
// without File.Head for noteAge, so files that follow on it are still found.
func (s *Store) Forget(source, pattern string, files ...FileID) error {
	if len(files) == 0 {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	gone := make(map[FileID]bool, len(files))
	for _, id := range files {
		gone[id] = true
	}
	key := sourceKey{source, pattern}
	kept := []Position{}
	notes := make(map[string]Position)
	for _, p := range s.sources[key] {
		switch {
		case p.File.HeadLen > 0 && !gone[p.File]:
			kept = append(kept, p)
		case p.Seen.After(notes[p.Path].Seen):
			notes[p.Path] = Position{Source: source, Pattern: pattern, Path: p.Path, Seen: p.Seen}
		}
	}
	for _, p := range kept {
		delete(notes, p.Path)
	}
	for _, note := range notes {
		if time.Since(note.Seen) < noteAge {
			kept = append(kept, note)
		}
	}
	s.sources[key] = kept
	return s.save()
}

// save replaces the positions file in one step, so a crash leaves the old or the new one.
func (s *Store) save() error {
	s.unsaved = true
	stored := storedPositions{Version: formatVersion}
	for key, files := range s.sources {
		stored.Sources = append(stored.Sources, storedSource{key.name, key.pattern, files})
	}
	data, err := json.Marshal(stored)
	if err != nil {
		return fmt.Errorf("encode positions: %w", err)
	}

	tmp, err := os.CreateTemp(filepath.Dir(s.path), filepath.Base(s.path)+".*")
	if err != nil {
		return fmt.Errorf("save positions: %w", err)
	}
	defer os.Remove(tmp.Name()) // fails after the rename, as it should

	_, err = tmp.Write(data)
	if err == nil {
		err = tmp.Sync()
	}
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		err = os.Rename(tmp.Name(), s.path)
	}
	if err != nil {
		return fmt.Errorf("save positions: %w", err)
	}
	s.unsaved = false
	return nil
}
