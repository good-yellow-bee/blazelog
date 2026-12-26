package position

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func at(source string, inode uint64, offset int64) Position {
	return Position{Source: source, Pattern: "/logs/*.log", File: FileID{Inode: inode, Head: "h", HeadLen: 1}, Offset: offset}
}

func reopen(t *testing.T, path string) *Store {
	t.Helper()
	s, err := Open(path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	return s
}

func offsets(t *testing.T, s *Store, source string) map[uint64]int64 {
	t.Helper()
	files, _ := s.Files(source, "/logs/*.log")
	got := make(map[uint64]int64)
	for _, p := range files {
		if p.Source != source || p.Pattern != "/logs/*.log" {
			t.Errorf("position lost its source: %+v", p)
		}
		got[p.File.Inode] = p.Offset
	}
	return got
}

func TestCommitSurvivesReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "positions.json")
	s := reopen(t, path)
	if err := s.Commit(at("a", 1, 10), at("a", 1, 20), at("a", 2, 5), at("b", 1, 7)); err != nil {
		t.Fatalf("Commit: %v", err)
	}

	s = reopen(t, path)
	if got := offsets(t, s, "a"); len(got) != 2 || got[1] != 20 || got[2] != 5 {
		t.Errorf("source a: got %v", got)
	}
	if got := offsets(t, s, "b"); len(got) != 1 || got[1] != 7 {
		t.Errorf("source b: got %v", got)
	}
}

func TestCommitNeverGoesBack(t *testing.T) {
	path := filepath.Join(t.TempDir(), "positions.json")
	s := reopen(t, path)
	for _, offset := range []int64{20, 10} {
		if err := s.Commit(at("a", 1, offset)); err != nil {
			t.Fatalf("Commit: %v", err)
		}
	}
	if got := offsets(t, reopen(t, path), "a"); got[1] != 20 {
		t.Errorf("offset went back: %v", got)
	}
}

func TestBeginAndForget(t *testing.T) {
	path := filepath.Join(t.TempDir(), "positions.json")
	s := reopen(t, path)
	if _, known := s.Files("a", "/logs/*.log"); known {
		t.Error("a new source must not be known")
	}
	if err := s.Begin("a", "/logs/*.log", nil); err != nil {
		t.Fatalf("Begin: %v", err)
	}
	s = reopen(t, path)
	if _, known := s.Files("a", "/logs/*.log"); !known {
		t.Error("a started source must be known after a restart")
	}
	if err := s.Commit(at("a", 1, 10), at("a", 2, 10)); err != nil {
		t.Fatalf("Commit: %v", err)
	}
	if err := s.Forget("a", "/logs/*.log", at("a", 1, 0).File); err != nil {
		t.Fatalf("Forget: %v", err)
	}
	if got := offsets(t, reopen(t, path), "a"); len(got) != 1 || got[2] != 10 {
		t.Errorf("after Forget: %v", got)
	}
}

func TestForgetKeepsPathWithoutFiles(t *testing.T) {
	path := filepath.Join(t.TempDir(), "positions.json")
	s := reopen(t, path)
	if err := s.Commit(at("a", 1, 10), at("a", 2, 20)); err != nil {
		t.Fatalf("Commit: %v", err)
	}
	if err := s.Forget("a", "/logs/*.log", at("a", 1, 0).File, at("a", 2, 0).File); err != nil {
		t.Fatalf("Forget: %v", err)
	}
	if got := offsets(t, reopen(t, path), "a"); got[1] != 10 || got[2] != 20 {
		t.Errorf("positions of files out of reach: %v", got)
	}

	files := s.sources[sourceKey{"a", "/logs/*.log"}]
	files[0].Gone = files[0].Gone.Add(-goneAge)
	if err := s.Forget("a", "/logs/*.log", files[0].File); err != nil {
		t.Fatalf("Forget: %v", err)
	}
	if got := offsets(t, reopen(t, path), "a"); len(got) != 1 || got[2] != 20 {
		t.Errorf("after a long time: %v", got)
	}
}

func TestNoteOfReadFileIsDropped(t *testing.T) {
	s := reopen(t, filepath.Join(t.TempDir(), "positions.json"))
	note := at("a", 1, 10)
	note.File.Head, note.File.HeadLen = "", 0
	if err := s.Begin(note.Source, note.Pattern, []Position{note}); err != nil {
		t.Fatal(err)
	}
	read := at("a", 1, 20)
	read.Path += ".1" // rotated before it could be read
	if err := s.Commit(read); err != nil {
		t.Fatal(err)
	}
	if files, _ := s.Files(note.Source, note.Pattern); len(files) != 1 {
		t.Errorf("positions: %+v", files)
	}
}

