package verify

import (
	"bytes"
	"context"
	"image"
	"image/color"
	"image/jpeg"
	"os"
	"path/filepath"
	"testing"

	"github.com/alexgorbatchev/engine-cli/internal/db"
	"github.com/alexgorbatchev/engine-cli/internal/fingerprint"
)

func encodeJPEG(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			img.Set(x, y, color.RGBA{R: 120, G: 80, B: 200, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 85}); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestVerifyLibrary_EnrichedHealthAndNonEmptyFolders(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	libDir := filepath.Join(root, "Engine Library")
	if err := os.MkdirAll(filepath.Join(libDir, "Artwork"), 0o755); err != nil {
		t.Fatal(err)
	}
	database, err := db.Open(filepath.Join(libDir, "m.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	if err := db.InitSchema(ctx, database); err != nil {
		t.Fatal(err)
	}

	// External media file
	extFile := filepath.Join(root, "External", "PeakTrack.mp3")
	if err := os.MkdirAll(filepath.Dir(extFile), 0o755); err != nil {
		t.Fatal(err)
	}
	extBytes := []byte("external audio data 123456")
	if err := os.WriteFile(extFile, extBytes, 0o644); err != nil {
		t.Fatal(err)
	}

	// Non-square referenced cover + unused DB cover + unused disk cover
	nonSquare := encodeJPEG(t, 120, 60)
	refArtID, err := db.InsertOrUpdateAlbumArt(ctx, database, "aabbccdd", nonSquare)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.InsertOrUpdateAlbumArt(ctx, database, "11223344", encodeJPEG(t, 80, 80)); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(libDir, "Artwork", "orphan.jpg"), encodeJPEG(t, 40, 40), 0o644); err != nil {
		t.Fatal(err)
	}

	// Track 1: external, exists, fingerprinted, non-square art
	if _, err := database.ExecContext(ctx, `
		INSERT INTO Track (id, title, artist, path, filename, fileBytes, albumArtId, albumArtSourceHash)
		VALUES (1, 'Peak Track', 'DJ One', ?, 'PeakTrack.mp3', ?, ?, 'aabbccdd');
	`, extFile, len(extBytes), refArtID); err != nil {
		t.Fatal(err)
	}
	// Seed fingerprint index for Track 1
	hash, err := fingerprint.FileHash(ctx, extFile)
	if err != nil {
		t.Fatal(err)
	}
	if err := fingerprint.Save(ctx, libDir, fingerprint.Index{
		hash: {Profile: fingerprint.Profile, Duration: 120, Raw: []uint32{1, 2, 3}},
	}); err != nil {
		t.Fatal(err)
	}

	// Track 2: missing on disk
	if _, err := database.ExecContext(ctx, `
		INSERT INTO Track (id, title, artist, path, filename, fileBytes)
		VALUES (2, 'Ghost', 'DJ Two', '/old/Music/Techno/Ghost.mp3', 'Ghost.mp3', 999);
	`); err != nil {
		t.Fatal(err)
	}

	// Playlists: Folder (id=1) -> Child with track (id=2), Folder (id=1) -> Empty Leaf (id=3)
	if _, err := database.ExecContext(ctx, `INSERT INTO Playlist (id, title, parentListId) VALUES (1, 'Sets', 0);`); err != nil {
		t.Fatal(err)
	}
	if _, err := database.ExecContext(ctx, `INSERT INTO Playlist (id, title, parentListId) VALUES (2, 'Peak Time', 1);`); err != nil {
		t.Fatal(err)
	}
	if _, err := database.ExecContext(ctx, `INSERT INTO Playlist (id, title, parentListId) VALUES (3, 'Empty Leaf', 1);`); err != nil {
		t.Fatal(err)
	}
	if _, err := database.ExecContext(ctx, `INSERT INTO PlaylistEntity (listId, trackId, databaseUuid) VALUES (2, 1, 'fixture');`); err != nil {
		t.Fatal(err)
	}

	report, err := VerifyLibrary(ctx, database, libDir)
	if err != nil {
		t.Fatalf("VerifyLibrary: %v", err)
	}

	// Folder 'Sets' has children so MUST NOT be flagged as empty; only 'Empty Leaf' is empty.
	if report.EmptyPlaylistCount != 1 {
		t.Fatalf("EmptyPlaylistCount=%d, want 1 (issues=%+v)", report.EmptyPlaylistCount, report.Issues)
	}
	var emptyIssue, missingIssue *Issue
	for i := range report.Issues {
		switch report.Issues[i].Type {
		case IssueEmptyPlaylist:
			emptyIssue = &report.Issues[i]
		case IssueMissingOnDisk:
			missingIssue = &report.Issues[i]
		}
	}
	if emptyIssue == nil || emptyIssue.PlaylistTitle != "Empty Leaf" || emptyIssue.PlaylistParent != "Sets" {
		t.Fatalf("unexpected empty playlist issue: %+v", emptyIssue)
	}
	if missingIssue == nil || missingIssue.TrackTitle != "Ghost" || missingIssue.TrackArtist != "DJ Two" || missingIssue.FolderPrefix != "/old/Music/Techno" {
		t.Fatalf("unexpected missing issue: %+v", missingIssue)
	}
	if report.ExternalMediaCount != 1 || report.ExternalMediaBytes != int64(len(extBytes)) {
		t.Fatalf("external media=%d/%d, want 1/%d", report.ExternalMediaCount, report.ExternalMediaBytes, len(extBytes))
	}
	if report.UnusedArtworkCount != 2 || report.UnusedArtworkBytes == 0 {
		t.Fatalf("unused artwork=%d/%d, want 2/>0", report.UnusedArtworkCount, report.UnusedArtworkBytes)
	}
	if report.NonSquareArtCount != 1 {
		t.Fatalf("NonSquareArtCount=%d, want 1", report.NonSquareArtCount)
	}
	if report.FingerprintedCount != 1 {
		t.Fatalf("FingerprintedCount=%d, want 1", report.FingerprintedCount)
	}
}
