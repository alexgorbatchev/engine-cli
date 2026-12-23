package testtemp

import (
	"path/filepath"
	"runtime"
	"testing"
)

func TestUseDisk(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("only the Linux collector supplies a disk directory")
	}
	memory, disk := t.TempDir(), t.TempDir()
	for _, sample := range []struct{ name, disk, want string }{
		{"without a disk directory", "", memory},
		{"with a disk directory", disk, disk},
	} {
		t.Run(sample.name, func(t *testing.T) {
			t.Setenv("TMPDIR", memory)
			t.Setenv("GOTMPDIR", memory)
			t.Setenv(DiskVariable, sample.disk)
			UseDisk(t)
			if got := t.TempDir(); filepath.Dir(filepath.Dir(got)) != sample.want {
				t.Fatalf("t.TempDir() = %q, want it in %q", got, sample.want)
			}
		})
	}
}
