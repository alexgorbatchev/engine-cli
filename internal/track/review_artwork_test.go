package track

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/jpeg"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/alexgorbatchev/engine-cli/internal/acquire"
	"github.com/alexgorbatchev/engine-cli/internal/artwork"
	"github.com/alexgorbatchev/engine-cli/internal/history"
	"github.com/alexgorbatchev/engine-cli/internal/progress"
)

func TestTrackCoverReviewMixedTargets(t *testing.T) {
	ctx := t.Context()
	d, lib, _ := createTestDB(t)
	if _, err := d.Exec(`INSERT INTO Track(id,title,path,albumArtId) VALUES
		(1,'Collection','collection.mp3',4),(2,'Missing','missing.mp3',NULL)`); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"collection.mp3", "stage.mp3", "loose.mp3", "unreadable.mp3", "uninspected.mp3"} {
		if err := os.WriteFile(filepath.Join(lib, name), []byte(name), 0600); err != nil {
			t.Fatal(err)
		}
	}
	var upload bytes.Buffer
	if err := jpeg.Encode(&upload, image.NewRGBA(image.Rect(0, 0, 32, 24)), nil); err != nil {
		t.Fatal(err)
	}
	coverBytes := upload.Bytes()
	blocked := errors.New("collection is read-only")
	opts := FileCoverOptions{
		Library: lib,
		Runner: func(_ context.Context, tool string, args ...string) ([]byte, error) {
			switch {
			case tool == "ffmpeg":
				if strings.Contains(strings.Join(args, " "), "scale=min(") {
					return coverBytes, nil
				}
				return fileTagsJPEG(t, args), nil
			case tool == "tag-track" && slices.Contains(args, "inspect"):
				switch filepath.Base(args[len(args)-1]) {
				case "unreadable.mp3":
					return nil, errors.New("decoder refused input")
				case "uninspected.mp3":
					return []byte(`{"status":"success","results":[{"status":"success"}]}`), nil
				default:
					return []byte(`{"status":"success","results":[{"status":"success","inspection":{"title":"Embedded title","has_artwork":true,"artwork_width":32,"artwork_height":24}}]}`), nil
				}
			default:
				t.Fatalf("unexpected command %s %v", tool, args)
				return nil, nil
			}
		},
		ResolveCollectionPath: func(_ context.Context, path string) (string, error) {
			if filepath.Base(path) == "collection.mp3" {
				return "1", nil
			}
			return "", nil
		},
		ResolveStagedPath: func(_ context.Context, path string) (string, error) {
			if filepath.Base(path) == "stage.mp3" {
				return "stage", nil
			}
			if filepath.Base(path) == "loose.mp3" {
				return "second", nil
			}
			return "", nil
		},
		ResolveStagedID: func(_ context.Context, id string) (string, error) {
			if id == "stage" {
				return filepath.Join(lib, "stage.mp3"), nil
			}
			return "", errors.New("staging entry expired")
		},
		RequireCollectionEffect: func(context.Context) error { return blocked },
	}
	targets := []CoverTargetSelector{
		{Path: filepath.Join(lib, "collection.mp3")},
		{Identifier: "1"},
		{Identifier: "999"},
		{Identifier: "2"},
		{StagingID: "stage"},
		{Path: filepath.Join(lib, "stage.mp3")},
		{Path: filepath.Join(lib, "loose.mp3")},
		{StagingID: "expired"},
		{Path: filepath.Join(lib, "missing.mp3")},
		{Path: filepath.Join(lib, "unreadable.mp3")},
		{Path: filepath.Join(lib, "uninspected.mp3")},
	}
	plan, err := PreviewFileCoversForTargets(ctx, d, targets, coverBytes, artwork.Keep, opts)
	if err != nil {
		t.Fatal(err)
	}
	if !plan.CanApply || !plan.IncludesCollection || plan.Writable != 3 || plan.FileReplacements != 3 ||
		plan.LibraryReplacements != 1 || plan.ResultWidth != 32 || plan.ResultHeight != 24 {
		t.Fatalf("wrong cover review totals: writable=%d file=%d library=%d dimensions=%dx%d", plan.Writable, plan.FileReplacements, plan.LibraryReplacements, plan.ResultWidth, plan.ResultHeight)
	}
	for _, i := range []int{1, 2, 3, 5, 7, 8, 9, 10} {
		if plan.Tracks[i].Error == "" {
			t.Errorf("ineligible target %d was accepted: %+v", i, plan.Tracks[i])
		}
	}
	if plan.Tracks[0].Title != "Collection" || plan.Tracks[2].ErrorCode != "not_found" ||
		plan.Tracks[4].Title != "Embedded title" || plan.Tracks[4].FileCoverWidth != 32 ||
		plan.Tracks[6].StagingID != "second" {
		t.Fatalf("wrong cover review details: %+v", plan.Tracks)
	}

	assertFileCoverError(t, plan.Check(ctx, nil), "file_cover_plan_stale")
	result, err := plan.ApplyWithOptions(ctx, d, opts)
	assertFileCoverError(t, err, "batch_failed")
	if result.Status != "failed" || result.Failed != 3 || result.Succeeded != 0 {
		t.Fatalf("wrong all-failed result: %+v", result)
	}

	var writes []string
	var preparedPath string
	opts.TagStaged = func(_ context.Context, id, operation string, tag acquire.TagOptions) error {
		writes = append(writes, id)
		preparedPath = tag.Artwork
		got, err := os.ReadFile(tag.Artwork)
		if operation != "artwork" || !tag.PreparedArtwork || err != nil || !bytes.Equal(got, coverBytes) {
			t.Fatalf("staged write did not receive reviewed bytes: %s %+v %v", operation, tag, err)
		}
		if id == "second" {
			return &progress.Error{Code: history.RecoveryRequiredCode, Cause: errors.New("staging restore failed")}
		}
		return nil
	}
	result, err = plan.ApplyWithOptions(ctx, d, opts)
	assertFileCoverError(t, err, history.RecoveryRequiredCode)
	if result.Status != "partial" || result.Succeeded != 1 || result.Failed != 2 ||
		!slices.Equal(writes, []string{"stage", "second"}) || result.Files[0].Error != blocked.Error() {
		t.Fatalf("wrong partial result: %+v writes=%v", result, writes)
	}
	if _, err := os.Stat(preparedPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("temporary prepared cover still exists: %v", err)
	}

	cancelCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	stopCtx, stop := WithTagEditStop(cancelCtx, cancel)
	writes = nil
	opts.TagStaged = func(ctx context.Context, id, _ string, _ acquire.TagOptions) error {
		writes = append(writes, id)
		stop()
		return ctx.Err()
	}
	result, err = plan.ApplyWithOptions(stopCtx, d, opts)
	if !errors.Is(err, context.Canceled) || result.Status != "cancelled" ||
		result.Succeeded != 1 || !slices.Equal(writes, []string{"stage"}) {
		t.Fatalf("stop interrupted the active write or allowed another: %+v %v writes=%v", result, err, writes)
	}

	if _, err := d.Exec("UPDATE Track SET title='Changed' WHERE id=1"); err != nil {
		t.Fatal(err)
	}
	assertFileCoverError(t, plan.Check(ctx, d), "file_cover_plan_stale")
	if result, err := plan.ApplyWithOptions(ctx, d, opts); result != nil || progress.ErrorCode(err) != "file_cover_plan_stale" {
		t.Fatalf("stale review reached cover writes: %+v %v", result, err)
	}
}

