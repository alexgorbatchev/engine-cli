package history

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestUndoRefusesMovedAudioThatIsNoLongerReadable(t *testing.T) {
	for _, damage := range []string{"removed", "replaced by a directory"} {
		t.Run(damage, func(t *testing.T) {
			ctx := t.Context()
			lib, _, audio := fixture(t)
			destination := filepath.Join(lib, "moved.mp3")
			entry, err := Run(ctx, lib, "track.move", ScopeCollection, nil, func(ctx context.Context) error {
				return MoveFile(ctx, audio, destination)
			})
			if err != nil {
				t.Fatal(err)
			}
			if err := os.Remove(destination); err != nil {
				t.Fatal(err)
			}
			want := "is missing"
			if damage == "replaced by a directory" {
				want = "no longer a regular file"
				if err := os.Mkdir(destination, 0o700); err != nil {
					t.Fatal(err)
				}
			}
			if review, err := ReviewUndo(ctx, lib, UndoRequest{IDs: []string{entry.ID}}); review != nil ||
				err == nil || !strings.Contains(err.Error(), want) {
				t.Fatalf("review with unusable move destination = %+v, %v", review, err)
			}
			if result, err := Undo(ctx, lib, entry.ID, UndoOptions{Force: true}); result != nil ||
				err == nil || !strings.Contains(err.Error(), want) {
				t.Fatalf("undo with unusable move destination = %+v, %v", result, err)
			}
			if _, err := os.Stat(audio); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("refused undo recreated original audio: %v", err)
			}
			if damage == "replaced by a directory" {
				if stat, err := os.Stat(destination); err != nil || !stat.IsDir() {
					t.Fatalf("refused undo changed destination directory: %v, %v", stat, err)
				}
			}
			assertHistoryEntry(t, lib, entry.ID, "complete")
		})
	}
}
