package position

import (
	"errors"
	"os"
	"syscall"
)

// Inode returns the volume serial number and file index of an open file.
func Inode(f *os.File) (device, inode uint64, err error) {
	var info syscall.ByHandleFileInformation
	if err := syscall.GetFileInformationByHandle(syscall.Handle(f.Fd()), &info); err != nil {
		return 0, 0, err
	}
	return uint64(info.VolumeSerialNumber), uint64(info.FileIndexHigh)<<32 | uint64(info.FileIndexLow), nil
}

// InodeOf always fails: Windows tells the file index only for an open file.
func InodeOf(os.FileInfo) (device, inode uint64, err error) {
	return 0, 0, errors.ErrUnsupported
}
