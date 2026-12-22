//go:build !windows

package position

import (
	"fmt"
	"os"
	"syscall"
)

// Inode returns the device and inode of an open file.
func Inode(f *os.File) (device, inode uint64, err error) {
	info, err := f.Stat()
	if err != nil {
		return 0, 0, err
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, 0, fmt.Errorf("no inode for %s", f.Name())
	}
	return uint64(st.Dev), st.Ino, nil //nolint:unconvert // Dev is int32 on macOS
}
