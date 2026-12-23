package main

import (
	"math"
	"os"
	"testing"
)

func TestMemoryScratchNeedsRoomInMemory(t *testing.T) {
	if got := memoryScratch("/proc", 0); got != "" {
		t.Errorf("used %q, which is not memory-backed storage", got)
	}
	if got := memoryScratch("/missing", 0); got != "" {
		t.Errorf("used missing directory %q", got)
	}
	if got := memoryScratch("/dev/shm", math.MaxUint64); got != "" {
		t.Errorf("used %q without enough room", got)
	}
	if info, err := os.Stat("/dev/shm"); err != nil || !info.IsDir() {
		t.Skip("no memory-backed directory here")
	}
	if got := memoryScratch("/dev/shm", 0); got != "/dev/shm" {
		t.Errorf("scratch = %q", got)
	}
}
