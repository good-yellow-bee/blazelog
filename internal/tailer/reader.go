package tailer

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/good-yellow-bee/blazelog/internal/position"
)

const (
	rotationAfter = 2 * time.Second // how long after a rotation missed files are searched
	missingAfter  = time.Second     // a file is missing for a moment in each rotation
	listTries     = 3               // a file that is being renamed can be absent from a directory listing
	listPause     = 10 * time.Millisecond
)

var (
	errNoFile   = errors.New("no such file yet, waiting for it")
	readDirFunc = os.ReadDir
)

var (
	compressedName   = regexp.MustCompile(`\.(gz|bz2|xz|zst|lz4|zip|Z)$`)
	rotatedSuffix    = regexp.MustCompile(`^[._-](\d[\d.:T_-]*|old|bak)$`)
	rotatedDate      = regexp.MustCompile(`^[._-]\d{4}-?\d{2}[\d.:T_-]*$`)
	rotatedSuffixEnd = regexp.MustCompile(`[._-](\d[\d.:T_-]*|old|bak)$`)
	rotatedDateEnd   = regexp.MustCompile(`[._-]\d{4}-?\d{2}[\d.:T_-]*$`)
)

type fileKey struct{ device, inode uint64 }

// reader reads all files of a MultiTailer. Everything runs in one goroutine.
type reader struct {
	mt   *MultiTailer
	opts *Options
	ctx  context.Context

	streams   []*stream // in reading order: older files of a path come first
	byInode   map[fileKey]*stream
	unindexed int // streams in r.streams without a fileKey
	replaced  []*replacedContent
	rotations []rotation
	notFound  map[position.FileID]bool // saved contents the last prune did not find
	unsure    map[string]unfinished    // possible copies still being written, by path
	nextGen   map[position.FileID]int  // by file without its generation

	seen            map[string]time.Time         // Position.Seen by path
	skip            map[string]position.Position // what files not readable at the first start held then, by path
	blind           bool                         // something could not be looked at, so nothing counts as gone or new
	since           time.Time                    // stands in for paths not in seen: files changed before are not ours
	archiveSince    time.Time                    // source-level cutoff for wildcard archives whose base was never seen
	wildcardUntil   time.Time                    // how long restart wildcard archive discovery stays active
	wildcardActive  bool                         // whether restart wildcard archive discovery is currently active
	wildcardScanned bool                         // whether restart wildcard archive discovery ran at least once
	wildcardRetry   map[string][]string          // wildcard dirs that could not be read during restart scan, by dir -> patterns
	wildcardRetryP  []string                     // wildcard patterns whose parent glob could not be read
	links           map[string]string            // where paths that are symbolic links lead
	warnedLinks     map[string]bool              // wildcard matches already warned for escaping their directory
	reported        map[string]string            // current problem by path
	missing         map[string]time.Time         // patterns without a file, since when
	outbox          []Line                       // reports to send
	buf             []byte
}

// rotation is a path whose file changed: more than one file may have come and gone.
type rotation struct {
	path  string
	since time.Time // files changed before were noticed
	until time.Time
}

// unfinished is a file that may be a copy still being written.
type unfinished struct {
	size  int64
	since time.Time // when it had grown to this size
}

// file is a file found on disk.
type file struct {
	at   string
	path string // path it was written under
	info os.FileInfo
}

// hiddenFile is a file that cannot be opened.
type hiddenFile struct {
	file
	err error
}

// open finds the files and where to start in each.
func (r *reader) open(fromEnd bool) error {
	r.byInode = make(map[fileKey]*stream)
	r.unsure = make(map[string]unfinished)
	r.nextGen = make(map[position.FileID]int)
	r.seen = make(map[string]time.Time)
	r.missing = make(map[string]time.Time)
	r.links = make(map[string]string)
	r.warnedLinks = make(map[string]bool)
	r.skip = make(map[string]position.Position)

	for _, pattern := range r.mt.patterns {
		if _, err := filepath.Match(pattern, ""); err != nil && !r.mt.literal {
			return fmt.Errorf("invalid glob pattern %q: %w", pattern, err)
		}
	}
	files, missing := r.match()
	if r.opts.MustExist && len(missing) > 0 {
		return fmt.Errorf("no files match pattern: %s", missing[0])
	}

	defer r.updateFiles()
	if r.opts.Positions != nil {
		if saved, known := r.opts.Positions.Files(r.opts.Source, r.mt.key()); known {
			return r.resume(saved, files)
		}
	}
	r.since = time.Now()
	r.begin(files, fromEnd)
	var futureNotes []position.Position
	if !r.mt.literal {
		r.archiveSince, futureNotes = r.wildcardCutoff(r.since)
	}
	if r.opts.Positions == nil {
		for i := range futureNotes {
			if _, known := r.seen[futureNotes[i].Path]; !known {
				r.seen[futureNotes[i].Path] = futureNotes[i].Seen
			}
		}
		return nil
	}
	start := []position.Position{}
	for _, s := range r.streams {
		if s.read > 0 {
			start = append(start, r.position(s, s.read, s.tail))
		} else {
			start = append(start, position.Position{Path: s.path, Seen: r.seen[s.path]})
		}
	}
	for _, p := range r.skip { //nolint:gocritic // a copy is wanted
		start = append(start, p)
	}
	for _, pattern := range missing {
		start = append(start, position.Position{Path: pattern, Seen: r.since})
	}
	if !r.mt.literal {
		if len(futureNotes) > 0 {
			have := make(map[string]bool, len(start))
			for i := range start {
				have[start[i].Path] = true
			}
			for i := range futureNotes {
				if !have[futureNotes[i].Path] {
					start = append(start, futureNotes[i])
					r.seen[futureNotes[i].Path] = futureNotes[i].Seen
					have[futureNotes[i].Path] = true
				}
			}
		}
		return r.opts.Positions.BeginWithArchiveSince(r.opts.Source, r.mt.key(), start, r.archiveSince)
	}
	return r.opts.Positions.Begin(r.opts.Source, r.mt.key(), start)
}

func (r *reader) begin(files []file, fromEnd bool) {
	if fromEnd {
		// Files rotated just now would look like missed ones later.
		for _, found := range slices.Clone(files) {
			for _, old := range r.rotatedFiles(found.path) {
				if !old.info.ModTime().Before(found.info.ModTime()) && !slices.ContainsFunc(files, func(f file) bool { return os.SameFile(f.info, old.info) }) {
					files = append(files, old)
				}
			}
		}
	}
	for _, found := range files {
		f, info, err := openFile(found.at)
		if err == nil && r.streamOf(info) != nil {
			f.Close() // matched under another name too
			continue
		}
		var s *stream
		if err == nil {
			s = newStream(found.path, f, info)
			if fromEnd && info.Size() > 0 {
				if err = s.skipTo(info.Size()); err != nil {
					f.Close()
				}
			}
		}
		if err != nil {
			r.report(found.at, err)
			if found.at == found.path {
				p := position.Position{Path: found.path, Seen: r.since}
				if fromEnd {
					p.Offset = found.info.Size()
				}
				if device, inode, err := position.InodeOf(found.info); err == nil { // else the path has to do
					p.File.Device, p.File.Inode = device, inode
				}
				r.skip[p.Path] = p
			}
			continue
		}
		s.at = found.at
		if found.at == found.path {
			r.seen[found.path] = info.ModTime()
		} else {
			s.orphan = true
		}
		if fromEnd {
			s.lastData = info.ModTime()
		}
		r.addStream(s)
	}
	if !fromEnd {
		r.markInitialCopies()
	}
}

