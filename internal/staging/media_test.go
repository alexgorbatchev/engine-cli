package staging

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/alexgorbatchev/engine-cli/internal/fileidentity"
)

func TestProbeMediaAndApplyMedia(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "1079190_drift_lantern.mp3")
	if err := os.WriteFile(path, []byte("fake-mp3-content"), 0o600); err != nil {
		t.Fatal(err)
	}
	runner := func(_ context.Context, _ string, _ ...string) ([]byte, error) {
		return []byte(`{
			"format": {
				"duration": "351.4",
				"bit_rate": "320000",
				"tags": {"TITLE": "Drift Lantern", "Artist": "Fenwick Rao", "album": "Promos 2026", "genre": "House", "date": "2026-04-01"}
			},
			"streams": [
				{"codec_type": "audio", "codec_name": "mp3"},
				{"codec_type": "video", "disposition": {"attached_pic": 1}}
			]
		}`), nil
	}
	info := ProbeMedia(t.Context(), path, runner)
	if info.Title != "Drift Lantern" || info.Artist != "Fenwick Rao" || info.Album != "Promos 2026" ||
		info.Genre != "House" || info.Year != 2026 || info.Duration != 351.4 ||
		info.Format != "mp3" || info.Bitrate != 320 || info.FileSize != 16 || !info.HasArtwork {
		t.Fatalf("unexpected ProbeMedia result: %+v", info)
	}

	item := Item{Title: "1079190_drift_lantern.mp3"}
	item.ApplyMedia(info, true)
	if item.Title != "Drift Lantern" || item.Artist != "Fenwick Rao" || item.Duration != 351.4 || item.Bitrate != 320 || !item.HasArtwork {
		t.Fatalf("ApplyMedia failed: %+v", item)
	}

	// Graceful degradation when ffprobe fails.
	fallback := ProbeMedia(t.Context(), path, func(_ context.Context, _ string, _ ...string) ([]byte, error) {
		return nil, os.ErrNotExist
	})
	if fallback.Format != "mp3" || fallback.FileSize != 16 || fallback.Title != "" {
		t.Fatalf("unexpected fallback ProbeMedia result: %+v", fallback)
	}
}

func TestResetLocalCopyAndMatchesContentHash(t *testing.T) {
	lib := t.TempDir()
	store := New(lib)
	srcDir := t.TempDir()
	src := filepath.Join(srcDir, "track.mp3")
	if err := os.WriteFile(src, []byte("original-audio"), 0o600); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(src)
	if err != nil {
		t.Fatal(err)
	}
	info, err := f.Stat()
	if err != nil {
		f.Close()
		t.Fatal(err)
	}
	identity, err := fileidentity.IdentityFile(f)
	f.Close()
	if err != nil {
		t.Fatal(err)
	}
	id := "0123456789abcdef0123456789abcdef"
	copyRes, err := store.CopyLocal(t.Context(), id, LocalSource{
		Path:     src,
		Identity: identity,
		Size:     info.Size(),
		Modified: info.ModTime().UnixNano(),
	})
	if err != nil {
		t.Fatalf("CopyLocal failed: %v", err)
	}
	if !store.MatchesContentHash(t.Context(), id, copyRes.ContentHash) {
		t.Fatal("expected MatchesContentHash to return true")
	}
	resolved, err := store.Resolve(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(resolved, []byte("mutated-audio"), 0o600); err != nil {
		t.Fatal(err)
	}
	if store.MatchesContentHash(t.Context(), id, copyRes.ContentHash) {
		t.Fatal("expected MatchesContentHash to return false after mutation")
	}
	if err := store.ResetLocalCopy(t.Context(), id); err != nil {
		t.Fatal(err)
	}
	after, err := store.Inspect(t.Context(), id)
	if err != nil || after.Status != "pending" || after.ContentHash != "" {
		t.Fatalf("ResetLocalCopy did not reset item: %+v, %v", after, err)
	}
}
