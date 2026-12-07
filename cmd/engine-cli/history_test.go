package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alexgorbatchev/engine-cli/internal/history"
	"github.com/alexgorbatchev/engine-cli/internal/progress"
)

func TestHistoryCommands(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	t.Setenv("AGENT", "1")
	lib := createTestLibrary(t)
	out, err := executeCommand("-l", lib, "--no-backup", "playlist", "create", "Undo me")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "operation_id:") {
		t.Fatalf("missing operation ID: %s", out)
	}
	out, err = executeCommand("-l", lib, "library", "history")
	if err != nil || !strings.Contains(out, "playlist.create") {
		t.Fatalf("history=%s err=%v", out, err)
	}
	if out, err = executeCommand("-l", lib, "library", "undo", "--dry-run"); err != nil {
		t.Fatalf("preview=%s err=%v", out, err)
	}
	if out, err = executeCommand("-l", lib, "--no-backup", "library", "undo"); err != nil {
		t.Fatalf("undo=%s err=%v", out, err)
	}
	out, err = executeCommand("-l", lib, "playlist", "list")
	if err != nil || strings.Contains(out, "Undo me") {
		t.Fatalf("playlists=%s err=%v", out, err)
	}
}

func TestUndoOfLegacyTagWriteChecksKnownCollections(t *testing.T) {
	peer := createTestLibrary(t)
	lib, song, statePath := sharedRemovalLibrary(t, peer)
	storeSharedSong(t, peer, song, 101)
	record, err := history.Run(t.Context(), lib, "track.tags.update", history.ScopeFiles, []string{song}, func(context.Context) error {
		return os.WriteFile(song, []byte("audio with new tags"), 0o644)
	})
	if err != nil {
		t.Fatal(err)
	}
	args := []string{"-l", lib, "--no-backup", "library", "undo", record.ID, "--state-db", statePath, "--force"}
	for _, flags := range [][]string{{"--dry-run"}, nil} {
		out, err := executeCommand(append(args, flags...)...)
		if progress.ErrorCode(err) != history.UndoSharedAudioCode {
			t.Fatalf("undo %v error = %v, output = %s", flags, err, out)
		}
	}
	got, err := os.ReadFile(song)
	if err != nil || string(got) != "audio with new tags" {
		t.Fatalf("existing audio = %q, %v", got, err)
	}
	absent := filepath.Join(t.TempDir(), "uncreated.db")
	if _, err := executeCommand("-l", lib, "library", "undo", record.ID, "--state-db", absent, "--dry-run"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(absent); !os.IsNotExist(err) {
		t.Fatalf("review created a preferences database: %v", err)
	}
}
