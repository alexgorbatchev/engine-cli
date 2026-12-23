package main

import "golang.org/x/sys/unix"

// memoryScratch returns directory when it is memory-backed and has room for the
// compiler and test scratch of a complete run. Fixtures sync their databases
// constantly, so a suite that waits minutes on a busy disk takes seconds there.
func memoryScratch(directory string, need uint64) string {
	var stat unix.Statfs_t
	if err := unix.Statfs(directory, &stat); err != nil || stat.Type != unix.TMPFS_MAGIC {
		return ""
	}
	if stat.Bavail*uint64(stat.Bsize) < need {
		return ""
	}
	return directory
}
