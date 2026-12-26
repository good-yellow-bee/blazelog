//go:build windows

package storage

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"golang.org/x/sys/windows"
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
	var ol windows.Overlapped
	_ = windows.UnlockFileEx(windows.Handle(l.f.Fd()), 0, 1, 0, &ol)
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
	return fmt.Errorf("%w: offline database conversion, key rotation, resume, abort, and rollback require POSIX atomic rename and directory fsync (run on the Linux server host or inside the BlazeLog Linux container; Windows CLI supports reading and writing encrypted databases via db init, db verify, user, project, agent, and ssh commands)", ErrDatabaseConversionUnsupportedOS)
}

func acquireDBLock(lockPath string, exclusive bool, create bool, _, _ int) (*fileLock, error) {
	if info, err := os.Lstat(lockPath); err == nil {
		if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
			return nil, fmt.Errorf("%w: lock file %s is not a regular file", ErrDatabaseUnrecognized, lockPath)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("stat lock file %s: %w", lockPath, err)
	}

	flags := os.O_RDONLY
	if create {
		flags = os.O_RDWR | os.O_CREATE
	}
	f, err := os.OpenFile(lockPath, flags, 0o600)
	if err != nil {
		if !create && errors.Is(err, os.ErrNotExist) {
			return nil, nil //nolint:nilnil // absent lock file during non-creating probe
		}
		return nil, fmt.Errorf("open lock file %s: %w", lockPath, err)
	}

	var lockFlags uint32 = windows.LOCKFILE_FAIL_IMMEDIATELY
	if exclusive {
		lockFlags |= windows.LOCKFILE_EXCLUSIVE_LOCK
	}
	var ol windows.Overlapped
	if err := windows.LockFileEx(windows.Handle(f.Fd()), lockFlags, 0, 1, 0, &ol); err != nil {
		_ = f.Close()
		return nil, fmt.Errorf("%w: database lock file %s is held by another process", ErrDatabaseOperationInProgress, lockPath)
	}
	return &fileLock{f: f}, nil
}

func fileIdentity(path string) (fileIdent, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return fileIdent{}, err
	}
	return fileIdent{
		Size: info.Size(),
		UID:  -1,
		GID:  -1,
		Mode: info.Mode().Perm(),
	}, nil
}

func syncFileHandle(f *os.File) error {
	return f.Sync()
}

func syncFilePath(_ string) error {
	return conversionSupportedOS()
}

func syncDir(_ string) error {
	return conversionSupportedOS()
}

func checkLocalFilesystem(_ string) error {
	return conversionSupportedOS()
}

func checkSQLiteProcessLocks(_ string) error {
	return conversionSupportedOS()
}

func ensureOwnerAndMode(_ string, _, _ int, _ os.FileMode) error {
	return conversionSupportedOS()
}

type fsSpaceInfo struct {
	AvailBytes uint64
	FSKey      string
}

func availableSpace(dir string) (fsSpaceInfo, error) {
	probeDir := existingAncestorDir(dir)
	p, err := windows.UTF16PtrFromString(probeDir)
	if err != nil {
		return fsSpaceInfo{}, err
	}
	var freeBytesAvailable, totalBytes, totalFreeBytes uint64
	if err := windows.GetDiskFreeSpaceEx(p, &freeBytesAvailable, &totalBytes, &totalFreeBytes); err != nil {
		return fsSpaceInfo{}, fmt.Errorf("GetDiskFreeSpaceEx %s: %w", probeDir, err)
	}
	return fsSpaceInfo{
		AvailBytes: freeBytesAvailable,
		FSKey:      filepath.VolumeName(probeDir),
	}, nil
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
