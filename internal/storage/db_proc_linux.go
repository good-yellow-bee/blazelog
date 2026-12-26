//go:build linux

package storage

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"syscall"

	"golang.org/x/sys/unix"
)

const (
	fsMagicNFS  = 0x6969
	fsMagicSMB  = 0x517B
	fsMagicCIFS = 0xFF534D42
	fsMagicSMB2 = 0xFE534D42
	fsMagicNCP  = 0x564C
)

func checkLocalFilesystemType(dirPath string) error {
	var st unix.Statfs_t
	if err := unix.Statfs(dirPath, &st); err != nil {
		return fmt.Errorf("statfs %s: %w", dirPath, err)
	}
	switch uint64(st.Type) {
	case fsMagicNFS, fsMagicSMB, fsMagicCIFS, fsMagicSMB2, fsMagicNCP:
		return fmt.Errorf("database directory %s is on a network filesystem (type 0x%x); offline conversion requires a local filesystem with durable atomic rename", dirPath, uint64(st.Type))
	}
	return nil
}

// checkProcOpenFDs scans accessible /proc/*/fd entries in the current PID namespace
// for any other process holding open descriptors to absDBPath or its sidecar files.
func checkProcOpenFDs(absDBPath string) error {
	targets := make(map[[2]uint64]string)
	for _, p := range append([]string{absDBPath}, sidecarPaths(absDBPath)...) {
		id, err := fileIdentity(p)
		if err != nil {
			continue
		}
		targets[[2]uint64{id.Dev, id.Ino}] = p
	}
	if len(targets) == 0 {
		return nil
	}

	myPID := os.Getpid()
	procs, err := os.ReadDir("/proc")
	if err != nil {
		return nil
	}
	for _, pe := range procs {
		if !pe.IsDir() {
			continue
		}
		pid, err := strconv.Atoi(pe.Name())
		if err != nil || pid <= 0 || pid == myPID {
			continue
		}
		fdDir := filepath.Join("/proc", pe.Name(), "fd")
		fds, err := os.ReadDir(fdDir)
		if err != nil {
			continue
		}
		for _, fe := range fds {
			info, err := os.Stat(filepath.Join(fdDir, fe.Name()))
			if err != nil {
				continue
			}
			st, ok := info.Sys().(*syscall.Stat_t)
			if !ok {
				continue
			}
			if matched, found := targets[[2]uint64{uint64(st.Dev), uint64(st.Ino)}]; found {
				return fmt.Errorf("%w: process pid %d still has %s open (stop blazelog-server and any CLI tools before proceeding)", ErrDatabaseOperationInProgress, pid, matched)
			}
		}
	}
	return nil
}
