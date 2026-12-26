package playlist

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/alexgorbatchev/engine-cli/internal/progress"
)

func TestPlaylistBatchFailuresPreserveMembership(t *testing.T) {
	database := setupPlaylistTestDB(t)
	ctx := t.Context()
	source, err := CreatePlaylistWithTracks(ctx, database, "Source", "", false, []string{"1"})
	if err != nil {
		t.Fatal(err)
	}
	target, err := CreatePlaylist(ctx, database, "Target", "", false)
	if err != nil {
		t.Fatal(err)
	}
	src, dst := strconv.FormatInt(source.ID, 10), strconv.FormatInt(target.ID, 10)
	if _, err := database.ExecContext(ctx, `CREATE TRIGGER reject_membership BEFORE INSERT ON PlaylistEntity BEGIN SELECT RAISE(ABORT, 'membership refused'); END`); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		run  func(context.Context, []string) (*MembershipResult, error)
	}{
		{"add", func(ctx context.Context, ids []string) (*MembershipResult, error) {
			return AddTracksToPlaylist(ctx, database, dst, ids)
		}},
		{"remove", func(ctx context.Context, ids []string) (*MembershipResult, error) {
			return RemoveTracksFromPlaylist(ctx, database, src, ids)
		}},
		{"move", func(ctx context.Context, ids []string) (*MembershipResult, error) {
			return MoveTracksBetweenPlaylists(ctx, database, src, dst, ids)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			id := "1"
			if tc.name == "remove" {
				id = "2" // Track exists, but is not in the source.
			}
			res, err := tc.run(t.Context(), []string{id, " "})
			if err == nil || res == nil || res.Changed != 0 || res.Failed != 2 || len(res.Items) != 2 {
				t.Fatalf("batch result = %+v, error = %v", res, err)
			}
			if res.Items[0].TrackID == 0 || res.Items[1].TrackID != 0 || res.Items[0].Error != err.Error() {
				t.Fatalf("expected the write failure first and a lookup failure second: %+v, %v", res.Items, err)
			}
			for _, item := range res.Items {
				if item.Status != MembershipStatusFailed || item.ErrorCode == "" || item.Error == "" {
					t.Fatalf("incomplete failure: %+v", item)
				}
			}
			res, err = tc.run(t.Context(), []string{" ", id})
			if err == nil || res == nil || len(res.Items) != 2 || res.Items[0].Error != err.Error() {
				t.Fatalf("first lookup failure was lost: %+v, %v", res, err)
			}
		})
	}
	for _, tc := range []struct {
		id    string
		count int
	}{{src, 1}, {dst, 0}} {
		details, err := InspectPlaylist(ctx, database, tc.id)
		if err != nil || len(details.Tracks) != tc.count {
			t.Fatalf("playlist %s changed: %+v, %v", tc.id, details, err)
		}
	}
}

func TestPlaylistAnalysisDistinguishesEmptyAndMissing(t *testing.T) {
	database := setupPlaylistTestDB(t)
	if _, err := database.ExecContext(t.Context(), `ALTER TABLE Track ADD COLUMN isBeatGridLocked INTEGER`); err != nil {
		t.Fatal(err)
	}
	empty, err := CreatePlaylist(t.Context(), database, "Empty", "", false)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := AnalysisStatus(t.Context(), database, empty.ID); err != nil || len(got) != 0 {
		t.Fatalf("empty playlist = %+v, %v", got, err)
	}
	for id, code := range map[int64]string{0: "invalid_parameters", empty.ID + 1: "not_found"} {
		if got, err := AnalysisStatus(t.Context(), database, id); got != nil || progress.ErrorCode(err) != code {
			t.Fatalf("analysis for %d = %+v, %v; want %s", id, got, err, code)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := AnalysisStatus(ctx, database, empty.ID); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled playlist read = %v", err)
	}
	if _, err := CollectionAnalysisStatus(ctx, database); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled collection read = %v", err)
	}
}

func TestPlaylistAnalysisRefusesCorruptSavedRows(t *testing.T) {
	for _, tc := range []struct {
		name, statement, detail string
	}{
		{"ambiguous origin", "UPDATE Track SET originTrackId = 1 WHERE id = 2", "membership origin resolves ambiguously"},
		{"cyclic links", "UPDATE PlaylistEntity SET nextEntityId=id", "membership"},
		{"invalid saved key", "UPDATE Track SET key='broken' WHERE id = 1", "scanning playlist analysis"},
		{"missing track schema", "DROP TABLE Track", "querying playlist"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := setupPlaylistTestDB(t)
			if _, err := d.ExecContext(t.Context(), "ALTER TABLE Track ADD COLUMN isBeatGridLocked INTEGER"); err != nil {
				t.Fatal(err)
			}
			playlist, err := CreatePlaylistWithTracks(t.Context(), d, "Saved", "", false, []string{"1"})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := d.ExecContext(t.Context(), tc.statement); err != nil {
				t.Fatal(err)
			}
			if got, err := AnalysisStatus(t.Context(), d, playlist.ID); got != nil || err == nil || !strings.Contains(err.Error(), tc.detail) {
				t.Fatalf("analysis = %+v, %v; want %q", got, err, tc.detail)
			}
			if tc.name == "invalid saved key" || tc.name == "missing track schema" {
				if got, err := CollectionAnalysisStatus(t.Context(), d); got != nil || err == nil {
					t.Fatalf("collection accepted damaged tracks: %+v, %v", got, err)
				}
			}
		})
	}
}

func TestPlaylistFolderExportRefusesMissingMediaAndChangedResume(t *testing.T) {
	d, root, _ := exportFixture(t)
	folder := t.TempDir()
	if err := os.Remove(filepath.Join(root, "first.flac")); err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	opts := ExportOptions{Folder: folder, Identifiers: []string{"1"}}
	plan, err := PreviewFolderExport(ctx, d, root, opts)
	if err != nil || plan.CanApply || plan.ExportedCount != 1 || plan.UnavailableCount != 1 {
		t.Fatalf("review = %+v, %v", plan, err)
	}
	opts.PlanToken = plan.PlanToken
	if result, err := ApplyFolderExport(ctx, d, root, opts); result != nil || progress.ErrorCode(err) != "playlist_export_unavailable" {
		t.Fatalf("apply = %+v, %v", result, err)
	}
	opts.ResumeNames = []string{"first.m3u8", "second.m3u8"}
	if result, err := ApplyFolderExport(ctx, d, root, opts); result != nil || progress.ErrorCode(err) != "playlist_export_resume_changed" {
		t.Fatalf("resume = %+v, %v", result, err)
	}
	if files, err := os.ReadDir(folder); err != nil || len(files) != 0 {
		t.Fatalf("refused export wrote files: %v, %v", files, err)
	}
}

func TestPlaylistImportDistinguishesLiteralPercentFromMalformedURI(t *testing.T) {
	if path, err := importURIPath("100% vinyl.flac"); err != nil || path != "100% vinyl.flac" {
		t.Fatalf("literal percent = %q, %v", path, err)
	}
	if path, err := importURIPath("file:///media/100% vinyl.flac"); path != "" || progress.ErrorCode(err) != "playlist_import_format" {
		t.Fatalf("malformed URI = %q, %v", path, err)
	}
}