// markInitialCopies marks rotated archives that duplicate a live file at first start.
func (r *reader) markInitialCopies() {
	dirs := make(map[*stream]string)
	dirOf := func(st *stream, p string) string {
		if d, ok := dirs[st]; ok {
			return d
		}
		d := canonicalDir(filepath.Dir(r.target(p)))
		dirs[st] = d
		return d
	}
	for _, s := range r.streams {
		if s.f == nil || s.info.Size() == 0 {
			continue
		}
		for _, o := range r.streams {
			if o == s || o.f == nil || o.isCopy() || !isRotated(r.target(o.path), s.at) || s.info.Size() > o.info.Size() {
				continue
			}
			if dirOf(s, s.at) != dirOf(o, o.path) {
				continue
			}
			if !sameStart(o.f, s.f) || !r.sameEnd(s, o) || !samePrefix(s.f, o.f, s.info.Size()) {
				continue
			}
			head := make([]byte, min(s.info.Size(), headMax))
			if n, _ := s.f.ReadAt(head, 0); n > 0 {
				if !o.headDone && len(o.head) < n {
					o.addHead(head[len(o.head):n])
				}
				o.hadCopy = true
				s.copied = position.Position{
					Path: o.path,
					File: position.FileID{Head: hashHead(head[:n]), HeadLen: n},
				}
				s.seenSize = s.info.Size()
				break
			}
		}
	}
}

// samePrefix reports whether the first size bytes of a and b are identical.
func samePrefix(a, b *os.File, size int64) bool {
	const bufSize = 32 * 1024
	bufA, bufB := make([]byte, bufSize), make([]byte, bufSize)
	for off := int64(0); off < size; {
		n := int(min(int64(bufSize), size-off))
		if _, err := a.ReadAt(bufA[:n], off); err != nil {
			return false
		}
		if _, err := b.ReadAt(bufB[:n], off); err != nil {
			return false
		}
		if !bytes.Equal(bufA[:n], bufB[:n]) {
			return false
		}
		off += int64(n)
	}
	return true
}

// resume finds the files read before a restart, wherever they are now.
func (r *reader) resume(saved []position.Position, matched []file) error {
	sort.SliceStable(saved, func(i, j int) bool { return saved[i].Seen.Before(saved[j].Seen) })
	newest := make(map[string]*position.Position)
	now := time.Now()
	for i := range saved {
		p := &saved[i]
		r.countGeneration(p.File)
		newest[p.Path] = p
		if p.File.HeadLen > 0 || !p.Seen.After(now) || r.since.IsZero() {
			r.since = p.Seen
		}
		if p.File.HeadLen == 0 && p.Offset > 0 {
			r.skip[p.Path] = *p
		}
	}

	bound := make(map[int]*stream)
	candidates, hidden := r.candidates(saved, matched)
	r.bind(bound, saved, candidates)
	for range listTries - 1 {
		if len(bound) == len(saved) {
			break
		}
		time.Sleep(listPause)
		closeAll(candidates)
		r.blind = false
		candidates, hidden = r.candidates(saved, matched)
		r.bind(bound, saved, candidates)
	}
	defer closeAll(candidates)

	var found, gone []position.FileID
	for i := range saved {
		p := &saved[i]
		if s := bound[i]; s != nil {
			r.addStream(s)
			found = append(found, p.File)
			continue
		}
		if p.File.HeadLen == 0 {
			continue
		}
		unseen := r.blind || r.mayBeIn(hidden, p)
		if !unseen && newest[p.Path].File == p.File && p.Gone.IsZero() {
			r.report(p.Path, fmt.Errorf("the file read before is gone, lines added to it after byte %d may be missing", p.Offset))
		}
		r.replaced = append(r.replaced, &replacedContent{mark: *p, since: time.Now()})
		if !unseen && !r.hasCopy(candidates, p) {
			gone = append(gone, p.File)
		}
	}
	for path, p := range newest {
		r.seen[path] = p.Seen
		r.watchRotation(path)
	}
	if !r.mt.literal {
		if archiveSince := r.opts.Positions.ArchiveSince(r.opts.Source, r.mt.key()); !archiveSince.IsZero() {
			r.archiveSince = archiveSince
			r.wildcardUntil = time.Now().Add(rotationAfter)
			r.wildcardActive = true
			r.wildcardScanned = false
		} else {
			// Legacy positions have no source-level archive baseline; persist one
			// now without importing pre-existing archives from before the first start.
			cutoff, futureNotes := r.wildcardCutoff(time.Now())
			r.archiveSince = cutoff
			for i := range futureNotes {
				if _, known := r.seen[futureNotes[i].Path]; !known {
					r.seen[futureNotes[i].Path] = futureNotes[i].Seen
				}
			}
			if err := r.opts.Positions.SetArchiveSince(r.opts.Source, r.mt.key(), r.archiveSince, futureNotes...); err != nil {
				r.report("positions", err)
			}
		}
	}
	if err := r.opts.Positions.Found(r.opts.Source, r.mt.key(), found...); err != nil {
		r.report("positions", err)
	}
	if err := r.opts.Positions.Forget(r.opts.Source, r.mt.key(), gone...); err != nil {
		r.report("positions", err)
	}
	return nil
}

// bind finds the files that hold the contents of saved positions.
func (r *reader) bind(bound map[int]*stream, saved []position.Position, candidates []*stream) {
	for _, s := range bound {
		for _, c := range candidates {
			if os.SameFile(c.info, s.info) {
				c.close()
			}
		}
	}
	try := func(fits func(p *position.Position, c *stream) bool) {
		for i := range saved {
			p := &saved[i]
			for _, c := range candidates {
				if bound[i] != nil || c.f == nil || !fits(p, c) || !r.hasContent(c.f, p) || c.skipTo(p.Offset) != nil {
					continue
				}
				s := *c
				c.f = nil // owned by s now
				s.path, s.id, s.hasID, s.orphan = p.Path, p.File, true, true
				bound[i] = &s
			}
		}
	}
	try(func(p *position.Position, c *stream) bool { return c.id.Inode == p.File.Inode })
	// The inode can differ in a copy, a restored file or on a network mount.
	try(func(p *position.Position, c *stream) bool { return c.at == p.Path || isRotated(r.target(p.Path), c.at) })
}

func closeAll(streams []*stream) {
	for _, s := range streams {
		s.close()
	}
}

// candidates opens the matched files and all others in the directories of saved positions.
// hidden are those of them that cannot be opened.
func (r *reader) candidates(saved []position.Position, matched []file) (candidates []*stream, hidden []hiddenFile) {
	files := append([]file(nil), matched...)
	dirs := make(map[string]bool)
	for i := range saved {
		path := saved[i].Path
		r.resolve(path)
		if dir := filepath.Dir(r.target(path)); !dirs[dir] {
			dirs[dir] = true
			files = append(files, r.listFiles(dir, func(name string) bool { return !compressedName.MatchString(name) })...)
		}
	}

	savedInodes := make(map[fileKey]bool, len(saved))
	for i := range saved {
		if saved[i].File.Inode != 0 {
			savedInodes[fileKey{saved[i].File.Device, saved[i].File.Inode}] = true
		}
	}
	couldMatch := func(found file) bool {
		device, inode, err := position.InodeOf(found.info)
		if err != nil {
			return true
		}
		if savedInodes[fileKey{device, inode}] {
			return true
		}
		for i := range saved {
			p := &saved[i]
			target := r.target(p.Path)
			if found.at == p.Path || found.at == target || isRotated(target, found.at) {
				return true
			}
		}
		return false
	}

	seen := make(map[position.FileID]bool)
	for _, found := range files {
		if !couldMatch(found) {
			continue
		}
		f, info, err := openFile(found.at)
		if err != nil {
			if !absent(err) {
				hidden = append(hidden, hiddenFile{found, err})
			}
			continue
		}
		c := newStream(found.at, f, info)
		c.id.Device, c.id.Inode, err = position.Inode(f)
		if err != nil || seen[c.id] {
			f.Close()
			continue
		}
		seen[c.id] = true
		candidates = append(candidates, c)
	}
	return candidates, hidden
}

