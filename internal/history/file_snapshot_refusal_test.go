package history

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestAudioPreservationRefusesUnavailableObjectStorage(t *testing.T) {
	for _, name := range []string{"regular file blocks directory", "unwritable directory", "canceled copy", "directory blocks publication"} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			root := t.TempDir()
			audio := filepath.Join(root, "track.mp3")
			if err := os.WriteFile(audio, []byte("current track audio"), 0o600); err != nil {
				t.Fatal(err)
			}
			objects := filepath.Join(root, "objects")
			if err := os.Mkdir(objects, 0o700); err != nil {
				t.Fatal(err)
			}
			retained := filepath.Join(objects, hashText("previously retained audio"))
			if err := os.WriteFile(retained, []byte("previously retained audio"), 0o600); err != nil {
				t.Fatal(err)
			}
			published := filepath.Join(objects, hashText("current track audio"))
			target := objects
			var want error
			switch name {
			case "regular file blocks directory":
				target = filepath.Join(retained, "blocked")
			case "unwritable directory":
				smartlistRestrict(t, objects, 0o500)
				want = os.ErrPermission
			case "canceled copy":
				cancel()
				want = context.Canceled
			case "directory blocks publication":
				if err := os.Mkdir(published, 0o700); err != nil {
					t.Fatal(err)
				}
			}
			state, err := saveFile(ctx, audio, target)
			if state != (fileState{}) || err == nil || (want != nil && !errors.Is(err, want)) {
				t.Fatalf("unavailable object storage returned %+v, %v", state, err)
			}
			if name == "directory blocks publication" {
				if info, err := os.Stat(published); err != nil || !info.IsDir() {
					t.Fatalf("publication changed the existing directory: %v, %v", info, err)
				}
			} else if _, err := os.Stat(published); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("failed copy published an audio object: %v", err)
			}
			if matches, err := filepath.Glob(filepath.Join(objects, "pending-*")); err != nil || len(matches) != 0 {
				t.Fatalf("failed copy retained temporary objects: %v, %v", matches, err)
			}
			assertAudioBytes(t, retained, "previously retained audio")
			assertAudioBytes(t, audio, "current track audio")
		})
	}
}

func TestRestoreAudioCancellationRetainsLiveAndSavedBytes(t *testing.T) {
	root := t.TempDir()
	audio := filepath.Join(root, "track.mp3")
	objects := filepath.Join(root, "objects")
	if err := os.WriteFile(audio, []byte("original audio"), 0o600); err != nil {
		t.Fatal(err)
	}
	state, err := saveFile(t.Context(), audio, objects)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(audio, []byte("new audio"), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := restoreFile(ctx, audio, objects, state); !errors.Is(err, context.Canceled) {
		t.Fatalf("restore canceled during file copy: %v", err)
	}
	assertAudioBytes(t, audio, "new audio")
	assertAudioBytes(t, filepath.Join(objects, state.Hash), "original audio")
	if matches, err := filepath.Glob(filepath.Join(root, ".engine-undo-*")); err != nil || len(matches) != 0 {
		t.Fatalf("canceled restore retained temporary files: %v, %v", matches, err)
	}
	if err := restoreFile(t.Context(), audio, objects, state); err != nil {
		t.Fatal(err)
	}
	assertAudioBytes(t, audio, "original audio")
}
