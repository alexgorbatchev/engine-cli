package tags

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/alexgorbatchev/engine-cli/internal/colors"
	"github.com/alexgorbatchev/engine-cli/internal/db"
)

func TestSingleChoiceConflictReportsTrackCount(t *testing.T) {
	ctx := t.Context()
	library, engine := tagLibrary(t)
	catID, values, rev := scale(t, library, "Energy", "Low", "High")
	assigned, err := Assign(ctx, engine, library, AssignmentEdit{Track: "1", Values: values, Revision: rev})
	if err != nil {
		t.Fatal(err)
	}
	assigned, err = Assign(ctx, engine, library, AssignmentEdit{Track: "2", Values: values, Revision: assigned.Revision})
	if err != nil {
		t.Fatal(err)
	}
	listed, err := List(ctx, library)
	if err != nil {
		t.Fatal(err)
	}
	if len(listed.Categories) != 1 || listed.Categories[0].ConflictTracks != 2 {
		t.Fatalf("conflict_tracks = %+v, want 2", listed.Categories)
	}
	err = CheckMode(ctx, library, ModeOptions{ID: catID, Mode: ModeSingle, Revision: assigned.Revision})
	requireCode(t, err, "tag_mode_conflict")
	if !strings.Contains(err.Error(), "2 tracks") {
		t.Fatalf("error = %q, want 2 tracks", err.Error())
	}
}

