package sysmetrics

import "syscall"

// diskUsage returns the usage of the file system at path, or nil.
func diskUsage(path string) *usage {
	var fs syscall.Statfs_t
	if err := syscall.Statfs(path, &fs); err != nil || fs.Blocks == 0 {
		return nil
	}
	size := uint64(fs.Bsize)
	return &usage{total: fs.Blocks * size, used: (fs.Blocks - fs.Bfree) * size, free: fs.Bavail * size}
}
