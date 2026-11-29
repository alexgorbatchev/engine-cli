package track

import (
	"context"
	"database/sql"
	"errors"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/alexgorbatchev/engine-cli/internal/progress"
)

// trackInfo reads a track's own artist, genre and year.
func trackInfo(t *testing.T, d *sql.DB, id int) (string, string, int64) {
	t.Helper()
	var artist, genre sql.NullString
	var year sql.NullInt64
	if err := d.QueryRow(`SELECT artist, genre, year FROM Track WHERE id=?`, id).Scan(&artist, &genre, &year); err != nil {
		t.Fatal(err)
	}
	return artist.String, genre.String, year.Int64
}

func TestTagEditsTakeFileValuesIntoTrackInfo(t *testing.T) {
	f := newTagEditFixture(t)
	ctx := context.Background()
	if _, err := f.d.Exec(`UPDATE Track SET artist='Artist' WHERE id=2`); err != nil {
		t.Fatal(err)
	}
	edits := []TagEdit{
		// A takes artist and the date's year from its file and writes a new title into the file.
		{Identifier: "1", Title: text("New a"), Take: []string{"artist", "date"}},
		// B already shows the file's artist, so taking it changes nothing.
		{Identifier: "2", Take: []string{"artist"}},
		// C only takes, without writing the file.
		{Identifier: "3", Take: []string{"genre"}},
	}
	plan, err := PreviewTagEdits(ctx, f.d, edits, f.options())
	if err != nil {
		t.Fatal(err)
	}
	if plan.ChangedFiles != 1 || plan.ChangedTracks != 2 || !plan.CanApply {
		t.Fatalf("plan %+v", plan)
	}
	want := []TagChange{{Field: "artist", Before: "", After: "Artist"}, {Field: "year", Before: "", After: "2020"}}
	if got := plan.Files[0].TrackChanges; !slices.Equal(got, want) {
		t.Fatalf("track changes %+v", got)
	}
	if len(plan.Files[1].TrackChanges) != 0 || len(plan.Files[2].Changes) != 0 {
		t.Fatalf("files %+v", plan.Files)
	}
	if artist, _, _ := trackInfo(t, f.d, 1); artist != "" {
		t.Fatal("the review changed track info")
	}
	result, err := ApplyTagEdits(ctx, f.d, edits, plan.PlanToken, f.options())
	if err != nil || result.Succeeded != 1 || result.UpdatedTracks != 2 || !slices.Equal(result.TrackIDs, []int64{1, 3}) {
		t.Fatalf("result %+v %v", result, err)
	}
	if artist, _, year := trackInfo(t, f.d, 1); artist != "Artist" || year != 2020 {
		t.Fatalf("track 1 took %q %d", artist, year)
	}
	if _, genre, _ := trackInfo(t, f.d, 3); genre != "House" {
		t.Fatalf("track 3 took genre %q", genre)
	}
	// Track info that changed after the review makes its token stale.
	again, err := PreviewTagEdits(ctx, f.d, []TagEdit{{Identifier: "3", Take: []string{"genre", "comment"}}}, f.options())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.d.Exec(`UPDATE Track SET comment='edited elsewhere' WHERE id=3`); err != nil {
		t.Fatal(err)
	}
	if err := CheckTagEdits(ctx, f.d, []TagEdit{{Identifier: "3", Take: []string{"genre", "comment"}}}, again.PlanToken, f.options()); err == nil {
		t.Fatal("a changed track kept the token")
	}
}

// savedTrackInfo lists each result file's identifier with the track info it reports as saved.
func savedTrackInfo(result *TagEditResult) []string {
	saved := make([]string, 0, len(result.Files))
	for _, file := range result.Files {
		fields := make([]string, 0, len(file.TrackChanges))
		for _, change := range file.TrackChanges {
			fields = append(fields, change.Field+":"+change.After)
		}
		saved = append(saved, file.Identifier+" "+strings.Join(fields, ","))
	}
	return saved
}

