package main

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A refused option must leave the library as it was: no safety backup and no track.
func TestTrackAddChecksOptionsBeforeBackup(t *testing.T) {
	for _, tt := range []struct {
		name, says string
		args       []string
	}{
		{"range without analysis", "choose --analyze", []string{"--bpm-range", "68-135"}},
		{"unknown range", "BPM range", []string{"--analyze", "--bpm-range", "1-2"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			lib, source := analysisCLILibrary(t)
			out, err := executeCommand(append([]string{"--lib-dir", lib, "--no-backup=false", "track", "add", source}, tt.args...)...)
			if err == nil || !strings.Contains(err.Error(), tt.says) {
				t.Fatalf("out %s, error %v", out, err)
			}
			if _, err := os.Stat(filepath.Join(lib, ".engine-cli", "backups")); !errors.Is(err, fs.ErrNotExist) {
				t.Fatalf("a refused command backed up the library: %v", err)
			}
		})
	}
}