func TestFoundIsSaved(t *testing.T) {
	path := filepath.Join(t.TempDir(), "positions.json")
	s := reopen(t, path)
	file := at("a", 1, 10).File
	for _, step := range []func() error{
		func() error { return s.Commit(at("a", 1, 10)) },
		func() error { return s.Forget("a", "/logs/*.log", file) },
		func() error { return s.Found("a", "/logs/*.log", file) },
	} {
		if err := step(); err != nil {
			t.Fatal(err)
		}
	}
	if files, _ := reopen(t, path).Files("a", "/logs/*.log"); len(files) != 1 || !files[0].Gone.IsZero() {
		t.Errorf("after Found: %+v", files)
	}
}

func TestFailedSaveIsTriedAgain(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "later")
	path := filepath.Join(dir, "positions.json")
	s := reopen(t, path)
	for range 2 {
		if err := s.Commit(at("a", 1, 10)); err == nil {
			t.Fatal("Commit reported a save without a directory")
		}
	}
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := s.Commit(at("a", 1, 10)); err != nil {
		t.Fatalf("Commit: %v", err)
	}
	if got := offsets(t, reopen(t, path), "a"); got[1] != 10 {
		t.Errorf("after the repeated commit: %v", got)
	}
}

func TestOpenRefusesDamagedFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "positions.json")
	for _, content := range []string{"", "{", `{"version":99}`} {
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := Open(path); err == nil {
			t.Errorf("Open accepted %q", content)
		}
	}
}

func TestKeyTellsEntriesApart(t *testing.T) {
	base := at("a", 1, 10)
	replaced := base
	replaced.File.Generation = 1
	seen := map[string]bool{}
	for _, p := range []Position{base, at("a", 1, 11), at("a", 2, 10), at("b", 1, 10), replaced} {
		if seen[p.Key()] {
			t.Errorf("key repeated: %s", p.Key())
		}
		seen[p.Key()] = true
	}
	if base.Key() != at("a", 1, 10).Key() {
		t.Error("same entry gives different keys")
	}
}

func BenchmarkStoreCommit(b *testing.B) {
	path := filepath.Join(b.TempDir(), "positions.json")
	s, err := Open(path)
	if err != nil {
		b.Fatal(err)
	}
	b.ResetTimer()
	for i := range b.N {
		if err := s.Commit(at("a", 1, int64(i+1))); err != nil {
			b.Fatal(err)
		}
	}
}

func TestCommitSyncsParentDirectory(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "positions.json")
	s := reopen(t, path)

	var syncedDir string
	var existedAtSync bool
	orig := syncDirFunc
	t.Cleanup(func() { syncDirFunc = orig })
	syncDirFunc = func(d string) error {
		syncedDir = d
		_, err := os.Stat(path)
		existedAtSync = err == nil
		return nil
	}

	if err := s.Commit(at("a", 1, 10)); err != nil {
		t.Fatalf("Commit: %v", err)
	}
	if syncedDir != dir {
		t.Fatalf("synced dir = %q, want %q", syncedDir, dir)
	}
	if !existedAtSync {
		t.Fatal("positions file did not exist when parent directory was synced")
	}

	// A real directory sync failure must be reported and leave the store unsaved.
	syncErr := errors.New("sync failed")
	syncDirFunc = func(string) error { return syncErr }
	if err := s.Commit(at("a", 1, 20)); !errors.Is(err, syncErr) {
		t.Fatalf("Commit error = %v, want %v", err, syncErr)
	}
	if !s.Unsaved() {
		t.Fatal("store should remain unsaved after directory sync failure")
	}
}

func TestStore_ArchiveSinceRoundTripAndLegacyCompat(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "positions.json")
	cutoff := time.Date(2026, 12, 26, 12, 0, 0, 123, time.UTC)

	s := reopen(t, path)
	if err := s.BeginWithArchiveSince("a", "/logs/*.log", []Position{at("a", 1, 10)}, cutoff); err != nil {
		t.Fatalf("BeginWithArchiveSince: %v", err)
	}
	if got := reopen(t, path).ArchiveSince("a", "/logs/*.log"); !got.Equal(cutoff) {
		t.Fatalf("ArchiveSince after reopen = %v, want %v", got, cutoff)
	}

	// Legacy file without archive_since opens with zero ArchiveSince and can be migrated.
	legacyPath := filepath.Join(dir, "legacy.json")
	legacyJSON := `{"version":1,"sources":[{"name":"a","pattern":"/logs/*.log","files":[]}]}`
	if err := os.WriteFile(legacyPath, []byte(legacyJSON), 0o600); err != nil {
		t.Fatal(err)
	}
	legacy := reopen(t, legacyPath)
	if got := legacy.ArchiveSince("a", "/logs/*.log"); !got.IsZero() {
		t.Fatalf("legacy ArchiveSince = %v, want zero", got)
	}
	if err := legacy.SetArchiveSince("a", "/logs/*.log", cutoff); err != nil {
		t.Fatalf("SetArchiveSince: %v", err)
	}
	if got := reopen(t, legacyPath).ArchiveSince("a", "/logs/*.log"); !got.Equal(cutoff) {
		t.Fatalf("migrated ArchiveSince = %v, want %v", got, cutoff)
	}
}
