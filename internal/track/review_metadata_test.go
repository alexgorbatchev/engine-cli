package track

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/alexgorbatchev/engine-cli/internal/acquire"
	"github.com/alexgorbatchev/engine-cli/internal/history"
	"github.com/alexgorbatchev/engine-cli/internal/progress"
)

func TestTrackLookupReviewPreservesExistingAndRejectsChangedEvidence(t *testing.T) {
	ctx := t.Context()
	d, _, _ := createTestDB(t)
	if _, err := d.Exec(`INSERT INTO Track(id,title,genre,album) VALUES
		(1,'First','Curated',NULL),(2,'Second',NULL,'Existing')`); err != nil {
		t.Fatal(err)
	}
	picks := []LookupTagPick{
		{TrackID: 1, LookupTagFields: LookupTagFields{Genre: new("Suggested"), Album: new("First Album")}},
		{TrackID: 2, LookupTagFields: LookupTagFields{Album: new("Second Album"), Year: new(int64(2024))}},
	}
	review := LookupTagReview{DryRun: true, Picks: picks}
	plan, err := ReviewLookupTags(ctx, d, review)
	if err != nil || !plan.CanApply || plan.ChangedFields != 2 ||
		plan.Tracks[0].Changes[0].Field != "album" || plan.Tracks[1].Changes[0].Field != "year" {
		t.Fatalf("wrong fill-only changes: %+v %v", plan, err)
	}
	if _, err := ApplyLookupTags(ctx, d, review); err == nil {
		t.Fatal("applied a dry run")
	}
	missing := LookupTagReview{DryRun: true, Picks: []LookupTagPick{picks[0], {TrackID: 9, LookupTagFields: picks[1].LookupTagFields}}}
	incomplete, err := ReviewLookupTags(ctx, d, missing)
	if err != nil || incomplete.CanApply || len(incomplete.Unresolved) != 1 || incomplete.Unresolved[0].Identifier != "9" {
		t.Fatalf("wrong missing-track review: %+v %v", incomplete, err)
	}
	missing.DryRun, missing.PlanToken = false, incomplete.PlanToken
	if _, err := ApplyLookupTags(ctx, d, missing); progress.ErrorCode(err) != "not_found" {
		t.Fatalf("applied an incomplete review: %v", err)
	}

	review.DryRun, review.PlanToken = false, plan.PlanToken
	if _, err := d.Exec("UPDATE Track SET album='Filled after review' WHERE id=1"); err != nil {
		t.Fatal(err)
	}
	if _, err := ReviewLookupTags(ctx, d, review); progress.ErrorCode(err) != "metadata_edit_stale" {
		t.Fatalf("preflight accepted changed evidence: %v", err)
	}
	if _, err := ApplyLookupTags(ctx, d, review); progress.ErrorCode(err) != "metadata_edit_stale" {
		t.Fatalf("apply accepted changed evidence: %v", err)
	}

	review.ReplaceExisting, review.DryRun, review.PlanToken = true, true, ""
	plan, err = ReviewLookupTags(ctx, d, review)
	if err != nil || !plan.CanApply || plan.ChangedFields != 4 {
		t.Fatalf("wrong replacement review: %+v %v", plan, err)
	}
	review.DryRun, review.PlanToken = false, plan.PlanToken
	result, err := ApplyLookupTags(ctx, d, review)
	if err != nil || !slices.Equal(result.TrackIDs, []int64{1, 2}) || result.ChangedFields != 4 {
		t.Fatalf("wrong apply result: %+v %v", result, err)
	}
	var genre, album string
	if err := d.QueryRow("SELECT genre, album FROM Track WHERE id=1").Scan(&genre, &album); err != nil ||
		genre != "Suggested" || album != "First Album" {
		t.Fatalf("wrong saved metadata: %q %q %v", genre, album, err)
	}
	var year int64
	if err := d.QueryRow("SELECT year FROM Track WHERE id=2").Scan(&year); err != nil || year != 2024 {
		t.Fatalf("wrong saved year: %d %v", year, err)
	}
}

