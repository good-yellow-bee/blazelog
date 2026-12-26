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
	goneAge       = 30 * 24 * time.Hour
)

// syncDirFunc syncs the parent directory after renaming the positions file.
// Replaced in tests.
var syncDirFunc = syncDir

// Store keeps the read positions of all sources in one JSON file.
type Store struct {
	path string

	mu           sync.Mutex
	sources      map[sourceKey][]Position
	archiveSince map[sourceKey]time.Time
	unsaved      bool // sources holds changes that could not be saved
}

type sourceKey struct{ name, pattern string }

type storedSource struct {
	Name         string     `json:"name"`
	Pattern      string     `json:"pattern"`
	Files        []Position `json:"files"`
	ArchiveSince time.Time  `json:"archive_since,omitzero"`
}

type storedPositions struct {
	Version int            `json:"version"`
	Sources []storedSource `json:"sources"`
}

// Open loads the positions saved at path. A missing file is an empty store.
// An unreadable one is an error: going on without it would skip or repeat logs.
func Open(path string) (*Store, error) {
	s := &Store{
		path:         path,
		sources:      make(map[sourceKey][]Position),
		archiveSince: make(map[sourceKey]time.Time),
	}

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
		key := sourceKey{src.Name, src.Pattern}
		s.sources[key] = src.Files
		if !src.ArchiveSince.IsZero() {
			s.archiveSince[key] = src.ArchiveSince
		}
	}
	return s, nil
}

// Commit records that the entries at these positions are safely stored elsewhere.
// When it returns nil, the positions are on disk. Pass the positions of a source in
// the order its entries came; one call for many entries costs one write.
func (s *Store) Commit(positions ...Position) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	for i := range positions {
		if s.put(&positions[i]) {
			s.unsaved = true
		}
	}
	if !s.unsaved {
		return nil
	}
	return s.save()
}

// put stores p unless the file was already read further, and reports a change.
func (s *Store) put(p *Position) bool {
	key := sourceKey{p.Source, p.Pattern}
	files := s.sources[key]
	for i := range files {
		if files[i].File == p.File {
			if files[i].Offset >= p.Offset {
				return false
			}
			files[i] = *p
			return true
		}
	}
	// The real file takes over from the note that Begin left for its path, but not from one about another file.
	files = slices.DeleteFunc(files, func(old Position) bool {
		if old.Offset == 0 || old.File.Inode == 0 {
			return old.File.HeadLen == 0 && old.Path == p.Path
		}
		return old.File.HeadLen == 0 && old.File.Device == p.File.Device && old.File.Inode == p.File.Inode
	})
	s.sources[key] = append(files, *p)
	return true
}

// Files returns the saved positions of a source, and whether the source was started before.
func (s *Store) Files(source, pattern string) (files []Position, known bool) {
	s.mu.Lock()
	defer s.mu.Unlock()

	saved, known := s.sources[sourceKey{source, pattern}]
	return append([]Position(nil), saved...), known
}

// Unsaved reports whether the store holds changes that have not been written to disk.
func (s *Store) Unsaved() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.unsaved
}

// Begin registers a source on its first start, with the positions reading starts from.
// Paths without a file that can be read are noted by positions without File.Head.
func (s *Store) Begin(source, pattern string, start []Position) error {
	return s.BeginWithArchiveSince(source, pattern, start, time.Time{})
}

// BeginWithArchiveSince registers a source on its first start along with a
// source-level cutoff for discovering rotated archives of previously unseen files.
func (s *Store) BeginWithArchiveSince(source, pattern string, start []Position, archiveSince time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	key := sourceKey{source, pattern}
	s.sources[key] = append([]Position{}, start...)
	if archiveSince.IsZero() {
		delete(s.archiveSince, key)
	} else {
		s.archiveSince[key] = archiveSince
	}
	return s.save()
}

// ArchiveSince returns the persisted archive cutoff for a source, or zero when none was saved.
func (s *Store) ArchiveSince(source, pattern string) time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.archiveSince[sourceKey{source, pattern}]
}

// SetArchiveSince persists a source-level archive cutoff for an existing or new source,
// optionally adding path notes for paths not already recorded in the source.
func (s *Store) SetArchiveSince(source, pattern string, since time.Time, extraNotes ...Position) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	key := sourceKey{source, pattern}
	files, ok := s.sources[key]
	if !ok {
		files = []Position{}
	}
	if len(extraNotes) > 0 {
		have := make(map[string]bool, len(files))
		for i := range files {
			have[files[i].Path] = true
		}
		for i := range extraNotes {
			if have[extraNotes[i].Path] {
				continue
			}
			note := extraNotes[i]
			note.Source, note.Pattern = source, pattern
			files = append(files, note)
			have[note.Path] = true
		}
	}
	s.sources[key] = files
	if since.IsZero() {
		delete(s.archiveSince, key)
	} else {
		s.archiveSince[key] = since
	}
	return s.save()
}

// Forget drops files that were not found. When all files of a path are gone, they may only
// be out of reach, as on a disk that is mounted late: their positions are kept for goneAge.
func (s *Store) Forget(source, pattern string, files ...FileID) error {
	if len(files) == 0 {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	key := sourceKey{source, pattern}
	present := make(map[string]bool)
	saved := slices.Clone(s.sources[key])
	for i := range saved {
		p := &saved[i]
		if p.Gone.IsZero() && slices.Contains(files, p.File) {
			p.Gone = time.Now()
		}
		if p.File.HeadLen > 0 && p.Gone.IsZero() {
			present[p.Path] = true
		}
	}
	s.sources[key] = slices.DeleteFunc(saved, func(p Position) bool {
		if p.File.HeadLen == 0 {
			return present[p.Path]
		}
		return !p.Gone.IsZero() && (present[p.Path] || time.Since(p.Gone) > goneAge)
	})
	return s.save()
}

// Found takes back that files were gone.
func (s *Store) Found(source, pattern string, files ...FileID) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	saved := s.sources[sourceKey{source, pattern}]
	for i := range saved {
		if !saved[i].Gone.IsZero() && slices.Contains(files, saved[i].File) {
			saved[i].Gone = time.Time{}
			s.unsaved = true
		}
	}
	if !s.unsaved {
		return nil
	}
	return s.save()
}

// save replaces the positions file in one step, so a crash leaves the old or the new one.
func (s *Store) save() error {
	s.unsaved = true
	stored := storedPositions{Version: formatVersion}
	for key, files := range s.sources {
		stored.Sources = append(stored.Sources, storedSource{
			Name:         key.name,
			Pattern:      key.pattern,
			Files:        files,
			ArchiveSince: s.archiveSince[key],
		})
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
	if err == nil {
		err = syncDirFunc(filepath.Dir(s.path))
	}
	if err != nil {
		return fmt.Errorf("save positions: %w", err)
	}
	s.unsaved = false
	return nil
}
