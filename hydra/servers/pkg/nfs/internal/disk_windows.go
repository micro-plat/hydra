//go:build windows

package internal

import (
	"golang.org/x/sys/windows"
)

func diskSpace(path string) (total uint64, free uint64, err error) {
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return 0, 0, err
	}
	var freeCaller, totalBytes, freeBytes uint64
	if err = windows.GetDiskFreeSpaceEx(p, &freeCaller, &totalBytes, &freeBytes); err != nil {
		return 0, 0, err
	}
	return totalBytes, freeBytes, nil
}