func TestTrackLookupReviewRejectsInvalidPicks(t *testing.T) {
	good := LookupTagPick{TrackID: 1, LookupTagFields: LookupTagFields{Year: new(int64(2024))}}
	for _, tc := range []struct {
		name    string
		picks   []LookupTagPick
		message string
	}{
		{"empty", nil, "choose between"},
		{"duplicate", []LookupTagPick{good, good}, "choose each track once"},
		{"no fields", []LookupTagPick{{TrackID: 1}}, "choose at least one proposed tag"},
		{"blank", []LookupTagPick{{TrackID: 1, LookupTagFields: LookupTagFields{Genre: new(" ")}}}, "must be nonempty"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := (LookupTagReview{DryRun: true, Picks: tc.picks}).Validate()
			if err == nil || !strings.Contains(err.Error(), tc.message) {
				t.Fatalf("want %q, got %v", tc.message, err)
			}
		})
	}
}

func TestTrackTransformReviewProtectsIncompleteSplitsAndAbsentFields(t *testing.T) {
	ctx := t.Context()
	d, lib, _ := createTestDB(t)
	if _, err := d.Exec(`INSERT INTO Track(id,title,artist,comment) VALUES
		(1,'- Song',NULL,NULL),(2,'Artist -',NULL,NULL),
		(3,'  Band ::  title  ',NULL,'   note  here   '),(4,NULL,NULL,NULL)`); err != nil {
		t.Fatal(err)
	}
	opts := BatchTransformOptions{Library: true, Steps: []TransformStep{
		{Kind: "split_artist_title"},
		{Kind: "split_artist_title", Separator: "::"},
		{Kind: "find_replace", Fields: []string{"title", "genre"}, Find: "title", Replacement: new("single"), TrimSpaces: true},
		{Kind: "trim_spaces", Fields: []string{"comment"}},
		{Kind: "capitalize", Fields: []string{"album", "title"}, Recipe: "upper", Language: "tr"},
	}}
	plan, err := PreviewBatchTransform(ctx, d, lib, opts)
	if err != nil || plan.SelectedTracks != 4 || plan.IssueFields != 2 ||
		plan.ChangedTracks != 2 || plan.ChangedFields != 4 {
		t.Fatalf("wrong transform review: %+v %v", plan, err)
	}
	if plan.Tracks[0].Changes[1].ErrorCode != SplitArtistEmptyCode ||
		!plan.Tracks[0].Changes[1].Excluded ||
		plan.Tracks[1].Changes[0].ErrorCode != "metadata_title_required" ||
		len(plan.Tracks[3].Changes) != 0 {
		t.Fatalf("wrong transform review issues: %+v", plan.Tracks)
	}
	opts.PlanToken = plan.PlanToken
	result, err := ApplyBatchTransform(ctx, d, lib, opts)
	if err != nil || !slices.Equal(result.TrackIDs, []int64{1, 3}) {
		t.Fatalf("wrong transformed tracks: %+v %v", result, err)
	}
	var title, artist, comment string
	if err := d.QueryRow("SELECT title, artist, comment FROM Track WHERE id=3").Scan(&title, &artist, &comment); err != nil ||
		title != "SİNGLE" || artist != "Band" || comment != "note here" {
		t.Fatalf("wrong transformed metadata: %q %q %q %v", title, artist, comment, err)
	}
	if err := d.QueryRow("SELECT title FROM Track WHERE id=2").Scan(&title); err != nil || title != "Artist -" {
		t.Fatalf("invalid split cleared a title: %q %v", title, err)
	}
}

