//go:build !windows

package storage

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"syscall"

	"golang.org/x/sys/unix"
)

type fileIdent struct {
	Dev  uint64
	Ino  uint64
	Size int64
	UID  int
	GID  int
	Mode os.FileMode
}

type fileLock struct {
	f *os.File
}

func (l *fileLock) Close() error {
	if l == nil || l.f == nil {
		return nil
	}
	_ = unix.Flock(int(l.f.Fd()), unix.LOCK_UN)
	err := l.f.Close()
	l.f = nil
	return err
}

func dbLockPath(absDBPath string) string {
	return absDBPath + ".dblock"
}

func opStateMarkerPath(absDBPath string) string {
	return absDBPath + ".dbop.json"
}

func conversionSupportedOS() error {
	return nil
}

// acquireDBLock acquires a non-blocking shared or exclusive flock on lockPath.
// When create is false and lockPath does not exist, returns (nil, nil).
// When create is true and running as root with matchUID/matchGID >= 0, adjusts ownership.
func acquireDBLock(lockPath string, exclusive bool, create bool, matchUID, matchGID int) (*fileLock, error) {
	if info, err := os.Lstat(lockPath); err == nil {
		if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
			return nil, fmt.Errorf("%w: lock file %s is not a regular file", ErrDatabaseUnrecognized, lockPath)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("stat lock file %s: %w", lockPath, err)
	}

	flags := os.O_RDONLY | syscall.O_NOFOLLOW
	if create {
		flags = os.O_RDWR | os.O_CREATE | syscall.O_NOFOLLOW
	}
	f, err := os.OpenFile(lockPath, flags, 0o600)
	if err != nil {
		if !create && errors.Is(err, os.ErrNotExist) {
			return nil, nil //nolint:nilnil // absent lock file during non-creating probe
		}
		return nil, fmt.Errorf("open lock file %s: %w", lockPath, err)
	}

	if create && os.Geteuid() == 0 && matchUID >= 0 && matchGID >= 0 {
		if st, serr := f.Stat(); serr == nil {
			if raw, ok := st.Sys().(*syscall.Stat_t); ok {
				if int(raw.Uid) != matchUID || int(raw.Gid) != matchGID {
					if cerr := f.Chown(matchUID, matchGID); cerr != nil {
						_ = f.Close()
						return nil, fmt.Errorf("set owner %d:%d on lock file %s: %w", matchUID, matchGID, lockPath, cerr)
					}
				}
			}
		}
	}

	how := unix.LOCK_SH | unix.LOCK_NB
	if exclusive {
		how = unix.LOCK_EX | unix.LOCK_NB
	}
	if err := unix.Flock(int(f.Fd()), how); err != nil {
		_ = f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) || errors.Is(err, syscall.EAGAIN) {
			if exclusive {
				return nil, fmt.Errorf("%w: database %s is currently locked by another process (stop blazelog-server and any CLI commands before running offline operations)", ErrDatabaseOperationInProgress, stringsTrimSuffix(lockPath, ".dblock"))
			}
			return nil, fmt.Errorf("%w: database %s is exclusively locked by an offline maintenance operation", ErrDatabaseOperationInProgress, stringsTrimSuffix(lockPath, ".dblock"))
		}
		return nil, fmt.Errorf("lock %s: %w", lockPath, err)
	}
	return &fileLock{f: f}, nil
}

func stringsTrimSuffix(s, suffix string) string {
	if len(s) >= len(suffix) && s[len(s)-len(suffix):] == suffix {
		return s[:len(s)-len(suffix)]
	}
	return s
}

func fileIdentity(path string) (fileIdent, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return fileIdent{}, err
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return fileIdent{}, fmt.Errorf("stat %s: unsupported stat structure", path)
	}
	return fileIdent{
		Dev:  uint64(st.Dev), //nolint:unconvert // st.Dev is int32 on darwin and uint64 on linux.
		Ino:  st.Ino,
		Size: info.Size(),
		UID:  int(st.Uid),
		GID:  int(st.Gid),
		Mode: info.Mode().Perm(),
	}, nil
}

func syncFilePath(path string) error {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return fmt.Errorf("open %s for sync: %w", path, err)
	}
	err = syncFileHandle(f)
	cerr := f.Close()
	if err != nil {
		return fmt.Errorf("sync %s: %w", path, err)
	}
	return cerr
}

