package playlist

import (
	"database/sql"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/alexgorbatchev/engine-cli/internal/db"
	"github.com/alexgorbatchev/engine-cli/internal/progress"
)

func setupPlaylistTestDB(t *testing.T) *sql.DB {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "m.db")
	database, err := db.Open(dbPath)
	if err != nil {
		t.Fatalf("Open failed: %v", err)
	}
	t.Cleanup(func() { _ = database.Close() })
	if err := db.InitSchema(t.Context(), database); err != nil {
		t.Fatalf("InitSchema failed: %v", err)
	}
	for _, stmt := range []string{
		`INSERT INTO Track (id, title, artist, length, path, filename, originTrackId, originDatabaseUuid) VALUES (1, 'Voltage Orbit', 'Kalea Verne', 300, 'track1.wav', 'track1.wav', 1, 'db-1')`,
		`INSERT INTO Track (id, title, artist, length, path, filename, originTrackId, originDatabaseUuid) VALUES (2, 'Ritual Mirage', 'Nora Voss', 280, 'track2.wav', 'track2.wav', 2, 'db-1')`,
	} {
		if _, err := database.ExecContext(t.Context(), stmt); err != nil {
			t.Fatalf("seed track failed: %v", err)
		}
	}
	return database
}

func TestCreatePlaylistWithTracks(t *testing.T) {
	database := setupPlaylistTestDB(t)

	created, err := CreatePlaylistWithTracks(t.Context(), database, "Friday Peak", "", false, []string{"2", "1", "2"})
	if err != nil {
		t.Fatalf("CreatePlaylistWithTracks failed: %v", err)
	}
	if created.Title != "Friday Peak" || len(created.TrackIDs) != 2 || created.TrackIDs[0] != 2 || created.TrackIDs[1] != 1 {
		t.Fatalf("unexpected created playlist: %+v", created)
	}

	details, err := InspectPlaylist(t.Context(), database, strconv.FormatInt(created.ID, 10))
	if err != nil {
		t.Fatalf("InspectPlaylist failed: %v", err)
	}
	if len(details.Tracks) != 2 || details.Tracks[0].ID != 2 || details.Tracks[1].ID != 1 {
		t.Fatalf("tracks not stored in requested order: %+v", details.Tracks)
	}

	// Folder with tracks must be refused cleanly.
	if _, err := CreatePlaylistWithTracks(t.Context(), database, "Bad Folder", "", true, []string{"1"}); progress.ErrorCode(err) != "invalid_request" {
		t.Fatalf("expected invalid_request for folder with tracks, got %v", err)
	}

	// Missing track rolls back without creating playlist.
	if _, err := CreatePlaylistWithTracks(t.Context(), database, "Ghost List", "", false, []string{"1", "999"}); progress.ErrorCode(err) != "track_not_found" {
		t.Fatalf("expected track_not_found, got %v", err)
	}
	all, err := db.GetAllPlaylists(t.Context(), database)
	if err != nil {
		t.Fatal(err)
	}
	for _, pl := range all {
		if pl.Title == "Ghost List" {
			t.Fatalf("playlist created despite missing track: %+v", pl)
		}
	}
}