// mayBeIn reports whether one of the hidden files may hold the content of p. Another file
// than the one read before does not if it was last changed before the content was seen.
func (r *reader) mayBeIn(hidden []hiddenFile, p *position.Position) bool {
	target := r.target(p.Path)
	return slices.ContainsFunc(hidden, func(h hiddenFile) bool {
		device, inode, err := position.InodeOf(h.info)
		same := err == nil && device == p.File.Device && inode == p.File.Inode
		if h.at != p.Path && h.at != target && !isRotated(target, h.at) || !same && h.info.ModTime().Before(p.Seen) {
			return false
		}
		r.report(h.at, h.err)
		return true
	})
}

// hasCopy reports whether a file may hold a shorter copy of the content. One that cannot be read may.
func (r *reader) hasCopy(candidates []*stream, p *position.Position) bool {
	for _, c := range candidates {
		if c.f != nil && isRotated(r.target(p.Path), c.at) && (r.hasHead(c.f, p) || r.blind) {
			return true
		}
	}
	return false
}

// pass reads everything there is. It returns false when reading was stopped.
func (r *reader) pass() bool {
	for {
		r.discover()
		more := false
		busy := make(map[string]bool)
		for _, s := range append([]*stream(nil), r.streams...) {
			if busy[s.path] {
				continue // an older file of this path comes first
			}
			got, ok := r.read(s)
			if !ok {
				return false
			}
			if got {
				more, busy[s.path] = true, true
			}
		}
		if !r.giveUpReplaced() || !r.sendReports() {
			return false
		}
		r.updateFiles()
		if !more {
			return true
		}
	}
}

func (r *reader) sendReports() bool {
	for i := range r.outbox {
		if !r.send(&r.outbox[i]) {
			return false
		}
	}
	r.outbox = nil
	return true
}

// finish sends what waits for more data.
func (r *reader) finish() {
	for _, c := range r.replaced {
		if c.waiting != nil && !r.flush(c.waiting) {
			return
		}
	}
	for _, s := range r.streams {
		if !r.flush(s) {
			return
		}
	}
}

// match lists the files the patterns lead to, oldest first, and the patterns without any.
func (r *reader) match() (files []file, missing []string) {
	for _, pattern := range r.mt.patterns {
		paths := []string{pattern}
		if !r.mt.literal {
			if matches := r.glob(pattern); len(matches) > 0 {
				paths = matches
			}
		}
		var patternRoot string
		if !r.mt.literal && hasMeta(pattern) {
			patternRoot = staticRoot(pattern)
		}
		found := false
		for _, path := range paths {
			info, err := os.Stat(path)
			if err != nil {
				if !absent(err) {
					r.report(path, err)
				} else if r.reported[path] != errNoFile.Error() {
					delete(r.reported, path) // another problem now
				}
				continue
			}
			if !info.Mode().IsRegular() || path != pattern && compressedName.MatchString(path) {
				continue
			}
			found = true
			r.resolve(path)
			if patternRoot != "" {
				r.warnOutsideRoot(path, patternRoot)
			}
			files = append(files, file{at: path, path: path, info: info})
		}
		if !found {
			missing = append(missing, pattern)
		}
	}
	sortByAge(files)
	return files, missing
}

// glob is filepath.Glob, but reports directories that cannot be read.
func (r *reader) glob(pattern string) []string {
	paths, _ := r.globDirs(pattern)
	return paths
}

