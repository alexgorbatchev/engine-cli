package testtemp

import "os"

// DiskVariable names the scratch directory on ordinary storage that the coverage
// collector supplies when it keeps the suite's temporary files in memory.
const DiskVariable = "ENGINE_TEST_DISK_TMPDIR"

// UseDisk makes t.TempDir() use ordinary storage in the calling test. Tests need
// it when the memory-backed location itself changes the result. Call it before
// the first t.TempDir().
func UseDisk(t interface{ Setenv(key, value string) }) {
	if disk := os.Getenv(DiskVariable); disk != "" {
		t.Setenv("TMPDIR", disk)
		t.Setenv("GOTMPDIR", disk) // t.TempDir() prefers it.
	}
}