// stopOncePublished cancels the returned context at the progress event that
// follows the named file's write, once its new bytes and its track columns
// are saved and before any taken value is.
func stopOncePublished(t *testing.T, f *tagEditFixture, name string) (context.Context, TagEditOptions) {
	t.Helper()
	ctx, stop := context.WithCancel(context.Background())
	t.Cleanup(stop)
	ctx = progress.WithReporter(ctx, func(event progress.Event) {
		data, err := os.ReadFile(filepath.Join(f.lib, name))
		if err == nil && string(data) == "tagged" && event.Phase == "track.tags.edit" && event.Processed != nil {
			stop()
		}
	})
	options := f.options()
	options.Runner = func(ctx context.Context, tool string, args ...string) ([]byte, error) {
		if tool == "ffprobe" {
			return []byte(`{"format":{"tags":{"genre":"Techno"}},"streams":[{"codec_type":"audio","codec_name":"mp3"}]}`), nil
		}
		// An observed tool opens its progress stream and closes it when done.
		if len(args) > 1 && args[0] == "--progress-target" {
			stream, err := (&net.Dialer{}).DialContext(ctx, "tcp", strings.TrimPrefix(args[1], "tcp://"))
			if err != nil {
				return nil, err
			}
			defer stream.Close()
		}
		return f.run(ctx, tool, args...)
	}
	return ctx, options
}

func TestTagEditsReportOnlyTheTrackInfoTheySaved(t *testing.T) {
	f := newTagEditFixture(t)
	ctx := context.Background()
	edits := []TagEdit{
		// C only takes, so nothing is written into its file.
		{Identifier: "3", Take: []string{"genre"}},
		{Identifier: "1", Genre: text("Techno"), Take: []string{"artist"}},
		// B's file write fails, so none of its values are saved.
		{Identifier: "2", Genre: text("Techno"), Take: []string{"artist"}},
	}
	plan, err := PreviewTagEdits(ctx, f.d, edits, f.options())
	if err != nil {
		t.Fatal(err)
	}
	f.fail = "b.mp3"
	result, err := ApplyTagEdits(ctx, f.d, edits, plan.PlanToken, f.options())
	if err != nil || result.Status != "partial" || result.Succeeded != 1 || result.Failed != 1 || result.UpdatedTracks != 2 || !result.TrackInfoCommitted {
		t.Fatalf("result %+v %v", result, err)
	}
	if got, want := savedTrackInfo(result), []string{"3 genre:House", "1 artist:Artist", "2 "}; !slices.Equal(got, want) {
		t.Fatalf("saved track info %q, want %q", got, want)
	}
	if only := result.Files[0]; only.TrackID != 3 || only.Changes == nil || len(only.Changes) != 0 {
		t.Fatalf("the file that only took values reports %+v", only)
	}
	if failed := result.Files[2]; failed.ErrorCode == "" || failed.TrackChanges == nil {
		t.Fatalf("the failed file reports %+v", failed)
	}
	if artist, _, _ := trackInfo(t, f.d, 2); artist != "" {
		t.Fatalf("the failed file's track took %q", artist)
	}
}

func TestTagEditsReportNoTrackInfoThatRolledBack(t *testing.T) {
	for _, test := range []struct {
		name, status string
		genre        *string
		files        []string
		tracks       []int64
	}{
		{"after a written file", "partial", text("Techno"), []string{"1 "}, []int64{1}},
		{"without a file write", "failed", nil, []string{}, []int64{}},
	} {
		t.Run(test.name, func(t *testing.T) {
			f := newTagEditFixture(t)
			ctx := context.Background()
			edits := []TagEdit{
				{Identifier: "1", Genre: test.genre, Take: []string{"artist"}},
				{Identifier: "3", Take: []string{"artist"}},
			}
			plan, err := PreviewTagEdits(ctx, f.d, edits, f.options())
			if err != nil {
				t.Fatal(err)
			}
			// The second track's update fails, so the first one's rolls back with it.
			if _, err := f.d.Exec(`CREATE TRIGGER refuse BEFORE UPDATE OF artist ON Track WHEN NEW.id=3 BEGIN SELECT RAISE(ABORT, 'fixture: refused'); END`); err != nil {
				t.Fatal(err)
			}
			result, err := ApplyTagEdits(ctx, f.d, edits, plan.PlanToken, f.options())
			if err == nil || result.Status != test.status || result.UpdatedTracks != 0 || result.TrackInfoCommitted {
				t.Fatalf("result %+v %v", result, err)
			}
			if got := savedTrackInfo(result); !slices.Equal(got, test.files) || !slices.Equal(result.TrackIDs, test.tracks) {
				t.Fatalf("saved track info %q of tracks %v", got, result.TrackIDs)
			}
			if artist, _, _ := trackInfo(t, f.d, 1); artist != "" {
				t.Fatalf("track 1 kept %q", artist)
			}
		})
	}
}

