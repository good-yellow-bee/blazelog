//go:build !linux && !windows

package storage

func checkLocalFilesystemType(_ string) error {
	return nil
}

func checkProcOpenFDs(_ string) error {
	return nil
}