func TestTrackTransformReviewRejectsInvalidOptions(t *testing.T) {
	for _, tc := range []struct {
		name    string
		opts    BatchTransformOptions
		message string
	}{
		{"blank identifier", BatchTransformOptions{Identifiers: []string{" "}}, "every identifier"},
		{"negative playlist", BatchTransformOptions{PlaylistID: -1}, "playlist_id must be positive"},
		{"too many exclusions", BatchTransformOptions{Library: true, Exclude: make([]TransformExclusion, maxExclusions+1)}, "exclude at most"},
		{"invalid saved spelling", BatchTransformOptions{Library: true, KeepAsWrittenRemove: []string{" "}}, "must not be empty"},
		{"empty trim fields", BatchTransformOptions{Library: true, Steps: []TransformStep{{Kind: "trim_spaces"}}}, "choose text fields"},
		{"empty capitalization fields", BatchTransformOptions{Library: true, Steps: []TransformStep{{Kind: "capitalize"}}}, "choose text fields"},
		{"long language", BatchTransformOptions{Library: true, Steps: []TransformStep{{Kind: "capitalize", Fields: []string{"title"}, Recipe: "upper", Language: strings.Repeat("x", 129)}}}, "128 bytes"},
		{"long separator", BatchTransformOptions{Library: true, Steps: []TransformStep{{Kind: "split_artist_title", Separator: strings.Repeat("-", 65)}}}, "64 bytes"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.opts.Steps == nil {
				tc.opts.Steps = []TransformStep{{Kind: "trim_spaces", Fields: []string{"title"}}}
			}
			err := tc.opts.Validate()
			if err == nil || !strings.Contains(err.Error(), tc.message) {
				t.Fatalf("want %q, got %v", tc.message, err)
			}
		})
	}
}

func TestTrackTransformReviewAbortsOnOversizeOrInvalidMetadata(t *testing.T) {
	for _, tc := range []struct {
		name    string
		value   string
		message string
	}{
		{"oversize", strings.Repeat("a", transformFieldBytes+1), "smaller metadata fields"},
		{"invalid UTF-8", "bad\xffvalue", "valid UTF-8"},
		{"expanded output oversize", strings.Repeat("i", transformFieldBytes/2+1), "smaller metadata fields"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d, lib, _ := createTestDB(t)
			if _, err := d.Exec("INSERT INTO Track(id,title) VALUES (1,?)", tc.value); err != nil {
				t.Fatal(err)
			}
			opts := BatchTransformOptions{Identifiers: []string{"1"}, Steps: []TransformStep{
				{Kind: "capitalize", Fields: []string{"title"}, Recipe: "upper", Language: "tr"},
			}}
			if plan, err := PreviewBatchTransform(t.Context(), d, lib, opts); plan != nil ||
				err == nil || !strings.Contains(err.Error(), tc.message) {
				t.Fatalf("unsafe input returned a plan or the wrong error: %v", err)
			}
		})
	}
}

func TestTrackLookupReviewRollsBackWhenLaterTrackCannotBeSaved(t *testing.T) {
	ctx := t.Context()
	d, _, _ := createTestDB(t)
	if _, err := d.Exec(`INSERT INTO Track(id,title) VALUES(1,'First'),(2,'Second');
		CREATE TRIGGER reject_lookup_update BEFORE UPDATE OF genre ON Track WHEN old.id=2
		BEGIN SELECT RAISE(FAIL,'second track locked'); END`); err != nil {
		t.Fatal(err)
	}
	review := LookupTagReview{DryRun: true, Picks: []LookupTagPick{
		{TrackID: 1, LookupTagFields: LookupTagFields{Genre: new("House")}},
		{TrackID: 2, LookupTagFields: LookupTagFields{Genre: new("Techno")}},
	}}
	plan, err := ReviewLookupTags(ctx, d, review)
	if err != nil || plan.ChangedTracks != 2 {
		t.Fatalf("wrong review: %+v %v", plan, err)
	}
	review.DryRun, review.PlanToken = false, plan.PlanToken
	if result, err := ApplyLookupTags(ctx, d, review); result != nil || err == nil || !strings.Contains(err.Error(), "second track locked") {
		t.Fatalf("write failure returned a result or the wrong error: %+v %v", result, err)
	}
	var count int
	if err := d.QueryRow("SELECT COUNT(*) FROM Track WHERE genre IS NOT NULL").Scan(&count); err != nil || count != 0 {
		t.Fatalf("partial batch persisted: %d %v", count, err)
	}
}