func assertFileCoverError(t *testing.T, err error, code string) {
	t.Helper()
	if err == nil || progress.ErrorCode(err) != code {
		t.Fatalf("want %s, got %v", code, err)
	}
}

func TestTrackAlbumCoverReviewMatchesVerifiedAlbumArtist(t *testing.T) {
	ctx := t.Context()
	d, lib, _ := createTestDB(t)
	files := []string{"source.mp3", "match.mp3", "compilation.mp3", "conflict.mp3", "already.mp3", "other-album.mp3"}
	for i, name := range files {
		if err := os.WriteFile(filepath.Join(lib, name), []byte(name), 0600); err != nil {
			t.Fatal(err)
		}
		album := " First Release "
		if i == 5 {
			album = "Second Release"
		}
		if _, err := d.Exec("INSERT INTO Track(id,title,album,path) VALUES (?,?,?,?)", i+1, name, album, name); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := d.Exec(`INSERT INTO Track(id,title,album,path) VALUES (7,'Missing audio','First Release','missing.mp3')`); err != nil {
		t.Fatal(err)
	}
	cover := fileTagsJPEG(t, nil)
	if _, err := d.Exec("INSERT INTO AlbumArt(id,hash,albumArt) VALUES (4,'cover',?)", cover); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec("UPDATE Track SET albumArtId=4,albumArt='image://planck/4',albumArtSourceHash='source' WHERE id IN (1,5)"); err != nil {
		t.Fatal(err)
	}
	runner := func(_ context.Context, tool string, args ...string) ([]byte, error) {
		if tool != "ffprobe" {
			t.Fatalf("review unexpectedly ran %s", tool)
		}
		var tags string
		switch filepath.Base(args[len(args)-1]) {
		case "source.mp3":
			tags = `{"album_artist":" The Artist ","ALBUMARTIST":"the artist"}`
		case "match.mp3", "already.mp3":
			tags = `{"album_artist":"the artist"}`
		case "compilation.mp3":
			tags = `{"album_artist":"Various Artists"}`
		case "conflict.mp3":
			tags = `{"album_artist":"The Artist","ALBUMARTIST":"Another Artist"}`
		default:
			t.Fatalf("unexpected probe %v", args)
		}
		return fmt.Appendf(nil, `{"streams":[{"codec_type":"audio","codec_name":"mp3"}],"format":{"tags":%s}}`, tags), nil
	}
	plan, err := ReviewAlbumArtwork(ctx, d, 1, runner)
	if err != nil {
		t.Fatal(err)
	}
	if !plan.CanApply || plan.Album != "First Release" || plan.AlbumArtist != "The Artist" ||
		plan.SelectedTracks != 2 || plan.ChangedTracks != 1 || plan.UnverifiedTracks != 2 ||
		plan.Tracks[0].TrackID != 2 || plan.Tracks[1].TrackID != 5 {
		t.Fatalf("wrong album review: %+v", plan)
	}
	if _, err := ApplyAlbumArtwork(ctx, d, 1, "outdated", runner); progress.ErrorCode(err) != "album_artwork_plan_stale" {
		t.Fatalf("stale token accepted: %v", err)
	}
	if _, err := d.Exec(`CREATE TRIGGER reject_album_link BEFORE UPDATE OF albumArtId ON Track WHEN old.id=2
		BEGIN SELECT RAISE(FAIL,'cover link locked'); END`); err != nil {
		t.Fatal(err)
	}
	if result, err := ApplyAlbumArtwork(ctx, d, 1, plan.PlanToken, runner); result != nil ||
		err == nil || !strings.Contains(err.Error(), "cover link locked") {
		t.Fatalf("failed cover link returned the wrong result: %+v %v", result, err)
	}
	if _, err := d.Exec("DROP TRIGGER reject_album_link"); err != nil {
		t.Fatal(err)
	}
	result, err := ApplyAlbumArtwork(ctx, d, 1, plan.PlanToken, runner)
	if err != nil || !slices.Equal(result.TrackIDs, []int64{2}) {
		t.Fatalf("wrong album apply result: %+v %v", result, err)
	}
	var uri, source string
	if err := d.QueryRow("SELECT albumArt, albumArtSourceHash FROM Track WHERE id=2").Scan(&uri, &source); err != nil ||
		uri != "image://planck/4" || source != "source" {
		t.Fatalf("wrong persisted cover reference: %q %q %v", uri, source, err)
	}
	again, err := ReviewAlbumArtwork(ctx, d, 1, runner)
	if err != nil || again.CanApply {
		t.Fatalf("second review should have no work: %+v %v", again, err)
	}
	assertFileCoverError(t, CheckAlbumArtworkPlan(again, again.PlanToken), "album_artwork_unchanged")
	for _, tc := range []struct {
		id   int64
		code string
	}{{99, "not_found"}, {3, "album_artwork_missing_cover"}} {
		_, err := ReviewAlbumArtwork(ctx, d, tc.id, runner)
		assertFileCoverError(t, err, tc.code)
	}
}

func TestTrackCoverReviewWritesCollectionAndLooseFiles(t *testing.T) {
	ctx := t.Context()
	d, lib, _ := createTestDB(t)
	if _, err := d.Exec("INSERT INTO Track(id,title,path) VALUES(1,'Curated','collection.mp3')"); err != nil {
		t.Fatal(err)
	}
	collection, loose := filepath.Join(lib, "collection.mp3"), filepath.Join(lib, "loose.mp3")
	for _, path := range []string{collection, loose} {
		if err := os.WriteFile(path, []byte("original"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	var writes int
	opts := FileCoverOptions{Library: lib, Runner: func(_ context.Context, tool string, args ...string) ([]byte, error) {
		switch tool {
		case "ffmpeg":
			if slices.Contains(args, "hash") {
				return []byte("SHA256=same"), nil
			}
			return fileTagsJPEG(t, args), nil
		case "ffprobe":
			return []byte(`{"streams":[{"codec_type":"audio","codec_name":"mp3"}]}`), nil
		case "tag-track":
			if slices.Contains(args, "inspect") {
				return []byte(`{"status":"success","results":[{"status":"success","inspection":{"title":"Embedded"}}]}`), nil
			}
			if !slices.Contains(args, "--prepared-artwork") {
				t.Fatal("tag-track would transform the reviewed cover again")
			}
			writes++
			path := filepath.Join(args[slices.Index(args, "--out-dir")+1], "tagged.mp3")
			if err := os.WriteFile(path, []byte("tagged"), 0600); err != nil {
				return nil, err
			}
			return json.Marshal(acquire.TagResult{Status: "success", Results: []acquire.TagFile{{Status: "success", OutputFile: path}}})
		default:
			t.Fatalf("unexpected tool %s", tool)
			return nil, nil
		}
	}}
	image := fileTagsJPEG(t, nil)
	plan, err := PreviewFileCovers(ctx, d, []string{"1"}, image, artwork.Crop, ArtworkImportOptions{Library: lib, Runner: opts.Runner})
	if err != nil || plan.Writable != 1 || !plan.IncludesCollection {
		t.Fatalf("collection review failed: %v", err)
	}
	result, err := plan.Apply(ctx, d, ArtworkImportOptions{Library: lib, Runner: opts.Runner})
	if err != nil || result.Succeeded != 1 || !slices.Equal(result.TrackIDs, []int64{1}) {
		t.Fatalf("collection write failed: %+v %v", result, err)
	}
	plan, err = PreviewFileCoversForTargets(ctx, nil, []CoverTargetSelector{{Path: loose}}, image, artwork.Crop, opts)
	if err != nil || plan.Writable != 1 || plan.IncludesCollection {
		t.Fatalf("loose file review failed: %v", err)
	}
	result, err = plan.ApplyWithOptions(ctx, nil, opts)
	if err != nil || result.Succeeded != 1 || len(result.TrackIDs) != 0 || writes != 2 {
		t.Fatalf("loose file write failed: %+v %v writes=%d", result, err, writes)
	}
	for _, path := range []string{collection, loose} {
		if data, err := os.ReadFile(path); err != nil || string(data) != "tagged" {
			t.Fatalf("file not published: %q %v", data, err)
		}
	}
	var id int64
	if err := d.QueryRow("SELECT albumArtId FROM Track WHERE id=1").Scan(&id); err != nil || id <= 0 {
		t.Fatalf("collection cover not linked: %d %v", id, err)
	}
	assertFileCoverError(t, plan.Check(ctx, nil), "file_cover_plan_stale")
}

func TestTrackCoverReviewRejectsIneligibleSelections(t *testing.T) {
	ctx := t.Context()
	d, lib, _ := createTestDB(t)
	if _, err := d.Exec("INSERT INTO Track(id,title,path) VALUES(1,'Curated','collection.mp3')"); err != nil {
		t.Fatal(err)
	}
	disk := filepath.Join(lib, "collection.mp3")
	if err := os.WriteFile(disk, []byte("original"), 0600); err != nil {
		t.Fatal(err)
	}
	opts := FileCoverOptions{Library: lib, Runner: func(_ context.Context, tool string, args ...string) ([]byte, error) {
		if tool != "ffmpeg" {
			t.Fatalf("ineligible file reached %s", tool)
		}
		return fileTagsJPEG(t, args), nil
	}}
	image := fileTagsJPEG(t, nil)
	for _, tc := range []struct {
		name    string
		targets []CoverTargetSelector
		want    string
	}{
		{"empty", nil, "select at least one"},
		{"too many", make([]CoverTargetSelector, MaxArtworkImports+1), "select at most"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := PreviewFileCoversForTargets(ctx, d, tc.targets, image, artwork.Crop, opts)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("want %q, got %v", tc.want, err)
			}
		})
	}
	targets := []CoverTargetSelector{{Identifier: "1"}, {StagingID: " unavailable "}}
	plan, err := PreviewFileCoversForTargets(ctx, nil, targets, image, artwork.Crop, opts)
	if err != nil || plan.CanApply || plan.Tracks[0].ErrorCode != "library_not_found" ||
		!strings.Contains(plan.Tracks[1].Error, "staged files cannot be written") {
		t.Fatalf("selection without a library or staging resolver was accepted: %v", err)
	}
	opts.ResolveCollectionPath = func(context.Context, string) (string, error) { return "", errors.New("collection ownership unknown") }
	targets = []CoverTargetSelector{{Path: disk}}
	plan, err = PreviewFileCoversForTargets(ctx, d, targets, image, artwork.Crop, opts)
	if err != nil || plan.CanApply || plan.Tracks[0].Error != "collection ownership unknown" {
		t.Fatalf("ownership failure did not block the write: %v", err)
	}
	opts.ResolveCollectionPath = nil
	opts.ResolveStagedPath = func(context.Context, string) (string, error) { return "", errors.New("staging ownership unknown") }
	plan, err = PreviewFileCoversForTargets(ctx, d, targets, image, artwork.Crop, opts)
	if err != nil || plan.CanApply || plan.Tracks[0].Error != "staging ownership unknown" {
		t.Fatalf("staging lookup failure did not block the write: %v", err)
	}
}

func TestTrackAlbumCoverReviewRejectsUnverifiedSourceAndOversizeAlbum(t *testing.T) {
	ctx := t.Context()
	d, lib, _ := createTestDB(t)
	if _, err := d.Exec(`INSERT INTO Track(id,title,path,albumArtId) VALUES(1,'Source','source.mp3',4)`); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(lib, "source.mp3"), []byte("source"), 0600); err != nil {
		t.Fatal(err)
	}
	cover := fileTagsJPEG(t, nil)
	if _, err := d.Exec("INSERT INTO AlbumArt(id,hash,albumArt) VALUES(4,'cover',?)", cover); err != nil {
		t.Fatal(err)
	}
	probe := `{"streams":[{"codec_type":"audio","codec_name":"mp3"}]}`
	runner := func(_ context.Context, tool string, args ...string) ([]byte, error) {
		if tool != "ffprobe" || filepath.Base(args[len(args)-1]) != "source.mp3" {
			t.Fatalf("unexpected probe: %s %v", tool, args)
		}
		return []byte(probe), nil
	}
	if _, err := ApplyAlbumArtwork(ctx, d, 1, "", runner); err == nil {
		t.Fatal("applying without a review was accepted")
	}
	_, err := ReviewAlbumArtwork(ctx, d, 1, runner)
	assertFileCoverError(t, err, "album_artwork_missing_album")
	if _, err := d.Exec("UPDATE Track SET album='Release' WHERE id=1"); err != nil {
		t.Fatal(err)
	}
	_, err = ReviewAlbumArtwork(ctx, d, 1, runner)
	assertFileCoverError(t, err, "album_artwork_missing_artist")
	probe = `{"streams":[{"codec_type":"audio","codec_name":"mp3"}],"format":{"tags":{"album_artist":"Artist"}}}`
	if _, err := d.Exec(`WITH RECURSIVE albums(id) AS
		(SELECT 2 UNION ALL SELECT id+1 FROM albums WHERE id<=?)
		INSERT INTO Track(id,album) SELECT id,'RELEASE' FROM albums`, MaxMetadataBatch+1); err != nil {
		t.Fatal(err)
	}
	_, err = ReviewAlbumArtwork(ctx, d, 1, runner)
	assertFileCoverError(t, err, "album_artwork_too_many_tracks")
}

func TestTrackCoverReviewAbortsWhenInspectionChangesTarget(t *testing.T) {
	d, lib, _ := createTestDB(t)
	path := filepath.Join(lib, "staged.mp3")
	if err := os.WriteFile(path, []byte("original"), 0600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	opts := FileCoverOptions{
		Runner: func(_ context.Context, tool string, args ...string) ([]byte, error) {
			if tool == "ffmpeg" {
				return fileTagsJPEG(t, args), nil
			}
			if tool != "tag-track" || !slices.Contains(args, "inspect") {
				t.Fatalf("unexpected command %s %v", tool, args)
			}
			if err := os.WriteFile(path, []byte("changed while inspecting"), 0600); err != nil {
				return nil, err
			}
			return []byte(`{"status":"success","results":[{"status":"success","inspection":{}}]}`), nil
		},
	}
	image := fileTagsJPEG(t, nil)
	targets := []CoverTargetSelector{{Path: path}}
	plan, err := PreviewFileCoversForTargets(ctx, d, targets, image, artwork.Crop, opts)
	if err != nil || plan.CanApply || plan.Tracks[0].ErrorCode != "file_cover_plan_stale" {
		t.Fatalf("changed file remained writable: %v", err)
	}
	targets = append(targets, CoverTargetSelector{StagingID: "second"})
	opts.ResolveCollectionPath = func(context.Context, string) (string, error) {
		cancel()
		return "", context.Canceled
	}
	if plan, err := PreviewFileCoversForTargets(ctx, d, targets, image, artwork.Crop, opts); plan != nil || !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled cover review returned partial plan: %v", err)
	}
}
