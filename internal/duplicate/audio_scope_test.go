package duplicate

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/alexgorbatchev/engine-cli/internal/db"
	"github.com/alexgorbatchev/engine-cli/internal/fingerprint"
	"github.com/alexgorbatchev/engine-cli/internal/progress"
)

func TestAudioGroupsPlaylistAndUnscannedScope(t *testing.T) {
	ctx := context.Background()
	database := library(t)
	seed(t, database)
	libDir := t.TempDir()

	for _, name := range []string{"one.mp3", "two.mp3", "three.mp3"} {
		if err := os.WriteFile(filepath.Join(libDir, name), []byte("audio-"+name), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := database.ExecContext(ctx, `
		INSERT INTO Playlist (id, title, parentListId, nextListId) VALUES (10, 'Club', 0, 0);
	`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.AddTrackToPlaylist(ctx, database, 10, 1); err != nil {
		t.Fatal(err)
	}

	// Invalid and missing playlist IDs
	if _, err := AudioGroups(ctx, database, libDir, AudioOptions{Playlist: "bad"}); err == nil {
		t.Fatal("expected error for non-numeric playlist identifier")
	}
	if _, err := AudioGroups(ctx, database, libDir, AudioOptions{Playlist: "99999"}); progress.ErrorCode(err) != "playlist_not_found" {
		t.Fatalf("expected playlist_not_found, got %v", err)
	}

	// Playlist scope narrows to track 1 only
	plRes, err := AudioGroups(ctx, database, libDir, AudioOptions{Playlist: "10"})
	if err != nil || len(plRes.Items) != 1 || plRes.Items[0].ID != 1 {
		t.Fatalf("unexpected playlist-scoped audio groups: %+v err=%v", plRes, err)
	}

	// Seed fingerprint cache for one.mp3 so UnscannedOnly filters out track 1
	h, err := fingerprint.FileHash(ctx, filepath.Join(libDir, "one.mp3"))
	if err != nil {
		t.Fatal(err)
	}
	idx := fingerprint.Index{
		h: {Profile: fingerprint.Profile, Duration: 180, Raw: []uint32{1, 2, 3}},
	}
	if err := fingerprint.Save(ctx, libDir, idx); err != nil {
		t.Fatal(err)
	}
	unscanned, err := AudioGroups(ctx, database, libDir, AudioOptions{UnscannedOnly: true})
	if err != nil || len(unscanned.Items) == 0 {
		t.Fatalf("expected unscanned tracks, got %+v err=%v", unscanned, err)
	}
	for _, item := range unscanned.Items {
		if item.ID == 1 {
			t.Fatalf("expected already-fingerprinted track 1 to be skipped, got %+v", unscanned.Items)
		}
	}
}