func TestTrackTagReviewStopsAfterStagedRecoveryFailure(t *testing.T) {
	ctx := t.Context()
	d, lib, _ := createTestDB(t)
	files := []string{"direct.mp3", "via-path.mp3", "last.mp3"}
	for _, name := range files {
		if err := os.WriteFile(filepath.Join(lib, name), []byte(name), 0600); err != nil {
			t.Fatal(err)
		}
	}
	edits := []TagEdit{
		{StagingID: "direct", Album: new("New Album"), Genre: new("New Genre"), Comment: new("")},
		{Path: filepath.Join(lib, "via-path.mp3"), Title: new("New Title")},
		{StagingID: "last", Artist: new("New Artist")},
	}
	var calls []string
	opts := TagEditOptions{
		Runner: func(_ context.Context, tool string, args ...string) ([]byte, error) {
			if tool != "tag-track" || !slices.Contains(args, "inspect") {
				t.Fatalf("unexpected command %s %v", tool, args)
			}
			return []byte(`{"status":"success","results":[{"status":"success","inspection":{"title":"Old","comment":"Old comment"}}]}`), nil
		},
		ResolveStagedID: func(_ context.Context, id string) (string, error) {
			return filepath.Join(lib, id+".mp3"), nil
		},
		ResolveStagedPath: func(_ context.Context, path string) (string, error) {
			if filepath.Base(path) != "via-path.mp3" {
				t.Fatalf("unexpected staging lookup for %q", path)
			}
			return "via-path", nil
		},
		TagStaged: func(_ context.Context, id, action string, options acquire.TagOptions) error {
			calls = append(calls, id)
			if action != "update" || options.Lookup != acquire.LookupNone {
				t.Fatalf("wrong staged operation: %s %+v", action, options)
			}
			if id == "direct" && (options.Album == nil || *options.Album != "New Album" ||
				options.Genre == nil || *options.Genre != "New Genre" || options.Comment == nil || *options.Comment != "" ||
				options.Title != nil) {
				t.Fatalf("staged write did not preserve the reviewed field selection: %+v", options)
			}
			if id == "via-path" {
				return &progress.Error{Code: history.RecoveryRequiredCode, Cause: errors.New("replace could not be restored")}
			}
			return nil
		},
	}
	plan, err := PreviewTagEdits(ctx, d, edits, opts)
	if err != nil || plan.ChangedFiles != 3 || plan.ClearedFields != 1 ||
		plan.IncludesCollection || plan.Files[1].StagingID != "via-path" {
		t.Fatalf("wrong stage review: %+v %v", plan, err)
	}
	result, err := ApplyTagEdits(ctx, d, edits, plan.PlanToken, opts)
	if progress.ErrorCode(err) != history.RecoveryRequiredCode || result.Status != "partial" ||
		result.Succeeded != 1 || result.Failed != 1 || !slices.Equal(calls, []string{"direct", "via-path"}) {
		t.Fatalf("recovery did not stop the batch: %+v %v calls=%v", result, err, calls)
	}
}