func TestBatchMembershipOutcomes(t *testing.T) {
	database := setupPlaylistTestDB(t)
	plA, err := CreatePlaylist(t.Context(), database, "Source", "", false)
	if err != nil {
		t.Fatal(err)
	}
	plB, err := CreatePlaylist(t.Context(), database, "Target", "", false)
	if err != nil {
		t.Fatal(err)
	}
	srcID := strconv.FormatInt(plA.ID, 10)
	dstID := strconv.FormatInt(plB.ID, 10)

	// Add track 1 to Source; then batch add [1, 2, 999] -> 1 added, 1 already_present, 1 failed.
	firstAdd, err := AddTracksToPlaylist(t.Context(), database, srcID, []string{"1"})
	if err != nil || firstAdd.Changed != 1 || firstAdd.AlreadyPresent != 0 || firstAdd.Failed != 0 {
		t.Fatalf("first add unexpected: %+v err=%v", firstAdd, err)
	}

	mixedAdd, err := AddTracksToPlaylist(t.Context(), database, srcID, []string{"1", "2", "999"})
	if err != nil {
		t.Fatalf("mixed add should succeed with partial failure, got err=%v", err)
	}
	if mixedAdd.Changed != 1 || mixedAdd.AlreadyPresent != 1 || mixedAdd.Failed != 1 || len(mixedAdd.Items) != 3 {
		t.Fatalf("unexpected mixed add counts: %+v", mixedAdd)
	}
	if mixedAdd.Items[0].Status != MembershipStatusAlreadyPresent || mixedAdd.Items[1].Status != MembershipStatusAdded || mixedAdd.Items[2].Status != MembershipStatusFailed || mixedAdd.Items[2].ErrorCode != "track_not_found" {
		t.Fatalf("unexpected mixed add items: %+v", mixedAdd.Items)
	}

	// Full no-op add returns changed=0, already_present=2.
	noopAdd, err := AddTracksToPlaylist(t.Context(), database, srcID, []string{"1", "2"})
	if err != nil || noopAdd.Changed != 0 || noopAdd.AlreadyPresent != 2 || noopAdd.Failed != 0 {
		t.Fatalf("unexpected noop add: %+v err=%v", noopAdd, err)
	}

	// All-failed add returns error.
	if _, err := AddTracksToPlaylist(t.Context(), database, srcID, []string{"999"}); progress.ErrorCode(err) != "track_not_found" {
		t.Fatalf("expected track_not_found for all-failed add, got %v", err)
	}

	// Pre-populate Target with track 1; move [1, 2, 999] from Source to Target.
	if _, err := AddTracksToPlaylist(t.Context(), database, dstID, []string{"1"}); err != nil {
		t.Fatal(err)
	}
	moved, err := MoveTracksBetweenPlaylists(t.Context(), database, srcID, dstID, []string{"1", "2", "999"})
	if err != nil {
		t.Fatalf("mixed move failed: %v", err)
	}
	if moved.Changed != 2 || moved.AlreadyPresent != 1 || moved.Failed != 1 {
		t.Fatalf("unexpected move counts: %+v", moved)
	}
	if !moved.Items[0].AlreadyPresent || moved.Items[1].AlreadyPresent || moved.Items[2].Status != MembershipStatusFailed {
		t.Fatalf("unexpected move items: %+v", moved.Items)
	}

	// Same-playlist move is a clean no-op.
	sameMove, err := MoveTracksBetweenPlaylists(t.Context(), database, dstID, dstID, []string{"1"})
	if err != nil || sameMove.Changed != 0 || sameMove.AlreadyPresent != 1 {
		t.Fatalf("unexpected same-playlist move: %+v err=%v", sameMove, err)
	}

	// Partial remove: track 1 is in Target, track 999 missing.
	rmRes, err := RemoveTracksFromPlaylist(t.Context(), database, dstID, []string{"1", "999"})
	if err != nil || rmRes.Changed != 1 || rmRes.Failed != 1 {
		t.Fatalf("unexpected partial remove: %+v err=%v", rmRes, err)
	}

	// Removing a track no longer in Target fails cleanly.
	if _, err := RemoveTracksFromPlaylist(t.Context(), database, dstID, []string{"1"}); progress.ErrorCode(err) != "track_not_in_playlist" {
		t.Fatalf("expected track_not_in_playlist, got %v", err)
	}
}

func TestGetTreeSubtreeTrackCountDeduplicates(t *testing.T) {
	database := setupPlaylistTestDB(t)
	folder, err := CreatePlaylist(t.Context(), database, "Crates", "", true)
	if err != nil {
		t.Fatal(err)
	}
	folderID := strconv.FormatInt(folder.ID, 10)
	childA, err := CreatePlaylist(t.Context(), database, "Peak Time", folderID, false)
	if err != nil {
		t.Fatal(err)
	}
	childB, err := CreatePlaylist(t.Context(), database, "Techno", folderID, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := AddTracksToPlaylist(t.Context(), database, strconv.FormatInt(childA.ID, 10), []string{"1", "2"}); err != nil {
		t.Fatal(err)
	}
	if _, err := AddTracksToPlaylist(t.Context(), database, strconv.FormatInt(childB.ID, 10), []string{"2"}); err != nil {
		t.Fatal(err)
	}

	tree, err := GetTree(t.Context(), database)
	if err != nil {
		t.Fatal(err)
	}
	var crates *TreeNode
	for i := range tree.Nodes {
		if tree.Nodes[i].ID == folder.ID {
			crates = &tree.Nodes[i]
		}
	}
	if crates == nil || crates.SubtreeTrackCount == nil || *crates.SubtreeTrackCount != 2 {
		t.Fatalf("expected deduplicated subtreeTrackCount=2 on Crates, got %+v", crates)
	}
	for _, child := range crates.Children {
		if child.SubtreeTrackCount != nil {
			t.Fatalf("leaf playlist %q should omit subtreeTrackCount: %+v", child.Title, child)
		}
	}
	_ = childA
	_ = childB
}