func TestTagEditsStoppedAfterAPublishedFileKeepItAndSaveNoTrackInfo(t *testing.T) {
	for _, test := range []struct {
		name  string
		edits []TagEdit
	}{
		{"its last file", []TagEdit{
			{Identifier: "1", Genre: text("Techno"), Take: []string{"artist"}},
			{Identifier: "3", Take: []string{"genre"}},
		}},
		{"a file before the last", []TagEdit{
			{Identifier: "1", Genre: text("Techno"), Take: []string{"artist"}},
			{Identifier: "2", Genre: text("Techno"), Take: []string{"artist"}},
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			f := newTagEditFixture(t)
			plan, err := PreviewTagEdits(context.Background(), f.d, test.edits, f.options())
			if err != nil {
				t.Fatal(err)
			}
			ctx, options := stopOncePublished(t, f, "a.mp3")
			result, err := ApplyTagEdits(ctx, f.d, test.edits, plan.PlanToken, options)
			if !errors.Is(err, context.Canceled) || result.Status != "cancelled" || result.Succeeded != 1 || result.Failed != 0 || result.UpdatedTracks != 0 || result.TrackInfoCommitted {
				t.Fatalf("result %+v %v", result, err)
			}
			if got := savedTrackInfo(result); !slices.Equal(got, []string{"1 "}) || result.Files[0].TrackChanges == nil || result.Files[0].ErrorCode != "" {
				t.Fatalf("files %+v", result.Files)
			}
			if data, err := os.ReadFile(filepath.Join(f.lib, "a.mp3")); err != nil || string(data) != "tagged" {
				t.Fatalf("the written file reads %q %v", data, err)
			}
			// Genre is the written field's own column; the artist was only to be taken.
			if artist, genre, _ := trackInfo(t, f.d, 1); artist != "" || genre != "Techno" {
				t.Fatalf("track 1 has artist %q and genre %q", artist, genre)
			}
			for _, id := range []int{2, 3} {
				if artist, genre, _ := trackInfo(t, f.d, id); artist != "" || genre != "" {
					t.Fatalf("track %d has artist %q and genre %q", id, artist, genre)
				}
			}
		})
	}
}

func TestTagEditsTakeRefusesBadRequestsAndDates(t *testing.T) {
	f := newTagEditFixture(t)
	for _, edit := range []TagEdit{
		{Identifier: "1", Take: []string{"label"}},
		{Identifier: "1", Take: []string{"artist", "artist"}},
		{Identifier: "1", Artist: text("Both"), Take: []string{"artist"}},
	} {
		if err := ValidateTagEdits([]TagEdit{edit}); err == nil {
			t.Fatalf("accepted %+v", edit)
		}
	}
	// A file date Engine can't read as a year is that file's error, not a guess.
	inspection := f.tags["a.mp3"]
	inspection.Date = "May 2020"
	f.tags["a.mp3"] = inspection
	plan, err := PreviewTagEdits(context.Background(), f.d, []TagEdit{{Identifier: "1", Take: []string{"date"}}}, f.options())
	if err != nil || plan.Files[0].ErrorCode != "invalid_tag_date" || plan.CanApply {
		t.Fatalf("plan %+v %v", plan, err)
	}
}