func TestTrackTagReviewReportsUnavailableFilesWithoutLosingReadyEdits(t *testing.T) {
	ctx := t.Context()
	d, lib, _ := createTestDB(t)
	if _, err := d.Exec(`INSERT INTO Track(id,title,path) VALUES (1,'Missing','missing.mp3'),(2,'Collection','present.mp3')`); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"present.mp3", "uninspected.mp3", "blocked.mp3", "staging-blocked.mp3"} {
		if err := os.WriteFile(filepath.Join(lib, name), []byte(name), 0600); err != nil {
			t.Fatal(err)
		}
	}
	edits := []TagEdit{
		{Identifier: "999", Title: new("New")},
		{Identifier: "1", Title: new("New")},
		{StagingID: "expired", Title: new("New")},
		{Path: filepath.Join(lib, "blocked.mp3"), Title: new("New")},
		{Path: filepath.Join(lib, "staging-blocked.mp3"), Title: new("New")},
		{Path: filepath.Join(lib, "uninspected.mp3"), Title: new("New")},
		{Path: filepath.Join(lib, "present.mp3"), Title: new("New")},
	}
	opts := TagEditOptions{
		Library: lib,
		ResolveStagedID: func(context.Context, string) (string, error) {
			return "", errors.New("expired selection")
		},
		ResolveCollectionPath: func(_ context.Context, path string) (string, error) {
			switch filepath.Base(path) {
			case "blocked.mp3":
				return "", errors.New("unknown collection ownership")
			case "present.mp3":
				return "2", nil
			default:
				return "", nil
			}
		},
		ResolveStagedPath: func(_ context.Context, path string) (string, error) {
			if filepath.Base(path) == "staging-blocked.mp3" {
				return "", errors.New("unknown staging ownership")
			}
			return "", nil
		},
		Runner: func(_ context.Context, tool string, args ...string) ([]byte, error) {
			if tool != "tag-track" || !slices.Contains(args, "inspect") {
				t.Fatalf("unexpected command %s %v", tool, args)
			}
			if filepath.Base(args[len(args)-1]) == "uninspected.mp3" {
				return []byte(`{"status":"success","results":[{"status":"success"}]}`), nil
			}
			return []byte(`{"status":"success","results":[{"status":"success","inspection":{"title":"Old"}}]}`), nil
		},
	}
	plan, err := PreviewTagEdits(ctx, d, edits, opts)
	if err != nil || plan.ChangedFiles != 1 || !plan.IncludesCollection ||
		plan.Files[6].TrackID != 2 || plan.Files[6].Title != "Collection" {
		t.Fatalf("ready edit was lost: %+v %v", plan, err)
	}
	if plan.Files[1].ErrorCode != "file_not_found" {
		t.Errorf("missing file received the wrong error: %+v", plan.Files[1])
	}
	for i, want := range []string{"not found", "", "expired selection", "unknown collection ownership", "unknown staging ownership", "no inspection"} {
		if want != "" && !strings.Contains(plan.Files[i].Error, want) {
			t.Errorf("target %d: want %q, got %+v", i, want, plan.Files[i])
		}
	}
	opts.RequireCollectionEffect = func(context.Context) error { return errors.New("collection is read-only") }
	result, err := ApplyTagEdits(ctx, d, edits, plan.PlanToken, opts)
	if err == nil || result.Status != "failed" || result.Failed != 1 || result.Files[0].Error != "collection is read-only" {
		t.Fatalf("guarded write did not fail as reviewed: %+v %v", result, err)
	}
}

func TestTrackTransformReviewRefusesMissingPlaylistAndDamagedSpellingList(t *testing.T) {
	ctx := t.Context()
	d, lib, _ := createTestDB(t)
	opts := BatchTransformOptions{PlaylistID: 999, Steps: []TransformStep{{Kind: "trim_spaces", Fields: []string{"title"}}}}
	if _, err := PreviewBatchTransform(ctx, d, lib, opts); progress.ErrorCode(err) != "not_found" {
		t.Fatalf("missing playlist accepted: %v", err)
	}
	path := keepAsWrittenPath(lib)
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("invalid JSON"), 0600); err != nil {
		t.Fatal(err)
	}
	opts.PlaylistID, opts.Library = 0, true
	if _, err := CheckBatchTransform(ctx, d, lib, opts); err == nil || !strings.Contains(err.Error(), "parsing keep-as-written list") {
		t.Fatalf("damaged spelling list was ignored: %v", err)
	}
	if _, err := ApplyBatchTransform(ctx, d, lib, opts); err == nil || !strings.Contains(err.Error(), "parsing keep-as-written list") {
		t.Fatalf("apply accepted a damaged spelling list: %v", err)
	}
	if contents, err := os.ReadFile(path); err != nil || string(contents) != "invalid JSON" {
		t.Fatalf("apply replaced the damaged file: %q %v", contents, err)
	}
}