func syncDir(dirPath string) error {
	d, err := os.Open(dirPath)
	if err != nil {
		return fmt.Errorf("open directory %s for sync: %w", dirPath, err)
	}
	err = syncFileHandle(d)
	cerr := d.Close()
	if err != nil {
		return fmt.Errorf("fsync directory %s: %w", dirPath, err)
	}
	return cerr
}

// checkLocalFilesystem rejects single-file bind mounts and known network filesystems.
func checkLocalFilesystem(absDBPath string) error {
	dbID, err := fileIdentity(absDBPath)
	if err != nil {
		return fmt.Errorf("stat database %s: %w", absDBPath, err)
	}
	dirPath := filepath.Dir(absDBPath)
	dirID, err := fileIdentity(dirPath)
	if err != nil {
		return fmt.Errorf("stat database directory %s: %w", dirPath, err)
	}
	if dbID.Dev != dirID.Dev {
		return fmt.Errorf("database %s is mounted separately from its parent directory %s (single-file mount); atomic rename requires database and parent directory on the same local filesystem", absDBPath, dirPath)
	}
	return checkLocalFilesystemType(dirPath)
}

type fsSpaceInfo struct {
	AvailBytes uint64
	FSKey      string
}

func availableSpace(dir string) (fsSpaceInfo, error) {
	probeDir := existingAncestorDir(dir)
	var st unix.Statfs_t
	if err := unix.Statfs(probeDir, &st); err != nil {
		return fsSpaceInfo{}, fmt.Errorf("statfs %s: %w", probeDir, err)
	}
	bsize := uint64(st.Bsize)
	avail := st.Bavail * bsize
	key := fmt.Sprintf("%d:%d", st.Fsid.Val[0], st.Fsid.Val[1])
	return fsSpaceInfo{AvailBytes: avail, FSKey: key}, nil
}

func existingAncestorDir(p string) string {
	cur := filepath.Clean(p)
	for {
		if info, err := os.Stat(cur); err == nil && info.IsDir() {
			return cur
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return cur
		}
		cur = parent
	}
}

// checkSQLiteProcessLocks probes POSIX fcntl advisory locks on the main database and -shm
// plus Linux /proc/*/fd open file descriptors to catch active SQLite processes not using .dblock.
func checkSQLiteProcessLocks(absDBPath string) error {
	for _, target := range []string{absDBPath, absDBPath + "-shm"} {
		if err := probeFcntlLock(target); err != nil {
			return err
		}
	}
	return checkProcOpenFDs(absDBPath)
}

func probeFcntlLock(path string) error {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("open %s to check process locks: %w", path, err)
	}
	defer f.Close()

	lk := unix.Flock_t{
		Type:   unix.F_WRLCK,
		Whence: io.SeekStart,
		Start:  0,
		Len:    0,
	}
	if err := unix.FcntlFlock(f.Fd(), unix.F_GETLK, &lk); err != nil {
		return fmt.Errorf("check fcntl locks on %s: %w", path, err)
	}
	if lk.Type != unix.F_UNLCK {
		return fmt.Errorf("%w: active SQLite file lock held by pid %d on %s (stop blazelog-server and any SQLite clients before proceeding)", ErrDatabaseOperationInProgress, lk.Pid, path)
	}
	return nil
}

// ensureOwnerAndMode enforces mode and matches uid:gid of the original database file.
// Refuses before rename if ownership differs and cannot be changed (e.g. non-root user mismatch).
func ensureOwnerAndMode(path string, wantUID, wantGID int, mode os.FileMode) error {
	if err := os.Chmod(path, mode); err != nil {
		return fmt.Errorf("chmod %04o %s: %w", mode, path, err)
	}
	if wantUID < 0 || wantGID < 0 {
		return nil
	}
	cur, err := fileIdentity(path)
	if err != nil {
		return fmt.Errorf("stat %s after chmod: %w", path, err)
	}
	if cur.UID != wantUID || cur.GID != wantGID {
		if err := os.Chown(path, wantUID, wantGID); err != nil {
			return fmt.Errorf("cannot match database owner %d:%d on %s (currently %d:%d): %w (run as the database owner or root)", wantUID, wantGID, path, cur.UID, cur.GID, err)
		}
	}
	return nil
}
