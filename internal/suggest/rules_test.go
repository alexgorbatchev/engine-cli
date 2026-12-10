package suggest

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alexgorbatchev/engine-cli/internal/acquire"
	"github.com/alexgorbatchev/engine-cli/internal/db"
	"github.com/alexgorbatchev/engine-cli/internal/progress"
)

func TestSelectionSubplaylistsAndLibrary(t *testing.T) {
	ctx := context.Background()
	lib := t.TempDir()
	d, err := db.Open(filepath.Join(lib, "m.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	if err := db.InitSchema(ctx, d); err != nil {
		t.Fatal(err)
	}
	_, err = d.Exec(`INSERT INTO Track(id,title,artist,album,genre,year,filename) VALUES
		(1,'TRACK ONE','Artist A',NULL,NULL,0,'one.mp3'),
		(2,'Track Two (Original Mix)','Artist B','Existing Album','Techno',2024,'two.mp3'),
		(3,'Track Three ft. Guest','Artist C',NULL,NULL,NULL,'three.mp3');
		INSERT INTO Playlist(id,title,parentListId) VALUES(10,'Sets',0),(11,'2026',10),(12,'Club',11);
		INSERT INTO PlaylistEntity(listId,trackId,databaseUuid) SELECT 11,originTrackId,originDatabaseUuid FROM Track WHERE id=1;
		INSERT INTO PlaylistEntity(listId,trackId,databaseUuid) SELECT 12,originTrackId,originDatabaseUuid FROM Track WHERE id=2`)
	if err != nil {
		t.Fatal(err)
	}
	linkSuggestionMemberships(t, d)

	// Direct folder has 0 tracks without IncludeSubplaylists.
	direct, err := selectTracks(ctx, d, Selection{Playlists: []string{"10"}})
	if err != nil || len(direct.Items) != 0 {
		t.Fatalf("expected 0 direct tracks in folder, got %+v %v", direct, err)
	}
	// Recursive folder includes tracks 1 and 2 from descendants 11 and 12.
	recursive, err := selectTracks(ctx, d, Selection{Playlists: []string{"10"}, IncludeSubplaylists: true})
	if err != nil || len(recursive.Items) != 2 || recursive.Items[0].ID != 1 || recursive.Items[1].ID != 2 {
		t.Fatalf("expected tracks 1 and 2 recursively, got %+v %v", recursive, err)
	}
	// Whole library returns all 3 tracks.
	all, err := selectTracks(ctx, d, Selection{Library: true})
	if err != nil || len(all.Items) != 3 {
		t.Fatalf("expected 3 tracks for library scope, got %+v %v", all, err)
	}
	// Invalid combinations rejected.
	for _, invalid := range []Selection{
		{Tracks: []string{"1"}, IncludeSubplaylists: true},
		{Tracks: []string{"1"}, Library: true},
		{Playlists: []string{"10"}, Library: true},
	} {
		if err := invalid.Validate(); err == nil {
			t.Fatalf("accepted invalid selection: %+v", invalid)
		}
	}
}

func TestRulesAndBlankTagSuggestionsAndInitialProgress(t *testing.T) {
	d, lib := suggestionLibrary(t)
	if _, err := d.Exec(`UPDATE Track SET title='STATIC PULSE (Original Mix)', artist='dj guest', album=NULL, genre=NULL, year=0 WHERE id=1;
		UPDATE Track SET title='Existing', artist='Artist', album='Keep Album', genre='House', year=2023 WHERE id=2`); err != nil {
		t.Fatal(err)
	}
	resp := envelope([]modelItem{
		{
			ID:     1,
			Title:  "Static Pulse",
			Artist: "DJ Guest",
			Album:  new("Night Drive EP"),
			Genre:  new("Techno"),
			Year:   new(int64(2025)),
			Reason: "Normalized casing, removed Original Mix, filled blank tags from filename.",
		},
		{
			ID:     2,
			Title:  "Existing",
			Artist: "Artist",
			Album:  new("Should Be Ignored"),
			Genre:  new("Should Be Ignored"),
			Year:   new(int64(1999)),
			Reason: "",
		},
	})
	fixture := askFixture(t, resp)

	var events []progress.Event
	ctx := progress.WithReporter(t.Context(), func(e progress.Event) {
		events = append(events, e)
	})
	rules := CleanupRules{FixCase: true, StripOriginalMix: true, StandardizeFeat: true, FillBlankTags: true}
	report, err := RunWithOptions(ctx, lib, Selection{Library: true}, acquire.AskOptions{Harness: "codex"}, RunOptions{Rules: rules, ReportID: "rep-test"}, acquire.Client{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if report.ReportID != "rep-test" || report.BatchCount != 1 || len(report.RequestedTrackIDs) != 2 || len(report.UnfinishedTrackIDs) != 0 {
		t.Fatalf("unexpected report metadata: %+v", report)
	}
	// Verify initial progress event arrived before result event with batch/track counts.
	if len(events) < 2 || events[0].Type != "progress" || events[0].Step != 1 || events[0].TotalSteps != 1 || events[0].Processed == nil || *events[0].Processed != 0 || events[0].Total == nil || *events[0].Total != 2 {
		t.Fatalf("expected initial progress event before batch result, got %+v", events)
	}
	// Verify item 1 proposed blank album/genre/year and carries filename evidence.
	if report.Items[0].Filename == nil || *report.Items[0].Filename != "song.mp3" {
		t.Fatalf("expected filename evidence on item 1: %+v", report.Items[0])
	}
	p1 := report.Items[0].Suggestion
	if p1 == nil || p1.Album == nil || *p1.Album != "Night Drive EP" || p1.Genre == nil || *p1.Genre != "Techno" || p1.Year == nil || *p1.Year != 2025 {
		t.Fatalf("expected blank album/genre/year suggestions on item 1: %+v", p1)
	}
	// Verify item 2 kept filled album/genre/year untouched (no suggestion produced).
	if report.Items[1].Suggestion != nil {
		t.Fatalf("model overwrite of filled album/genre/year should have been ignored: %+v", report.Items[1].Suggestion)
	}
	argsBytes, err := os.ReadFile(filepath.Join(fixture, "args"))
	if err != nil {
		t.Fatal(err)
	}
	argsText := string(argsBytes)
	for _, needle := range []string{"ALL CAPS", "Original Mix", "feat.", "album, genre, or year"} {
		if !strings.Contains(argsText, needle) {
			t.Fatalf("expected rule guidance %q in prompt args", needle)
		}
	}
	// Verify yearValue helper handles int/float64/int64/zero cleanly.
	if yearValue(int(2020)) == nil || *yearValue(int(2020)) != 2020 || yearValue(float64(2021)) == nil || yearValue(int64(0)) != nil || yearValue("bad") != nil {
		t.Fatal("yearValue edge case failed")
	}
	// Verify JSON round-trip of Report includes ReportID.
	raw, _ := json.Marshal(report)
	if !strings.Contains(string(raw), `"report_id":"rep-test"`) {
		t.Fatalf("missing report_id in json: %s", raw)
	}
}
