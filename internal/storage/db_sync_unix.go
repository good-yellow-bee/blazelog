//go:build !darwin && !windows

package storage

import "os"

func syncFileHandle(f *os.File) error {
	return f.Sync()
}