func TestTagPlaylistLifecycleAndQueries(t *testing.T) {
	ctx := t.Context()
	library, engine := tagLibrary(t)
	_, vibeValues, rev := scale(t, library, "Vibe", "Dark", "Hypnotic")
	dark, hypnotic := vibeValues[0], vibeValues[1]
	_, energyValues, rev := scaleAt(t, library, rev, "Energy", "Low", "High")
	high := energyValues[1]

	// Assign tags: track 1 has Dark + High, track 2 has Dark + Hypnotic.
	a, err := Assign(ctx, engine, library, AssignmentEdit{Track: "1", Values: []string{dark, high}, Revision: rev})
	if err != nil {
		t.Fatal(err)
	}
	a, err = Assign(ctx, engine, library, AssignmentEdit{Track: "2", Values: []string{dark, hypnotic}, Revision: a.Revision})
	if err != nil {
		t.Fatal(err)
	}
	// Assign color Red to track 1, custom color #123456 to track 2, rating 5★ to track 1.
	cs, err := colors.Read(ctx, library)
	if err != nil {
		t.Fatal(err)
	}
	c1, err := colors.Assign(ctx, engine, library, colors.Edit{Track: "1", Color: "#FF0000", Revision: cs.Revision()})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := colors.Assign(ctx, engine, library, colors.Edit{Track: "2", Color: "#123456", Revision: c1.Revision}); err != nil {
		t.Fatal(err)
	}
	if _, err := engine.ExecContext(ctx, "UPDATE Track SET rating = 100 WHERE id = 1"); err != nil {
		t.Fatal(err)
	}

	// Dry run previews final name and matched count without creating anything.
	q := TagPlaylistQuery{TagsAll: []string{dark, high}}
	preview, err := CreatePlaylist(ctx, engine, library, CreateTagPlaylistOptions{
		Name:     "Dark High",
		Query:    q,
		Revision: a.Revision,
		DryRun:   true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if preview.Applied || preview.Name != "Dark High" || preview.UniqueName || preview.MatchedTracks != 1 || preview.PlaylistID != 0 {
		t.Fatalf("preview = %+v", preview)
	}
	managed, err := ManagedPlaylistIDs(ctx, library)
	if err != nil || len(managed) != 0 {
		t.Fatalf("dry run created managed playlist: %+v %v", managed, err)
	}

	// Apply creates Tags folder + ordinary Engine playlist + TagPlaylist row.
	created, err := CreatePlaylist(ctx, engine, library, CreateTagPlaylistOptions{
		Name:     "Dark High",
		Query:    q,
		Revision: a.Revision,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !created.Applied || created.ID == "" || created.PlaylistID <= 0 || created.FolderID <= 0 || created.MatchedTracks != 1 {
		t.Fatalf("created = %+v", created)
	}
	tracks, err := db.GetPlaylistTracks(ctx, engine, created.PlaylistID)
	if err != nil || len(tracks) != 1 || tracks[0].ID != 1 {
		t.Fatalf("playlist tracks = %+v, %v", tracks, err)
	}

	// Duplicate name resolves to "Dark High (2)".
	dupPreview, err := CreatePlaylist(ctx, engine, library, CreateTagPlaylistOptions{
		Name:   "Dark High",
		Query:  TagPlaylistQuery{TagsAny: []string{dark}},
		DryRun: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if dupPreview.Name != "Dark High (2)" || !dupPreview.UniqueName || dupPreview.MatchedTracks != 2 {
		t.Fatalf("dupPreview = %+v", dupPreview)
	}

	// ValidateDatabase accepts v3 database with TagPlaylist rows.
	if err := ValidateDatabase(ctx, filepath.Join(library, ".engine-cli", "tags.db")); err != nil {
		t.Fatalf("ValidateDatabase = %v", err)
	}

	// Tagging track 2 with High and untagging track 1 updates playlist on reconcile.
	a, err = Assign(ctx, engine, library, AssignmentEdit{Track: "2", Values: []string{dark, high}, Revision: a.Revision})
	if err != nil {
		t.Fatal(err)
	}
	a, err = Assign(ctx, engine, library, AssignmentEdit{Track: "1", Values: []string{dark}, Revision: a.Revision})
	if err != nil {
		t.Fatal(err)
	}
	reconciled, err := ReconcilePlaylists(ctx, engine, library, created.ID)
	if err != nil {
		t.Fatal(err)
	}
	if reconciled.Updated != 1 || len(reconciled.Playlists) != 1 || reconciled.Playlists[0].Added != 1 || reconciled.Playlists[0].Removed != 1 || reconciled.Playlists[0].TrackCount != 1 {
		t.Fatalf("reconciled = %+v", reconciled)
	}
	tracks, err = db.GetPlaylistTracks(ctx, engine, created.PlaylistID)
	if err != nil || len(tracks) != 1 || tracks[0].ID != 2 {
		t.Fatalf("tracks after reconcile = %+v, %v", tracks, err)
	}

	// Verify list, color/rating/untagged/none/missing queries.
	listed, err := ListPlaylists(ctx, engine, library)
	if err != nil || len(listed.Playlists) != 1 || listed.Playlists[0].TrackCount != 1 {
		t.Fatalf("listed = %+v %v", listed, err)
	}
	minStars, maxStars := 4, 5
	state, _ := Read(ctx, library)
	colorState, _ := colors.Read(ctx, library)
	cases := []struct {
		name string
		q    TagPlaylistQuery
		want []int64
	}{
		{"color red", TagPlaylistQuery{Colors: []string{"#FF0000"}}, []int64{1}},
		{"color other", TagPlaylistQuery{Colors: []string{"other"}}, []int64{2}},
		{"rating 4-5", TagPlaylistQuery{RatingMin: &minStars, RatingMax: &maxStars}, []int64{1}},
		{"tags none", TagPlaylistQuery{TagsNone: []string{high}}, []int64{1}},
		{"missing rating", TagPlaylistQuery{Missing: []string{"rating"}}, []int64{2}},
	}
	for _, tc := range cases {
		clean, err := ValidateQuery(tc.q, state, true)
		if err != nil {
			t.Fatalf("%s validate: %v", tc.name, err)
		}
		got, err := EvaluateQuery(ctx, engine, state, colorState, clean)
		if err != nil {
			t.Fatalf("%s evaluate: %v", tc.name, err)
		}
		if !slices.Equal(got, tc.want) {
			t.Fatalf("%s = %v, want %v", tc.name, got, tc.want)
		}
	}

	// Delete removes both definition and Engine playlist.
	if err := CheckDeletePlaylist(ctx, library, DeleteTagPlaylistOptions{ID: created.ID}); err != nil {
		t.Fatal(err)
	}
	deleted, err := DeletePlaylist(ctx, engine, library, DeleteTagPlaylistOptions{ID: created.ID})
	if err != nil || deleted.PlaylistID != created.PlaylistID {
		t.Fatalf("deleted = %+v %v", deleted, err)
	}
	managed, err = ManagedPlaylistIDs(ctx, library)
	if err != nil || len(managed) != 0 {
		t.Fatalf("managed after delete = %+v %v", managed, err)
	}
}

func TestTagPlaylistValidationErrors(t *testing.T) {
	ctx := t.Context()
	library, engine := tagLibrary(t)
	requireCode(t, CheckCreatePlaylist(ctx, library, CreateTagPlaylistOptions{Name: "", Query: TagPlaylistQuery{Untagged: true}}), "tag_name_invalid")
	requireCode(t, CheckCreatePlaylist(ctx, library, CreateTagPlaylistOptions{Name: "Empty"}), "tag_playlist_query_empty")
	requireCode(t, CheckCreatePlaylist(ctx, library, CreateTagPlaylistOptions{Name: "Bad tag", Query: TagPlaylistQuery{TagsAny: []string{"missing"}}}), "tag_not_found")
	requireCode(t, CheckCreatePlaylist(ctx, library, CreateTagPlaylistOptions{Name: "Bad color", Query: TagPlaylistQuery{Colors: []string{"not-a-color"}}}), "tag_playlist_query_invalid")
	six, neg := 6, -1
	requireCode(t, CheckCreatePlaylist(ctx, library, CreateTagPlaylistOptions{Name: "Bad min", Query: TagPlaylistQuery{RatingMin: &neg}}), "tag_playlist_query_invalid")
	requireCode(t, CheckCreatePlaylist(ctx, library, CreateTagPlaylistOptions{Name: "Bad max", Query: TagPlaylistQuery{RatingMax: &six}}), "tag_playlist_query_invalid")
	four, two := 4, 2
	requireCode(t, CheckCreatePlaylist(ctx, library, CreateTagPlaylistOptions{Name: "Inverted", Query: TagPlaylistQuery{RatingMin: &four, RatingMax: &two}}), "tag_playlist_query_invalid")
	requireCode(t, CheckCreatePlaylist(ctx, library, CreateTagPlaylistOptions{Name: "Bad missing", Query: TagPlaylistQuery{Missing: []string{"bpm"}}}), "tag_playlist_query_invalid")
	requireCode(t, CheckDeletePlaylist(ctx, library, DeleteTagPlaylistOptions{ID: "missing"}), "tag_playlist_not_found")
	_, err := DeletePlaylist(ctx, engine, library, DeleteTagPlaylistOptions{ID: "missing"})
	requireCode(t, err, "tag_playlist_not_found")
	_, err = ReconcilePlaylists(ctx, engine, library, "missing")
	requireCode(t, err, "tag_playlist_not_found")
	// Reconciling with no definitions is a clean no-op.
	empty, err := ReconcilePlaylists(ctx, engine, library, "")
	if err != nil || len(empty.Playlists) != 0 || empty.Updated != 0 {
		t.Fatalf("empty reconcile = %+v %v", empty, err)
	}
	if err := PruneDeletedPlaylists(ctx, engine, library); err != nil {
		t.Fatalf("empty prune = %v", err)
	}
}

func TestTagPlaylistKeepPruneMissingAndMatches(t *testing.T) {
	ctx := t.Context()
	library, engine := tagLibrary(t)
	_, values, rev := scale(t, library, "Vibe", "Dark")
	dark := values[0]

	// Stale revision is refused on create.
	requireCode(t, CheckCreatePlaylist(ctx, library, CreateTagPlaylistOptions{
		Name: "Stale", Query: TagPlaylistQuery{Untagged: true}, Revision: "stale",
	}), "tag_revision_stale")
	_, err := CreatePlaylist(ctx, engine, library, CreateTagPlaylistOptions{
		Name: "Stale", Query: TagPlaylistQuery{Untagged: true}, Revision: "stale",
	})
	requireCode(t, err, "tag_revision_stale")

	// Create untagged playlist (matches both tracks), then duplicate name creates "(2)".
	p1, err := CreatePlaylist(ctx, engine, library, CreateTagPlaylistOptions{
		Name:  "Inbox",
		Query: TagPlaylistQuery{Untagged: true, Colors: []string{"none"}, Missing: []string{"color", "tags"}},
	})
	if err != nil || p1.MatchedTracks != 2 {
		t.Fatalf("p1 = %+v %v", p1, err)
	}
	p2, err := CreatePlaylist(ctx, engine, library, CreateTagPlaylistOptions{
		Name:  "Inbox",
		Query: TagPlaylistQuery{TagsAny: []string{dark}, Untagged: true},
	})
	if err != nil || p2.Name != "Inbox (2)" || !p2.UniqueName {
		t.Fatalf("p2 = %+v %v", p2, err)
	}
	// Tag track 1 and check ReconcilePlaylists across all definitions.
	if _, err := Assign(ctx, engine, library, AssignmentEdit{Track: "1", Values: []string{dark}, Revision: rev}); err != nil {
		t.Fatal(err)
	}
	rec, err := ReconcilePlaylists(ctx, engine, library, "")
	if err != nil || rec.Updated != 1 {
		t.Fatalf("reconcile all = %+v %v", rec, err)
	}

	// KeepPlaylist preserves Engine playlist while removing definition.
	if _, err := DeletePlaylist(ctx, engine, library, DeleteTagPlaylistOptions{ID: p2.ID, KeepPlaylist: true}); err != nil {
		t.Fatal(err)
	}
	if tracks, err := db.GetPlaylistTracks(ctx, engine, p2.PlaylistID); err != nil || len(tracks) != 2 {
		t.Fatalf("kept playlist tracks = %+v %v", tracks, err)
	}

	// Delete Engine playlist externally; Reconcile marks Missing (or errors on specific ID), and Prune cleans it up.
	if err := db.DeletePlaylist(ctx, engine, p1.PlaylistID, false); err != nil {
		t.Fatal(err)
	}
	_, err = ReconcilePlaylists(ctx, engine, library, p1.ID)
	requireCode(t, err, "tag_playlist_not_found")
	recMissing, err := ReconcilePlaylists(ctx, engine, library, "")
	if err != nil || len(recMissing.Playlists) != 1 || !recMissing.Playlists[0].Missing {
		t.Fatalf("reconcile missing = %+v %v", recMissing, err)
	}
	if err := PruneDeletedPlaylists(ctx, engine, library); err != nil {
		t.Fatal(err)
	}
	managed, err := ManagedPlaylistIDs(ctx, library)
	if err != nil || len(managed) != 0 {
		t.Fatalf("managed after prune = %+v %v", managed, err)
	}
}