func hasMeta(path string) bool { return strings.ContainsAny(path, `*?[\`) }

// staticRoot returns the canonical absolute directory prefix of pattern before any glob metacharacter.
func staticRoot(pattern string) string {
	dir := filepath.Dir(pattern)
	for hasMeta(dir) {
		parent := filepath.Dir(dir)
		if parent == dir {
			return ""
		}
		dir = parent
	}
	return canonicalDir(dir)
}

func canonicalDir(dir string) string {
	if abs, err := filepath.Abs(dir); err == nil {
		dir = abs
	}
	if resolved, err := filepath.EvalSymlinks(dir); err == nil {
		return resolved
	}
	return filepath.Clean(dir)
}

func (r *reader) warnOutsideRoot(path, root string) {
	if r.warnedLinks[path] {
		return
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return
	}
	if abs, err := filepath.Abs(resolved); err == nil {
		resolved = abs
	}
	rel, err := filepath.Rel(root, resolved)
	if err != nil || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))) {
		return
	}
	r.warnedLinks[path] = true
	r.outbox = append(r.outbox, Line{
		FilePath: path,
		Time:     time.Now(),
		Err:      fmt.Errorf("warning: %s follows a link outside %s to %s", path, root, resolved),
	})
}

// resolve remembers where a link leads: files are rotated there, not next to the link.
func (r *reader) resolve(path string) {
	if info, err := os.Lstat(path); err != nil || info.Mode()&os.ModeSymlink == 0 {
		delete(r.links, path)
	} else if target, err := filepath.EvalSymlinks(path); err == nil {
		r.links[path] = target
	}
}

// target returns the path itself, or where it leads if it is a link.
func (r *reader) target(path string) string {
	if target, ok := r.links[path]; ok {
		return target
	}
	return path
}

func sortByAge(files []file) {
	sort.SliceStable(files, func(i, j int) bool { return files[i].info.ModTime().Before(files[j].info.ModTime()) })
}

// discover compares the files on disk with the streams.
func (r *reader) discover() {
	r.blind = false
	files, missing := r.match()
	for _, pattern := range missing {
		since, ok := r.missing[pattern]
		if !ok {
			r.missing[pattern] = time.Now()
		} else if time.Since(since) > missingAfter && r.reported[pattern] == "" { // else the reason is known
			r.report(pattern, errNoFile)
		}
	}
	for _, pattern := range r.mt.patterns {
		if !slices.Contains(missing, pattern) {
			delete(r.missing, pattern)
			if r.reported[pattern] == errNoFile.Error() {
				r.solved(pattern)
			}
		}
	}

	linked := make(map[*stream]bool)
	var fresh []file
	for _, found := range files {
		if s := r.streamOf(found.info); s != nil {
			if !linked[s] {
				linked[s], s.at, s.orphan, s.linkTime = true, found.at, false, found.info.ModTime()
				r.reopen(s, found.info)
			}
			continue
		}
		fresh = append(fresh, found)
	}

	kept := r.streams[:0]
	for _, s := range r.streams {
		if !linked[s] {
			if !s.orphan {
				s.orphan = true
				r.watchRotation(s.path)
			}
			if s.f == nil && !r.follow(s) {
				r.flush(s) // a failed read leaves text behind
				r.unindexStream(s)
				continue
			}
		}
		kept = append(kept, s)
	}
	r.streams = kept

	fresh = append(fresh, r.missedFiles()...) // at equal age the current file first, to recognize its copy
	sortByAge(fresh)
	for _, found := range fresh {
		r.adopt(found)
	}
}

// follow keeps track of a closed file that no configured path leads to.
func (r *reader) follow(s *stream) bool {
	info, err := os.Stat(s.at)
	if err != nil || !os.SameFile(info, s.info) {
		found := r.onDisk(s)
		if found == nil {
			return r.blind
		}
		s.at, info = found.at, found.info
	}
	r.reopen(s, info)
	return true
}

// reopen opens a closed file again once it changed.
func (r *reader) reopen(s *stream, now os.FileInfo) {
	if s.f != nil || now.Size() == s.seenSize && now.ModTime().Equal(s.modTime) {
		return
	}
	f, info, err := openFile(s.at)
	if err != nil {
		r.report(s.at, err)
		return
	}
	if !os.SameFile(info, s.info) {
		f.Close()
		return
	}
	s.f, s.lastData = f, time.Now()
}

func (r *reader) watchRotation(path string) {
	until := time.Now().Add(rotationAfter)
	for i := range r.rotations {
		if r.rotations[i].path == path {
			r.rotations[i].until = until // r.seen did not change since it began
			return
		}
	}
	r.rotations = append(r.rotations, rotation{path: path, since: r.seenAt(path), until: until})
}

func (r *reader) seenAt(path string) time.Time {
	if seen, ok := r.seen[path]; ok {
		return seen
	}
	if !r.mt.literal && !r.archiveSince.IsZero() {
		return r.archiveSince
	}
	return r.since
}

// rotatedFiles lists the files that log rotation left of the one at path.
func (r *reader) rotatedFiles(path string) []file {
	target := r.target(path)
	files := r.listFiles(filepath.Dir(target), func(name string) bool { return isRotated(target, name) })
	for i := range files {
		files[i].path = path
	}
	return files
}

// missedFiles finds files that came and were rotated away before they were seen.
func (r *reader) missedFiles() []file {
	maps.DeleteFunc(r.unsure, func(_ string, u unfinished) bool { return time.Since(u.since) > 2*r.opts.copyAfter })
	hasWildcardRetry := len(r.wildcardRetry) > 0 || len(r.wildcardRetryP) > 0
	if len(r.rotations) == 0 && !r.wildcardActive && !hasWildcardRetry {
		return nil
	}

	now := time.Now()
	type dirScan struct {
		entries []fs.DirEntry
		infos   map[string]os.FileInfo
		blind   bool
	}
	dirCache := make(map[string]*dirScan)
	scanDir := func(dir string) *dirScan {
		if cached, ok := dirCache[dir]; ok {
			return cached
		}
		entries, err := readDirFunc(dir)
		res := &dirScan{}
		if err != nil {
			if !absent(err) {
				res.blind = true
				r.report(dir, err)
			}
		} else {
			r.solved(dir)
			res.entries = entries
		}
		dirCache[dir] = res
		return res
	}
	entryInfo := func(scan *dirScan, dir string, entry fs.DirEntry) (info os.FileInfo, ok, blind bool) {
		if scan.infos != nil {
			if cached, found := scan.infos[entry.Name()]; found {
				return cached, true, false
			}
		}
		info, err := entry.Info()
		if err != nil {
			r.unseen(filepath.Join(dir, entry.Name()), err)
			return nil, false, !absent(err)
		}
		if scan.infos == nil {
			scan.infos = make(map[string]os.FileInfo)
		}
		scan.infos[entry.Name()] = info
		return info, true, false
	}

	var files []file
	rotBlind := make([]bool, len(r.rotations))
	rotByDir := make(map[string]map[string][]int)
	var rotDirs []string
	for i, rot := range r.rotations {
		target := r.target(rot.path)
		dir, base := filepath.Dir(target), filepath.Base(target)
		byBase, ok := rotByDir[dir]
		if !ok {
			byBase = make(map[string][]int)
			rotByDir[dir] = byBase
			rotDirs = append(rotDirs, dir)
		}
		byBase[base] = append(byBase[base], i)
	}

	for _, dir := range rotDirs {
		byBase := rotByDir[dir]
		scan := scanDir(dir)
		if scan.blind {
			r.blind = true
			for _, idxs := range byBase {
				for _, idx := range idxs {
					rotBlind[idx] = true
				}
			}
			continue
		}
		for _, entry := range scan.entries {
			name := entry.Name()
			if !entry.Type().IsRegular() || compressedName.MatchString(name) {
				continue
			}
			var matched []int
			forEachRotatedBaseName(name, func(base string) {
				if idxs := byBase[base]; len(idxs) > 0 {
					matched = append(matched, idxs...)
				}
			})
			if len(matched) == 0 {
				continue
			}
			info, ok, blind := entryInfo(scan, dir, entry)
			if !ok {
				if blind {
					for _, idx := range matched {
						rotBlind[idx] = true
					}
				}
				continue
			}
			if r.streamOf(info) != nil {
				continue
			}
			fullPath := filepath.Join(dir, name)
			for _, idx := range matched {
				if info.ModTime().Before(r.rotations[idx].since) {
					continue
				}
				files = append(files, file{at: fullPath, path: r.rotations[idx].path, info: info})
			}
		}
	}

	active := r.rotations[:0]
	for i, rot := range r.rotations {
		if rotBlind[i] {
			rot.until = time.Now().Add(rotationAfter)
		}
		if now.Before(rot.until) || len(r.unsure) > 0 {
			active = append(active, rot)
		}
	}
	r.rotations = active

	wasWildcardActive := r.wildcardActive
	if r.wildcardActive || hasWildcardRetry {
		if r.wildcardActive && !r.wildcardScanned {
			r.wildcardScanned = true
			r.wildcardUntil = now.Add(rotationAfter)
		}
		scanActive := r.wildcardActive && (now.Before(r.wildcardUntil) || len(r.unsure) > 0)
		if !r.mt.literal && !r.archiveSince.IsZero() && (scanActive || hasWildcardRetry) {
			knownTargets := make(map[string]bool, len(r.seen))
			for path := range r.seen {
				knownTargets[r.target(path)] = true
			}
			wildByDir := make(map[string][]string)
			var wildDirs []string
			addWildDir := func(dir, pattern string) {
				if _, ok := wildByDir[dir]; !ok {
					wildDirs = append(wildDirs, dir)
				}
				if !slices.Contains(wildByDir[dir], pattern) {
					wildByDir[dir] = append(wildByDir[dir], pattern)
				}
			}
			patternsToGlob := r.wildcardRetryP
			if scanActive {
				patternsToGlob = r.mt.patterns
			}
			var nextRetryP []string
			for _, pattern := range patternsToGlob {
				if !hasMeta(pattern) {
					continue
				}
				dirs, globBlind := r.globDirs(filepath.Dir(pattern))
				if globBlind {
					r.blind = true
					nextRetryP = append(nextRetryP, pattern)
				}
				for _, dir := range dirs {
					addWildDir(dir, pattern)
				}
			}
			for dir, patterns := range r.wildcardRetry {
				for _, pattern := range patterns {
					addWildDir(dir, pattern)
				}
			}
			nextRetry := make(map[string][]string)
			for _, dir := range wildDirs {
				patterns := wildByDir[dir]
				scan := scanDir(dir)
				if scan.blind {
					r.blind = true
					nextRetry[dir] = patterns
					continue
				}
				byBase := rotByDir[dir]
				dirBlind := false
				for _, entry := range scan.entries {
					name := entry.Name()
					if !entry.Type().IsRegular() || compressedName.MatchString(name) {
						continue
					}
					fullPath := filepath.Join(dir, name)
					var matchedBase string
					forEachRotatedBaseName(name, func(baseName string) {
						if matchedBase != "" {
							return
						}
						if matchesAnyName(patterns, baseName) {
							matchedBase = filepath.Join(dir, baseName)
						}
					})
					if matchedBase == "" {
						continue
					}
					if _, known := r.seen[matchedBase]; known || knownTargets[matchedBase] {
						continue
					}
					if len(byBase[filepath.Base(matchedBase)]) > 0 {
						continue
					}
					info, ok, blind := entryInfo(scan, dir, entry)
					if !ok {
						if blind {
							dirBlind = true
						}
						continue
					}
					if info.ModTime().Before(r.archiveSince) || r.streamOf(info) != nil {
						continue
					}
					files = append(files, file{at: fullPath, path: matchedBase, info: info})
				}
				if dirBlind {
					nextRetry[dir] = patterns
				}
			}
			r.wildcardRetry = nextRetry
			r.wildcardRetryP = nextRetryP
		}
		if r.wildcardActive && !now.Before(r.wildcardUntil) && len(r.unsure) == 0 {
			r.wildcardActive = false
		}
	}

	if len(r.rotations) == 0 && !r.wildcardActive && (len(rotDirs) > 0 || wasWildcardActive) {
		r.prune()
	}
	return files
}

// matchesAnyName matches a name in a directory that the patterns were expanded to.
// The directory is left out: its path is clean, that of a pattern may not be.
func matchesAnyName(patterns []string, name string) bool {
	for _, pattern := range patterns {
		if matched, _ := filepath.Match(filepath.Base(pattern), name); matched {
			return true
		}
	}
	return false
}

// globDirs expands a directory pattern and reports whether any directory could not be read.
func (r *reader) globDirs(pattern string) (dirs []string, blind bool) {
	dir, base := filepath.Dir(pattern), filepath.Base(pattern)
	if dir == pattern || !hasMeta(pattern) {
		return []string{pattern}, false
	}
	parents, parentBlind := r.globDirs(dir)
	blind = parentBlind
	for _, parent := range parents {
		if !hasMeta(base) {
			dirs = append(dirs, filepath.Join(parent, base))
			continue
		}
		entries, err := readDirFunc(parent)
		if err != nil {
			if !absent(err) {
				blind = true
				r.report(parent, err)
			}
			continue
		}
		r.solved(parent)
		for _, entry := range entries {
			if ok, _ := filepath.Match(base, entry.Name()); ok {
				dirs = append(dirs, filepath.Join(parent, entry.Name()))
			}
		}
	}
	return dirs, blind
}

// unused returns the saved positions of contents that are not being read.
func (r *reader) unused() []position.Position {
	if r.opts.Positions == nil {
		return nil
	}
	saved, _ := r.opts.Positions.Files(r.opts.Source, r.mt.key())
	return slices.DeleteFunc(saved, func(p position.Position) bool {
		return p.File.HeadLen == 0 || slices.ContainsFunc(r.streams, func(s *stream) bool { return s.id == p.File })
	})
}

// prune forgets saved positions of contents that are gone.
func (r *reader) prune() {
	unused := r.unused()
	if len(unused) == 0 {
		return
	}
	before := r.blind
	r.blind = false
	defer func() { r.blind = r.blind || before }()
	candidates, hidden := r.candidates(unused, nil)
	defer closeAll(candidates)
	if r.blind {
		return
	}
	var gone []position.FileID
	notFound := make(map[position.FileID]bool)
	for i := range unused {
		p := &unused[i]
		if r.hasCopy(candidates, p) || r.mayBeIn(hidden, p) {
			continue
		}
		// A file that is being renamed can be absent from the list, so once is not enough.
		if r.notFound[p.File] {
			gone = append(gone, p.File)
		} else {
			notFound[p.File] = true
		}
	}
	r.notFound = notFound
	if err := r.opts.Positions.Forget(r.opts.Source, r.mt.key(), gone...); err != nil {
		r.report("positions", err)
	}
}

// adopt starts reading a file seen for the first time.
func (r *reader) adopt(found file) {
	f, info, err := openFile(found.at)
	if err != nil {
		r.unseen(found.at, err)
	} else if r.streamOf(info) != nil {
		f.Close()
		return
	} else {
		s := newStream(found.path, f, info)
		s.at, s.linkTime = found.at, info.ModTime()
		if err = r.place(s); err == nil {
			return
		}
		f.Close()
	}
	if found.at != found.path && !absent(err) {
		r.watchRotation(found.path) // try again, however long it takes
	}
}

var errLater = errors.New("cannot be told yet")

// place finds out what s holds and lets reading go on there. With an error s is not read yet.
func (r *reader) place(s *stream) error {
	r.blind = false
	if old := r.continued(s); old != nil {
		r.insertStream(0, old)
		return nil
	}
	if r.returned(s) {
		return nil
	}
	copied, unsure := r.originalOf(s)
	if r.blind {
		return errLater
	}
	if unsure {
		u, ok := r.unsure[s.at]
		if !ok || u.size != s.info.Size() {
			u = unfinished{size: s.info.Size(), since: time.Now()}
			r.unsure[s.at] = u
		}
		if time.Since(u.since) < r.opts.copyAfter {
			return errLater
		}
	}
	for path, p := range r.skip { //nolint:gocritic // there are few
		fits := s.at == path
		if p.File.Inode != 0 {
			fits = (fits || isRotated(r.target(path), s.at)) && sameInode(s, &p)
		}
		if !fits {
			continue
		}
		if s.info.Size() >= p.Offset {
			if err := s.skipTo(p.Offset); err != nil {
				r.unseen(s.at, err)
				return errLater
			}
		}
		delete(r.skip, path)
	}
	delete(r.unsure, s.at)
	if s.copied = copied; s.isCopy() {
		s.seenSize = s.info.Size()
	}

	// A missed file goes before the one that is at the path now.
	i := len(r.streams)
	if s.at != s.path {
		if j := slices.IndexFunc(r.streams, func(o *stream) bool { return o.at == s.path }); j >= 0 {
			i = j
		}
	}
	r.insertStream(i, s)
	return nil
}

// returned goes on with a content whose file was exchanged for another that holds the same,
// as an editor does, or was out of reach for a while, as on a disk that is mounted late.
// A content of one line is too little to tell in another file: it is taken for a new one.
func (r *reader) returned(s *stream) bool {
	for _, o := range r.streams {
		if o.orphan && o.path == s.path && o.read > int64(len(o.head)) && r.holds(s.f, o) && r.onDisk(o) == nil && !r.blind {
			o.close()
			r.moveStream(o, s)
			return true
		}
	}
	unused := r.unused()
	for i := range unused {
		p := &unused[i]
		if slices.ContainsFunc(r.replaced, func(c *replacedContent) bool { return c.mark.File == p.File && c.mark.Offset > p.Offset }) {
			continue // read further than that, only not committed yet
		}
		if (s.at == p.Path || isRotated(r.target(p.Path), s.at)) && (p.Offset > int64(p.File.HeadLen) || sameInode(s, p)) && r.hasContent(s.f, p) && s.skipTo(p.Offset) == nil {
			s.path, s.id, s.hasID = p.Path, p.File, true
			r.addStream(s)
			r.replaced = slices.DeleteFunc(r.replaced, func(c *replacedContent) bool { return c.mark.File == p.File })
			if err := r.opts.Positions.Found(r.opts.Source, r.mt.key(), p.File); err != nil {
				r.report("positions", err)
			}
			return true
		}
	}
	return false
}

func sameInode(s *stream, p *position.Position) bool {
	device, inode, err := position.Inode(s.f)
	return err == nil && device == p.File.Device && inode == p.File.Inode
}

// onDisk finds the file of s in the directory of its log, or returns nil.
func (r *reader) onDisk(s *stream) *file {
	files := r.listFiles(filepath.Dir(r.target(s.path)), func(string) bool { return true })
	for i := range files {
		if os.SameFile(files[i].info, s.info) {
			return &files[i]
		}
	}
	return nil
}

// continued returns the replaced content that goes on in the file of s, if it does.
func (r *reader) continued(s *stream) *stream {
	for i, c := range r.replaced {
		if !isRotated(r.target(c.mark.Path), s.at) || s.info.Size() <= c.mark.Offset || !r.hasContent(s.f, &c.mark) {
			continue
		}
		old := c.waiting
		if old == nil {
			old = &stream{path: c.mark.Path, f: s.f, id: c.mark.File, hasID: true}
			if err := old.skipTo(c.mark.Offset); err != nil {
				return nil
			}
		}
		old.moveTo(s)
		r.replaced = slices.Delete(r.replaced, i, i+1)
		return old
	}
	return nil
}

// giveUpReplaced sends what was read last from replaced contents whose copy did not appear.
func (r *reader) giveUpReplaced() bool {
	for _, c := range r.replaced {
		if c.waiting != nil && time.Since(c.since) > rotationAfter {
			if !r.flush(c.waiting) {
				return false
			}
			c.waiting = nil
		}
	}
	r.replaced = slices.DeleteFunc(r.replaced, func(c *replacedContent) bool {
		return time.Since(c.since) > r.opts.copyAfter && !r.searching(c.mark.Path)
	})
	return true
}

// originalOf finds the content that s is a copy of, as copytruncate makes them.
// unsure means that s may be a copy that is not finished yet.
func (r *reader) originalOf(s *stream) (original position.Position, unsure bool) {
	for _, c := range r.replaced {
		if !isRotated(r.target(c.mark.Path), s.at) {
			continue
		}
		if s.info.Size() < int64(c.mark.File.HeadLen) { // perhaps only just created
			unsure = true
		} else if r.hasHead(s.f, &c.mark) && (s.info.Size() <= c.mark.Offset || r.hasContent(s.f, &c.mark)) {
			return c.mark, false
		}
	}
	for _, o := range r.streams {
		if o.isCopy() || !isRotated(r.target(o.path), s.at) {
			continue
		}
		if !o.headDone && (o.read > 0 || !o.hasID) { // too little was read to tell
			unsure = unsure || o.f != nil && sameStart(o.f, s.f)
			continue
		}
		if s.info.Size() >= o.read {
			if r.holds(s.f, o) {
				return o.mark(), false
			}
			continue
		}
		head := make([]byte, min(s.info.Size(), int64(len(o.head))))
		if n, _ := s.f.ReadAt(head, 0); n == len(head) && bytes.HasPrefix(o.head, head) {
			if n == len(o.head) && r.sameEnd(s, o) {
				return o.mark(), false
			}
			unsure = true
		}
	}
	return position.Position{}, unsure
}

// sameStart reports whether two files begin with the same bytes.
func sameStart(a, b *os.File) bool {
	x, y := make([]byte, headMax), make([]byte, headMax)
	n, _ := a.ReadAt(x, 0)
	m, _ := b.ReadAt(y, 0)
	n = min(n, m)
	return n > 0 && bytes.Equal(x[:n], y[:n])
}

// sameEnd reports whether the last bytes of s are at the same place in the file of o.
func (r *reader) sameEnd(s, o *stream) bool {
	f := o.f
	if f == nil {
		var err error
		if f, _, err = openFile(o.at); err != nil {
			r.unseen(o.at, err)
			return false
		}
		defer f.Close()
	}
	n := min(s.info.Size(), tailLen)
	x, y := make([]byte, n), make([]byte, n)
	_, errX := s.f.ReadAt(x, s.info.Size()-n)
	_, errY := f.ReadAt(y, s.info.Size()-n)
	return errX == nil && errY == nil && bytes.Equal(x, y)
}

// hasHead reports whether f begins with the first line of the marked content.
func (r *reader) hasHead(f *os.File, m *position.Position) bool {
	if m.File.HeadLen <= 0 || m.File.HeadLen > headMax {
		return false
	}
	head := make([]byte, m.File.HeadLen)
	return r.readAt(f, head, 0) && hashHead(head) == m.File.Head
}

// hasContent reports whether f holds the marked content up to its offset.
func (r *reader) hasContent(f *os.File, m *position.Position) bool {
	if m.Offset == 0 {
		return r.hasHead(f, m)
	}
	if m.TailLen <= 0 || m.TailLen > tailLen || m.Offset < int64(m.TailLen) || !r.hasHead(f, m) {
		return false
	}
	tail := make([]byte, m.TailLen)
	return r.readAt(f, tail, m.Offset-int64(m.TailLen)) && crc32.Checksum(tail, castagnoli) == m.Tail
}

// readAt fills data. It returns false at the end of the file, and when reading fails.
func (r *reader) readAt(f *os.File, data []byte, offset int64) bool {
	_, err := f.ReadAt(data, offset)
	if err != nil && !errors.Is(err, io.EOF) {
		r.unseen(f.Name(), err)
	}
	return err == nil
}

// holds reports whether f holds everything read from s.
func (r *reader) holds(f *os.File, s *stream) bool {
	m := s.mark()
	return r.hasContent(f, &m)
}

// read takes the next chunk of a file. got tells whether there was one.
func (r *reader) read(s *stream) (got, ok bool) {
	if s.f == nil {
		return false, true
	}
	info, err := s.f.Stat()
	if err != nil {
		return false, r.failed(s, err)
	}
	size := info.Size()
	if s.seenSize == size && s.read == size && info.ModTime().Equal(s.modTime) {
		r.confirm(s)
		return false, r.quiet(s)
	}
	if s.isCopy() {
		r.blind = false
		if size > s.seenSize || !r.hasHead(s.f, &s.copied) && !r.blind {
			return false, r.replace(s) // it may hold more than the original now, or be the next copy
		}
		s.seenSize, s.modTime = size, info.ModTime()
		return false, r.quiet(s)
	}

	head := r.buf[:len(s.head)]
	if n, err := s.f.ReadAt(head, 0); err != nil && !errors.Is(err, io.EOF) {
		return false, r.failed(s, err)
	} else if size < s.read || !bytes.Equal(head[:n], s.head) {
		return true, r.replace(s)
	}

	// The bytes before the offset are read again in the same call: when they are
	// still the same, the new ones belong to the same content.
	start := s.read - int64(len(s.tail))
	n, err := s.f.ReadAt(r.buf[:len(s.tail)+chunkLen], start)
	if err != nil && !errors.Is(err, io.EOF) {
		return false, r.failed(s, err)
	}
	if n < len(s.tail) || !bytes.Equal(r.buf[:len(s.tail)], s.tail) {
		return true, r.replace(s)
	}
	if s.read == 0 && s.hasID && (n < s.id.HeadLen || hashHead(r.buf[:s.id.HeadLen]) != s.id.Head) {
		return true, r.replace(s) // known from before a restart, but exchanged since
	}
	if s.read == 0 && !s.orphan {
		// Another content may have come and gone since the last look.
		r.watchRotation(s.path)
	}
	r.confirm(s)
	r.solved(s.at)
	s.seenSize, s.modTime = size, info.ModTime()
	if n == len(s.tail) {
		return false, r.quiet(s)
	}
	s.lastData = time.Now()
	return true, r.sendReports() && r.split(s, r.buf[:n], start)
}

// confirm notes that the file at the path still held the content of s when it was last looked at.
// While rotated files are searched, those found late must still count as new after a restart.
func (r *reader) confirm(s *stream) {
	if !s.orphan && !r.searching(s.path) && s.linkTime.After(r.seenAt(s.path)) {
		r.seen[s.path] = s.linkTime
	}
}

// searching reports whether files rotated away from path are still looked for.
func (r *reader) searching(path string) bool {
	return slices.ContainsFunc(r.rotations, func(rot rotation) bool { return rot.path == path })
}

// split sends the complete lines of a chunk that starts at the file offset start.
func (r *reader) split(s *stream, chunk []byte, start int64) bool {
	i := len(s.tail)
	if !s.headDone {
		if skip := int64(len(s.head)) - (start + int64(i)); skip < int64(len(chunk)-i) {
			s.addHead(chunk[i+int(max(skip, 0)):])
		}
	}
	for i < len(chunk) {
		if !s.hasPartial() {
			// A program that does not append leaves a gap of zero bytes after copytruncate.
			for i < len(chunk) && chunk[i] == 0 {
				i++
			}
		}
		n := bytes.IndexByte(chunk[i:], '\n')
		if n < 0 {
			s.add(chunk[i:], r.opts.MaxLineBytes)
			break
		}
		s.add(chunk[i:i+n], r.opts.MaxLineBytes)
		i += n + 1
		if !r.sendText(s, start+int64(i), chunk[max(0, i-tailLen):i], false) {
			return false
		}
	}
	s.read = start + int64(len(chunk))
	s.tail = append([]byte(nil), chunk[max(0, len(chunk)-tailLen):]...)
	return true
}

// quiet handles a file without new data.
func (r *reader) quiet(s *stream) bool {
	idle := time.Since(s.lastData)
	if s.hasPartial() {
		if idle < r.opts.PartialAfter {
			return true
		}
		if !r.sendText(s, s.read, s.tail, true) {
			return false
		}
	}
	if r.opts.QuietAfter > 0 && s.unquiet && idle >= r.opts.QuietAfter && !r.sendQuiet(s, false) {
		return false
	}
	if idle >= r.opts.closeAfter {
		s.close()
	}
	return true
}

// flush sends all that waits, without the time limits.
func (r *reader) flush(s *stream) bool {
	if s.hasPartial() && !r.sendText(s, s.read, s.tail, true) {
		return false
	}
	// Without an identity nothing was sent, so there is nothing to retire.
	return r.opts.QuietAfter == 0 || !s.hasID || (!s.unquiet && !s.continued) || r.sendQuiet(s, true)
}

// replace handles a file whose content was exchanged in place, as copytruncate does, or
// whose inode was given to a new file. What the file holds now is found like any new file.
func (r *reader) replace(s *stream) bool {
	r.watchRotation(s.path)
	var c *stream
	if s.headDone || s.hasID || s.hadCopy { // else not even a line was read: a copy of it is read like a new file
		r.position(s, s.read, s.tail) // gives the content its identity while the file is at hand
		c = r.findCopy(s)
		for i := 1; i < listTries && c == nil; i++ {
			time.Sleep(listPause)
			c = r.findCopy(s)
		}
		if c == nil {
			mark := s.mark()
			mark.File, mark.Path = s.id, s.path
			r.replaced = append(r.replaced, &replacedContent{mark: mark, waiting: s, since: time.Now()})
		}
	}
	s.close()
	r.streams = slices.DeleteFunc(r.streams, func(other *stream) bool {
		if other == s {
			if c == nil {
				r.unindexStream(other)
				return true
			}
			return false
		}
		if c == nil || !os.SameFile(other.info, c.info) {
			return false
		}
		other.close()
		r.unindexStream(other)
		return true
	})
	if c != nil {
		r.moveStream(s, c) // the copy holds what was not read before the file was emptied
	}
	return true
}

// findCopy opens the rotated file that holds the content of s and possibly more.
func (r *reader) findCopy(s *stream) *stream {
	var best *stream
	for _, found := range r.rotatedFiles(s.path) {
		f, info, err := openFile(found.at)
		if err != nil {
			r.unseen(found.at, err)
			continue
		}
		if known := r.streamOf(info); known != nil && !known.isCopy() || !r.holds(f, s) || best != nil && info.Size() <= best.info.Size() {
			f.Close()
			continue
		}
		if best != nil {
			best.close()
		}
		best = newStream(found.at, f, info)
	}
	if best != nil {
		return best
	}
	for _, o := range r.streams { // the directory may not be readable now
		if o.isCopy() && o.f != nil && isRotated(r.target(s.path), o.at) && r.holds(o.f, s) && (best == nil || o.info.Size() > best.info.Size()) {
			best = o
		}
	}
	if best == nil {
		return nil
	}
	known := *best
	best.f = nil // owned by known now
	return &known
}

func (r *reader) sendText(s *stream, offset int64, tail []byte, partial bool) bool {
	text, cut := s.take()
	continued := s.continued
	s.unquiet, s.continued = true, partial
	return r.send(&Line{Text: text, Cut: cut, Partial: partial, Continued: continued, FilePath: s.path, Time: time.Now(), Position: r.position(s, offset, tail)})
}

func (r *reader) sendQuiet(s *stream, retired bool) bool {
	s.unquiet = false
	return r.send(&Line{Quiet: true, Retired: retired, FilePath: s.path, Time: time.Now(), Position: r.position(s, s.read, s.tail)})
}

func (r *reader) send(line *Line) bool {
	select {
	case r.mt.lines <- *line:
		return true
	case <-r.ctx.Done():
	case <-r.mt.done:
	}
	return false
}

// position describes a place in s, giving the file its identity on first use.
func (r *reader) position(s *stream, offset int64, tail []byte) position.Position {
	if !s.hasID {
		device, inode, err := position.Inode(s.f)
		if err != nil {
			r.report(s.at, err)
		}
		s.id = position.FileID{Device: device, Inode: inode, Head: hashHead(s.head), HeadLen: len(s.head)}
		s.id.Generation = r.nextGen[s.id]
		s.hasID = true
		r.countGeneration(s.id)
		if s.start == 0 && s.headDone && r.opts.Positions != nil {
			// Noted before its first entry is committed, so a restart finds it after a rotation.
			if err := r.opts.Positions.Commit(r.at(s, 0, nil)); err != nil {
				r.report("positions", err)
			}
		}
	}
	return r.at(s, offset, tail)
}

func (r *reader) at(s *stream, offset int64, tail []byte) position.Position {
	return position.Position{
		Source: r.opts.Source, Pattern: r.mt.key(),
		File: s.id, Path: s.path, Offset: offset,
		Tail: crc32.Checksum(tail, castagnoli), TailLen: len(tail), Seen: r.seenAt(s.path),
	}
}

func (r *reader) countGeneration(id position.FileID) {
	next := id.Generation + 1
	id.Generation = 0
	r.nextGen[id] = max(r.nextGen[id], next)
}

func (r *reader) addStream(s *stream) {
	r.streams = append(r.streams, s)
	r.indexStream(s)
}

func (r *reader) insertStream(i int, s *stream) {
	r.streams = slices.Insert(r.streams, i, s)
	r.indexStream(s)
}

func (r *reader) moveStream(s, c *stream) {
	r.unindexStream(s)
	s.moveTo(c)
	r.indexStream(s)
}

func (r *reader) indexStream(s *stream) {
	if device, inode, err := position.InodeOf(s.info); err == nil {
		if r.byInode == nil {
			r.byInode = make(map[fileKey]*stream)
		}
		r.byInode[fileKey{device, inode}] = s
		return
	}
	r.unindexed++
}

func (r *reader) unindexStream(s *stream) {
	if device, inode, err := position.InodeOf(s.info); err == nil {
		key := fileKey{device, inode}
		if r.byInode[key] == s {
			delete(r.byInode, key)
		}
		return
	}
	if r.unindexed > 0 {
		r.unindexed--
	}
}

func (r *reader) streamOf(info os.FileInfo) *stream {
	if device, inode, err := position.InodeOf(info); err == nil {
		if s := r.byInode[fileKey{device, inode}]; s != nil && os.SameFile(s.info, info) {
			return s
		}
		if r.unindexed == 0 {
			return nil
		}
	}
	for _, s := range r.streams {
		if os.SameFile(s.info, info) {
			return s
		}
	}
	return nil
}

// failed reports a file that cannot be read now and tries it again later.
func (r *reader) failed(s *stream, err error) bool {
	r.report(s.at, err)
	if s.hasPartial() {
		r.position(s, s.read, s.tail) // the text may have to be sent without the file
	}
	s.close()
	s.seenSize = -1
	return true
}

// absent tells that there is nothing at a path from errors in looking at it.
func absent(err error) bool {
	return errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR)
}

// unseen notes that a file or directory is there but could not be looked at.
func (r *reader) unseen(path string, err error) {
	if !absent(err) {
		r.blind = true
		r.report(path, err)
	}
}

// report tells about a problem with a path once, until it changes or is solved.
func (r *reader) report(path string, err error) {
	reason := err.Error()
	if pathErr := (*fs.PathError)(nil); errors.As(err, &pathErr) {
		reason = pathErr.Err.Error() // the same for stat, lstat and open
	}
	if r.reported[path] == reason {
		return
	}
	r.reported[path] = reason
	r.outbox = append(r.outbox, Line{FilePath: path, Time: time.Now(), Err: fmt.Errorf("%s: %w", path, err)})
}

func (r *reader) solved(path string) {
	if _, ok := r.reported[path]; ok {
		delete(r.reported, path)
		r.outbox = append(r.outbox, Line{FilePath: path, Time: time.Now(), Err: fmt.Errorf("%s: can be read now", path)})
	}
}

func (r *reader) updateFiles() {
	files := []string{}
	for _, s := range r.streams {
		if !s.orphan {
			files = append(files, s.at)
		}
	}
	r.mt.setFiles(files)
}

func (r *reader) close() { closeAll(r.streams) }

func openFile(path string) (*os.File, os.FileInfo, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, nil, err
	}
	info, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, nil, err
	}
	return f, info, nil
}

// listFiles returns the regular files of a directory whose names are wanted.
func (r *reader) listFiles(dir string, wanted func(name string) bool) []file {
	entries, err := os.ReadDir(dir)
	if err != nil {
		r.unseen(dir, err)
		return nil
	}
	r.solved(dir)
	var files []file
	for _, entry := range entries {
		if !entry.Type().IsRegular() || !wanted(entry.Name()) {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			r.unseen(filepath.Join(dir, entry.Name()), err)
			continue
		}
		path := filepath.Join(dir, entry.Name())
		files = append(files, file{at: path, path: path, info: info})
	}
	return files
}

// isRotated reports whether name is what log rotation makes of the file at path:
// app.log.1, app.log-20260102 or app-20260102.log for app.log.
func isRotated(path, name string) bool {
	base, name := filepath.Base(path), filepath.Base(name)
	if rest, ok := strings.CutPrefix(name, base); ok {
		return rotatedSuffix.MatchString(rest)
	}
	ext := filepath.Ext(base)
	rest, ok := strings.CutPrefix(name, strings.TrimSuffix(base, ext))
	if !ok {
		return false
	}
	rest, ok = strings.CutSuffix(rest, ext)
	return ok && rotatedDate.MatchString(rest)
}

// forEachRotatedBaseName calls fn for each distinct base filename b such that
// isRotated(b, name) is true.
func forEachRotatedBaseName(name string, fn func(base string)) {
	var emitted []string
	emit := func(cand string) {
		if slices.Contains(emitted, cand) {
			return
		}
		emitted = append(emitted, cand)
		fn(cand)
	}
	if loc := rotatedSuffixEnd.FindStringIndex(name); len(loc) > 0 {
		for i := max(1, loc[0]); i < len(name); i++ {
			if name[i] != '.' && name[i] != '_' && name[i] != '-' {
				continue
			}
			if rotatedSuffix.MatchString(name[i:]) {
				emit(name[:i])
			}
		}
	}
	if ext := filepath.Ext(name); ext != "" {
		stem := strings.TrimSuffix(name, ext)
		if loc := rotatedDateEnd.FindStringIndex(stem); len(loc) > 0 {
			for i := max(1, loc[0]); i < len(stem); i++ {
				if stem[i] != '.' && stem[i] != '_' && stem[i] != '-' {
					continue
				}
				if rotatedDate.MatchString(stem[i:]) {
					cand := stem[:i] + ext
					if isRotated(cand, name) {
						emit(cand)
					}
				}
			}
		}
	}
}

// wildcardCutoff returns a source-level cutoff at least baseTime and strictly
// after any currently present wildcard archive whose mtime is near baseTime, plus
// per-path notes for any existing archives dated more than 1s in the future.
func (r *reader) wildcardCutoff(baseTime time.Time) (time.Time, []position.Position) {
	cutoff := baseTime
	maxClockSkew := baseTime.Add(time.Second)
	future := make(map[string]time.Time)
	byDir := make(map[string][]string)
	var dirs []string
	for _, pattern := range r.mt.patterns {
		if !hasMeta(pattern) {
			continue
		}
		for _, dir := range r.glob(filepath.Dir(pattern)) {
			if _, ok := byDir[dir]; !ok {
				dirs = append(dirs, dir)
			}
			byDir[dir] = append(byDir[dir], pattern)
		}
	}
	for _, dir := range dirs {
		patterns := byDir[dir]
		for _, found := range r.listFiles(dir, func(name string) bool { return !compressedName.MatchString(name) }) {
			modTime := found.info.ModTime()
			forEachRotatedBaseName(filepath.Base(found.at), func(baseName string) {
				if !matchesAnyName(patterns, baseName) {
					return
				}
				base := filepath.Join(dir, baseName)
				if modTime.After(maxClockSkew) {
					if modTime.After(future[base]) {
						future[base] = modTime
					}
					return
				}
				if !modTime.Before(cutoff) {
					cutoff = modTime.Add(time.Nanosecond)
				}
			})
		}
	}
	if len(future) == 0 {
		return cutoff, nil
	}
	notes := make([]position.Position, 0, len(future))
	for base, modTime := range future {
		notes = append(notes, position.Position{Path: base, Seen: modTime.Add(time.Nanosecond)})
	}
	return cutoff, notes
}
