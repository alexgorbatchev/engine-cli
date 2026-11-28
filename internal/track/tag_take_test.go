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

func TestTagEditsReportOnlyTheTrackInfoTheySaved(t *testing.T) {
	f := newTagEditFixture(t)
	ctx := context.Background()
	edits := []TagEdit{
		// A writes its file and takes its artist.
		{Identifier: "1", Genre: text("Techno"), Take: []string{"artist"}},
		// B's file write fails, so nothing it carried is saved.
		{Identifier: "2", Genre: text("Techno"), Take: []string{"artist"}},
		// C only takes its genre, so it has no file write to report it.
		{Identifier: "3", Take: []string{"genre"}},
	}
	plan, err := PreviewTagEdits(ctx, f.d, edits, f.options())
	if err != nil {
		t.Fatal(err)
	}
	f.fail = "b.mp3"
	result, err := ApplyTagEdits(ctx, f.d, edits, plan.PlanToken, f.options())
	if err != nil || result.Status != "partial" || result.UpdatedTracks != 2 || len(result.Files) != 3 {
		t.Fatalf("result %+v %v", result, err)
	}
	took := map[string][]TagChange{}
	for _, file := range result.Files {
		took[file.Identifier] = file.TrackChanges
	}
	if want := []TagChange{{Field: "artist", Before: "", After: "Artist"}}; !slices.Equal(took["1"], want) {
		t.Fatalf("A took %+v", took["1"])
	}
	if took["2"] == nil || len(took["2"]) != 0 || result.Files[1].Error == "" {
		t.Fatalf("failed B reports %+v", result.Files[1])
	}
	if want := []TagChange{{Field: "genre", Before: "", After: "House"}}; !slices.Equal(took["3"], want) || result.Files[2].Changes == nil {
		t.Fatalf("C took %+v", result.Files[2])
	}

}

func TestTagEditsStoppedAfterTheLastFileKeepItAndReportNoTakenValues(t *testing.T) {
	ctx := context.Background()
	// Stopping once the last file is published, at its progress event and before the track info transaction, keeps
	// the written file and the track columns its own transaction updated with it, saves no taken value and reports none.
	stopped := newTagEditFixture(t)
	only := []TagEdit{{Identifier: "1", Genre: text("Techno"), Take: []string{"artist"}}}
	plan, err := PreviewTagEdits(ctx, stopped.d, only, stopped.options())
	if err != nil {
		t.Fatal(err)
	}
	stopCtx, stop := context.WithCancel(ctx)
	defer stop()
	stopCtx = progress.WithReporter(stopCtx, func(event progress.Event) {
		data, _ := os.ReadFile(filepath.Join(stopped.lib, "a.mp3"))
		if event.Phase == "track.tags.edit" && event.Processed != nil && string(data) == "tagged" {
			stop()
		}
	})
	options := stopped.options()
	options.Runner = func(runCtx context.Context, name string, args ...string) ([]byte, error) {
		if name == "ffprobe" {
			return []byte(`{"format":{"tags":{"title":"Old a.mp3","genre":"Techno"}},"streams":[{"codec_type":"audio","codec_name":"mp3"}]}`), nil
		}
		// With progress observed, tag-track reports to a stream; this one closes without events.
		if target, ok := strings.CutPrefix(strings.Join(args[:min(2, len(args))], " "), "--progress-target tcp://"); ok {
			conn, err := net.Dial("tcp", target)
			if err != nil {
				return nil, err
			}
			_ = conn.Close()
		}
		return stopped.run(runCtx, name, args...)
	}
	result, err := ApplyTagEdits(stopCtx, stopped.d, only, plan.PlanToken, options)
	if !errors.Is(err, context.Canceled) || result.Status != "cancelled" || result.Succeeded != 1 || result.Failed != 0 || result.UpdatedTracks != 0 {
		t.Fatalf("stopped result %+v %v", result, err)
	}
	if len(result.Files) != 1 || result.Files[0].Error != "" || result.Files[0].TrackChanges == nil || len(result.Files[0].TrackChanges) != 0 {
		t.Fatalf("stopped files %+v", result.Files)
	}
	if data, err := os.ReadFile(filepath.Join(stopped.lib, "a.mp3")); err != nil || string(data) != "tagged" {
		t.Fatalf("the written file was not kept: %q %v", data, err)
	}
	if artist, genre, _ := trackInfo(t, stopped.d, 1); artist != "" || genre != "Techno" {
		t.Fatalf("a stopped write left artist %q and genre %q", artist, genre)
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
