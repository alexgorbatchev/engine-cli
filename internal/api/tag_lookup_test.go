package api

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/alexgorbatchev/engine-cli/internal/db"
	"github.com/alexgorbatchev/engine-cli/internal/history"
	"github.com/alexgorbatchev/engine-cli/internal/systemcheck"
	"github.com/alexgorbatchev/engine-cli/internal/track"
	"github.com/alexgorbatchev/engine-cli/internal/undocoverage"
)

func TestLookupTagsReviewsExactFieldsAndLeavesAudioAlone(t *testing.T) {
	s, lib := testAPI(t)
	d, err := db.Open(filepath.Join(lib, "Database2", "m.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if _, err := d.Exec(`UPDATE Track SET path='one.mp3', title='Night Drive', artist='DJ One', album='   ', genre='Library genre' WHERE id=1;
		INSERT INTO Track(id,title,artist,path) VALUES (2,'Another Track','DJ Two','two.mp3'), (3,'Different version','DJ Three','three.mp3'), (4,'Missing audio','DJ Four','four.mp3'), (6,'Unknown tune','DJ Six','six.mp3'), (7,'Unanswered tune','DJ Seven','seven.mp3');
		INSERT INTO PlaylistEntity(listId,trackId,databaseUuid) SELECT 1,originTrackId,originDatabaseUuid FROM Track WHERE id=2`); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"one.mp3", "two.mp3", "three.mp3", "six.mp3", "seven.mp3"} {
		if err := os.WriteFile(filepath.Join(lib, name), []byte("original audio bytes"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	s.config.ToolRunner = func(ctx context.Context, tool string, args ...string) ([]byte, error) {
		if tool != "tag-track" || !slices.Contains(args, "--dry-run") || slices.Contains(args, "--no-lookup") {
			t.Errorf("lookup must observe the file without rewriting it: %s %v", tool, args)
		}
		target := slices.Index(args, "--progress-target")
		if target < 0 || target+1 == len(args) {
			return nil, fmt.Errorf("lookup must stream progress: %v", args)
		}
		conn, err := (&net.Dialer{}).DialContext(ctx, "tcp", strings.TrimPrefix(args[target+1], "tcp://"))
		if err != nil {
			return nil, err
		}
		defer conn.Close()
		meta := map[string]string{"source": "MusicBrainz", "genre": "House", "releaseYear": "2024", "album": "First EP", "lookup": "text"}
		switch filepath.Base(args[len(args)-1]) {
		case "one.mp3":
			meta["title"], meta["artist"] = " NIGHT  DRIVE ", "DJ One"
		case "two.mp3":
			meta["title"], meta["artist"], meta["album"] = "Another Track", "DJ Two", "Second EP"
		case "three.mp3":
			meta["title"], meta["artist"] = "Different version (Remix)", "DJ Three"
		// Tag Track fills these from the file name, so the title and artist agree without any match.
		case "six.mp3":
			meta["title"], meta["artist"], meta["lookup"] = "Unknown tune", "DJ Six", "no_match"
		case "seven.mp3":
			meta["title"], meta["artist"], meta["lookup"] = "Unanswered tune", "DJ Seven", "failed"
		default:
			t.Errorf("unexpected media path: %v", args)
		}
		return mustJSON(t, map[string]any{"status": "success", "results": []any{map[string]any{"status": "success", "metadata": meta, "dry_run": true}}}), nil
	}
	job := runAPIJob(t, s, "track.metadata.lookup", `{"track_ids":[2,1,3,4,5,6,7]}`)
	rows := job["result"].(map[string]any)["tracks"].([]any)
	for index, status := range []string{"matched", "matched", "no_match", "file_unavailable", "track_missing", "no_match", "lookup_failed"} {
		if row := rows[index].(map[string]any); row["status"] != status {
			t.Fatalf("row %d: %+v", index, row)
		}
	}
	if got := rows[1].(map[string]any); got["source"] != "MusicBrainz" || !reflect.DeepEqual(got["changes"], decodeJSON(t, `[{"field":"album","before":"   ","after":"First EP"},{"field":"year","before":null,"after":2024}]`)) {
		t.Fatalf("blank-only proposals: %+v", got)
	}
	lookup := runAPIJob(t, s, "track.metadata.lookup", `{"track_ids":[1],"replace_existing":true}`)
	if len(lookup["result"].(map[string]any)["tracks"].([]any)[0].(map[string]any)["changes"].([]any)) != 3 {
		t.Fatalf("replace proposals: %+v", lookup)
	}
	playlist := runAPIJob(t, s, "track.metadata.lookup", `{"playlist_id":1}`)
	playlistRows := playlist["result"].(map[string]any)["tracks"].([]any)
	if len(playlistRows) != 1 || playlistRows[0].(map[string]any)["track_id"] != float64(2) {
		t.Fatalf("lookup did not keep playlist scope: %+v", playlist)
	}
	albumPlan := runAPIJob(t, s, "track.metadata.lookup-apply", `{"picks":[{"track_id":1,"album":"First EP"}],"dry_run":true}`)["result"].(map[string]any)
	if albumPlan["changed_fields"] != float64(1) || albumPlan["can_apply"] != true {
		t.Fatalf("whitespace album must remain writable: %+v", albumPlan)
	}
	assertUndoCoverage(t, albumPlan, undocoverage.Of(undocoverage.RestoresValues(1, undocoverage.UnitTrack)))

	// Omit the second track and the first track's proposed album. Passing a filled field still cannot overwrite it.
	review := track.LookupTagReview{
		Picks:  []track.LookupTagPick{{TrackID: 1, LookupTagFields: track.LookupTagFields{Year: new(int64(2024)), Genre: new("House")}}},
		DryRun: true,
	}
	plan := runAPIJob(t, s, "track.metadata.lookup-apply", string(mustJSON(t, review)))["result"].(map[string]any)
	if plan["changed_fields"] != float64(1) || plan["can_apply"] != true {
		t.Fatalf("review: %+v", plan)
	}
	entries, err := history.List(lib)
	if err != nil || len(entries) != 0 {
		t.Fatalf("read-only calls enrolled history: %v, %v", entries, err)
	}
	review.DryRun = false
	review.PlanToken = plan["plan_token"].(string)
	guard := s.config.CheckSystem
	s.config.CheckSystem = func(context.Context, []string) (*systemcheck.Report, error) {
		return &systemcheck.Report{Checks: map[string]systemcheck.Result{systemcheck.EngineDesktop: {Status: "ok", Running: new(true)}}}, nil
	}
	body := string(mustJSON(t, review))
	blocked := awaitAPIJob(t, s, submitAPIJob(t, s, "track.metadata.lookup-apply", body))
	if blocked["error"].(map[string]any)["code"] != "engine_desktop_running" || blocked["history_id"] != nil {
		t.Fatalf("Desktop hold: %+v", blocked)
	}
	s.config.CheckSystem = guard
	job = runAPIJob(t, s, "track.metadata.lookup-apply", body)
	entry := historyIdentity(t, job)
	entries, err = history.List(lib)
	if err != nil || len(entries) != 1 {
		t.Fatalf("expected exactly one undo: %v, %v", entries, err)
	}
	var changed int
	if err := d.QueryRow(`SELECT count(*) FROM Track WHERE (id=1 AND year=2024 AND album='   ' AND genre='Library genre') OR (id=2 AND year IS NULL AND album IS NULL)`).Scan(&changed); err != nil || changed != 2 {
		t.Fatalf("picked fields were not isolated: %d, %v", changed, err)
	}
	stale := awaitAPIJob(t, s, submitAPIJob(t, s, "track.metadata.lookup-apply", body))
	if stale["error"].(map[string]any)["code"] != "metadata_edit_stale" || stale["history_id"] != nil {
		t.Fatalf("stale plan: %+v", stale)
	}
	runAPIJob(t, s, "library.undo", reviewRequest(t, map[string]any{"id": entry}))
	if err := d.QueryRow("SELECT count(*) FROM Track WHERE id=1 AND year IS NULL AND genre='Library genre'").Scan(&changed); err != nil || changed != 1 {
		t.Fatalf("undo did not restore the previous year: %d, %v", changed, err)
	}
	value, err := os.ReadFile(filepath.Join(lib, "one.mp3"))
	if err != nil || string(value) != "original audio bytes" {
		t.Fatalf("audio changed: %q, %v", value, err)
	}
	for _, raw := range []string{`{"picks":[{"track_id":1,"album":"EP"}]}`, `{"picks":[{"track_id":1,"year":0}],"dry_run":true}`} {
		w := requestAPI(t, s, http.MethodPost, "/v1/operations/track.metadata.lookup-apply", raw)
		if w.Code != http.StatusBadRequest {
			t.Fatalf("invalid request accepted: %s", w.Body.String())
		}
	}
}
