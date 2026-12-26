package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/alexgorbatchev/engine-cli/internal/acquisition"
	"github.com/alexgorbatchev/engine-cli/internal/db"
	"github.com/alexgorbatchev/engine-cli/internal/history"
	"github.com/alexgorbatchev/engine-cli/internal/progress"
	"github.com/alexgorbatchev/engine-cli/internal/staging"
	"github.com/alexgorbatchev/engine-cli/internal/systemcheck"
	"github.com/alexgorbatchev/engine-cli/internal/testaudio"
)

func TestMixPlanRetainsReviewedTracksAndSource(t *testing.T) {
	s, lib := testAPI(t)
	database, err := db.Open(filepath.Join(lib, "Database2", "m.db"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.Exec("UPDATE Track SET length=200 WHERE id=1"); err != nil {
		t.Fatal(err)
	}
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}
	s.config.CheckSystem = func(context.Context, []string) (*systemcheck.Report, error) {
		t.Fatal("mix preview checked for permission to write the collection")
		return nil, nil
	}
	calls := 0
	s.config.ToolRunner = func(_ context.Context, tool string, args ...string) ([]byte, error) {
		calls++
		if tool != "fetch-mix" || !slices.Contains(args, "--dry-run") || slices.Contains(args, "--out-dir") || slices.Contains(args, "--auto-install") {
			t.Fatalf("unexpected mix preview %s %v", tool, args)
		}
		if slices.Contains(args, "--list-candidates") {
			return []byte(`{"status":"candidates","candidates":[{"title":"Harbour Sessions","url":"https://www.example.test/mix"}]}`), nil
		}
		if !slices.Contains(args, "https://www.example.test/mix") {
			t.Fatalf("missing reviewed candidate: %v", args)
		}
		return []byte(`{"status":"preview","title":"Harbour Sessions","source_url":"https://www.example.test/mix","tracks":[
			{"index":1,"artist":"# Artist","title":"Curated title","timestamp":"00:45","duration":201,"status":"planned","output_file":"ignored"},
			{"index":2,"artist":"Artist","title":"Curated title (Edit)","status":"planned"},
			{"index":3,"title":"ID ?","status":"planned"}]}`), nil
	}
	for _, op := range s.acquisitionOperations() {
		s.operations[op.Name] = op
	}
	ctx := t.Context()
	candidates, historyID, err := s.RunOperation(ctx, "mix.candidates", json.RawMessage(`{"query":"Mix"}`))
	if err != nil || historyID != "" {
		t.Fatalf("mix candidates: %q %v", historyID, err)
	}
	selection := candidates.(map[string]any)["selection_token"].(string)
	params := func(query string) json.RawMessage {
		return json.RawMessage(fmt.Sprintf(`{"query":%q,"with_plan":true,"selection_token":%q,"candidate_url":"https://www.example.test/mix"}`, query, selection))
	}
	if _, _, err := s.RunOperation(ctx, "mix.inspect", params("Other mix")); progress.ErrorCode(err) != "selection_mismatch" || calls != 1 {
		t.Fatalf("incompatible selection: %v after %d tool calls", err, calls)
	}
	value, historyID, err := s.RunOperation(ctx, "mix.inspect", params("Mix"))
	if err != nil || historyID != "" {
		t.Fatalf("mix preview: %q %v", historyID, err)
	}
	var report struct {
		Tracks    []mixPlanTrack `json:"tracks"`
		Source    mixPlanSource  `json:"source"`
		PlanToken string         `json:"plan_token"`
	}
	if err := json.Unmarshal(mustJSON(t, value), &report); err != nil {
		t.Fatal(err)
	}
	if report.Source.Site != "example.test" || report.Source.Title != "Harbour Sessions" || len(report.Tracks) != 3 || report.PlanToken == "" {
		t.Fatalf("mix preview: %+v", report)
	}
	first, second, third := report.Tracks[0], report.Tracks[1], report.Tracks[2]
	if first.Artist != "Artist" || first.Timestamp != "00:45" || first.OutputFile != "" || len(first.Matches) != 1 || first.Matches[0].Kind != "exact" || first.Matches[0].TrackID != 1 ||
		len(second.Matches) != 1 || second.Matches[0].Kind != "possible" || !third.Unidentified || len(third.Matches) != 0 {
		t.Fatalf("preview rows: %+v", report.Tracks)
	}
	service := s.acquisitionService()
	request, plan, err := service.MixPlan(ctx, report.PlanToken)
	if err != nil || request.Query != "Mix" || request.Options.CandidateURL != report.Source.URL || len(plan.Tracks) != 3 || calls != 2 {
		t.Fatalf("saved plan: %+v, %+v, %v after %d tool calls", request, plan, err, calls)
	}
	if items, err := staging.New(lib).List(ctx); err != nil || len(items) != 0 {
		t.Fatalf("preview produced staged items: %+v %v", items, err)
	}
	if _, _, err := service.MixPlan(ctx, selection); progress.ErrorCode(err) != "mix_fetch_plan_stale" {
		t.Fatalf("candidate token used as a plan: %v", err)
	}
	old := time.Now().Add(-25 * time.Hour)
	if err := os.Chtimes(filepath.Join(lib, ".engine-cli", "acquisition-selections", report.PlanToken+".json"), old, old); err != nil {
		t.Fatal(err)
	}
	if _, _, err := service.MixPlan(ctx, report.PlanToken); progress.ErrorCode(err) != "mix_fetch_plan_stale" {
		t.Fatalf("expired plan remained usable: %v", err)
	}
}

func TestMixPlanUnavailableHasStableCode(t *testing.T) {
	s, _ := testAPI(t)
	for _, body := range []string{
		`{"status":"preview","tracks":[]}`,
		`{"status":"error","error":"could not extract any tracks from the tracklist page"}`,
		`{"status":"preview","tracks":[{"index":1,"title":"One"},{"index":1,"title":"Two"}]}`,
	} {
		s.config.ToolRunner = func(context.Context, string, ...string) ([]byte, error) {
			return []byte(body), nil
		}
		if _, _, err := s.RunOperation(t.Context(), "mix.inspect", json.RawMessage(`{"query":"Mix","with_plan":true}`)); progress.ErrorCode(err) != "mix_tracklist_unavailable" {
			t.Fatalf("preview %s: %v", body, err)
		}
	}
}

func TestMixPlanHoldsAnAcquiredCollectionCopy(t *testing.T) {
	s, lib := testAPI(t)
	database, err := db.Open(filepath.Join(lib, "Database2", "m.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	if _, err := database.Exec("UPDATE Track SET length=200 WHERE id=1"); err != nil {
		t.Fatal(err)
	}
	metadata := testaudio.Metadata(`{"format":{"tags":{"title":"Curated title", "artist":"Artist"}},"streams":[]}`)
	s.config.ToolRunner = func(ctx context.Context, tool string, args ...string) ([]byte, error) {
		switch tool {
		case "ffprobe":
			return metadata(ctx, tool, args...)
		case "fetch-mix":
			return []byte(`{"status":"preview","title":"Mix","tracks":[{"index":1,"title":"Curated title","artist":"Artist"}]}`), nil
		case "fetch-track":
			out := slices.Index(args, "--out-dir")
			target := slices.Index(args, "--progress-target")
			if out < 0 || target < 0 {
				return nil, fmt.Errorf("missing download destination or progress target: %v", args)
			}
			conn, err := (&net.Dialer{}).DialContext(ctx, "tcp", strings.TrimPrefix(args[target+1], "tcp://"))
			if err != nil {
				return nil, err
			}
			if err := conn.Close(); err != nil {
				return nil, err
			}
			path := filepath.Join(args[out+1], "song.mp3")
			testaudio.Write(t, path)
			return fmt.Appendf(nil, `{"status":"success","output_file":%q,"verification":{"duration_seconds":200,"meets_minimum":true}}`, path), nil
		default:
			return nil, fmt.Errorf("unexpected tool %s", tool)
		}
	}
	ctx := t.Context()
	preview, _, err := s.RunOperation(ctx, "mix.inspect", json.RawMessage(`{"query":"Mix","with_plan":true}`))
	if err != nil {
		t.Fatal(err)
	}
	request := fmt.Sprintf(`{"plan_token":%q,"tracks":[1],"import":true}`, preview.(mixPlanReport).PlanToken)
	job := runAPIJob(t, s, "mix.fetch", request)
	result := job["result"].(map[string]any)
	row := result["tracks"].([]any)[0].(map[string]any)
	if row["status"] != "held" || row["staging_id"] == "" || row["track_id"] != nil || row["quality"].(map[string]any)["meets_minimum"] != true {
		t.Fatalf("held receipt: %+v", result)
	}
	var tracks int
	if err := database.QueryRow("SELECT COUNT(*) FROM Track").Scan(&tracks); err != nil || tracks != 1 {
		t.Fatalf("collection contains %d tracks after hold: %v", tracks, err)
	}
}

func TestMixPlanFetchDownloadsOnlyReviewedPositions(t *testing.T) {
	s, lib := testAPI(t)
	previews := 0
	var downloads []string
	s.config.ToolRunner = func(_ context.Context, tool string, args ...string) ([]byte, error) {
		switch tool {
		case "fetch-mix":
			previews++
			if !slices.Contains(args, "--dry-run") {
				t.Fatalf("full mix download: %v", args)
			}
			return []byte(`{"status":"preview","title":"Harbour Sessions","tracks":[
				{"index":1,"artist":"One","title":"Opening"},
				{"index":2,"artist":"Two","title":"Skip me"},
				{"index":3,"artist":"Three","title":"Closing"}]}`), nil
		case "ffprobe":
			return []byte(`{"streams":[]}`), nil
		case "fetch-track":
			if slices.Contains(args, "--list-candidates") {
				return []byte(`{"status":"candidates","candidates":[{"title":"Three - Closing","webpage_url":"https://example.test/alternative"}]}`), nil
			}
			out := slices.Index(args, "--out-dir")
			if out < 0 || !slices.Contains(args, "youtube") || slices.Contains(args, "--auto-install") {
				t.Fatalf("reviewed track options: %v", args)
			}
			downloads = append(downloads, args[len(args)-1])
			candidate := slices.Index(args, "--candidate-url")
			if args[len(args)-1] == "Three - Closing" && (candidate < 0 || args[candidate+1] != "https://example.test/alternative") {
				t.Fatalf("retry did not use the reviewed source: %v", args)
			}
			path := filepath.Join(args[out+1], "fixture.flac")
			if err := os.WriteFile(path, []byte("fixture"), 0600); err != nil {
				return nil, err
			}
			return fmt.Appendf(nil, `{"status":"success","output_file":%q}`, path), nil
		default:
			return nil, fmt.Errorf("unexpected tool %s", tool)
		}
	}
	ctx := t.Context()
	value, _, err := s.RunOperation(ctx, "mix.inspect", json.RawMessage(`{"query":"Mix","sources":"youtube","with_plan":true}`))
	if err != nil {
		t.Fatal(err)
	}
	token := value.(mixPlanReport).PlanToken
	for _, change := range []string{`[4]`, `[1,1]`} {
		input := json.RawMessage(fmt.Sprintf(`{"plan_token":%q,"tracks":%s}`, token, change))
		if _, id, err := s.RunOperation(ctx, "mix.fetch", input); progress.ErrorCode(err) != "mix_plan_selection_invalid" || id != "" {
			t.Fatalf("invalid selection accepted: %s %q %v", input, id, err)
		}
	}
	options, _, err := s.RunOperation(ctx, "track.candidates", json.RawMessage(`{"query":"Three - Closing","sources":"youtube"}`))
	if err != nil {
		t.Fatal(err)
	}
	selection := options.(map[string]any)["selection_token"].(string)
	source := fmt.Sprintf(`{"selection_token":%q,"candidate_url":"https://example.test/alternative"}`, selection)
	invalid := json.RawMessage(fmt.Sprintf(`{"plan_token":%q,"tracks":[1],"candidates":{"1":%s}}`, token, source))
	if _, id, err := s.RunOperation(ctx, "mix.fetch", invalid); progress.ErrorCode(err) != "selection_mismatch" || id != "" {
		t.Fatalf("retry source used for a different position: %q %v", id, err)
	}
	if previews != 1 || len(downloads) != 0 {
		t.Fatalf("invalid requests called tools: %d previews, %v", previews, downloads)
	}
	input := json.RawMessage(fmt.Sprintf(`{"plan_token":%q,"tracks":[3,1],"candidates":{"3":%s}}`, token, source))
	value, id, err := s.RunOperation(ctx, "mix.fetch", input)
	if err != nil || id == "" || previews != 1 || !slices.Equal(downloads, []string{"One - Opening", "Three - Closing"}) {
		t.Fatalf("subset download: %q %v, %d previews, %v", id, err, previews, downloads)
	}
	report := value.(*acquisition.ReviewedMixReport)
	if len(report.Tracks) != 2 || report.Tracks[0].Index != 1 || report.Tracks[1].Index != 3 {
		t.Fatalf("receipt: %+v", report.Tracks)
	}
	store := staging.New(lib)
	group, err := store.Inspect(ctx, report.Item.ID)
	if err != nil || len(group.Items) != 2 || group.Items[1].Index != 3 || group.Items[1].Status != "ready" {
		t.Fatalf("staged group: %+v %v", group, err)
	}
	if _, err := history.Undo(ctx, lib, id, history.UndoOptions{}); err != nil {
		t.Fatal(err)
	}
	if items, err := store.List(ctx); err != nil || len(items) != 0 {
		t.Fatalf("Undo left staged items: %+v %v", items, err)
	}
}

func TestMixPlanPlacesExistingTracksInSourceOrder(t *testing.T) {
	s, lib := testAPI(t)
	ctx := t.Context()
	database, err := db.Open(filepath.Join(lib, "Database2", "m.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	if _, err := database.Exec(`UPDATE Track SET originTrackId=1,originDatabaseUuid='local' WHERE id=1;
		INSERT INTO Track(id,originTrackId,originDatabaseUuid,title,artist,path) VALUES
			(2,2,'local','Second','Second Artist','second.mp3'),
			(3,3,'local','Unrelated','Other Artist','third.mp3')`); err != nil {
		t.Fatal(err)
	}
	for _, id := range []int64{2, 3} {
		if _, err := db.AddTrackToPlaylist(ctx, database, 1, id); err != nil {
			t.Fatal(err)
		}
	}
	s.config.ToolRunner = func(_ context.Context, tool string, args ...string) ([]byte, error) {
		if tool != "fetch-mix" || !slices.Contains(args, "--dry-run") {
			return nil, fmt.Errorf("placement called %s", tool)
		}
		return []byte(`{"status":"preview","title":"Mix","tracks":[
			{"index":1,"artist":"Artist","title":"Curated title"},
			{"index":2,"artist":"Second Artist","title":"Second"}]}`), nil
	}
	preview, _, err := s.RunOperation(ctx, "mix.inspect", json.RawMessage(`{"query":"Mix","with_plan":true}`))
	if err != nil {
		t.Fatal(err)
	}
	token := preview.(mixPlanReport).PlanToken
	apply := func(owned string) (any, string, error) {
		request := fmt.Sprintf(`{"plan_token":%q,"owned":%s,"import":true,"to_playlist":"1"}`, token, owned)
		return s.RunOperation(ctx, "mix.fetch", json.RawMessage(request))
	}
	if _, id, err := apply(`{"1":3}`); progress.ErrorCode(err) != "mix_plan_selection_invalid" || id != "" {
		t.Fatalf("unreviewed match applied: history %q, error %v", id, err)
	}
	result, undoID, err := apply(`{"2":2,"1":1}`)
	if err != nil || undoID == "" {
		t.Fatalf("placement: history %q, error %v", undoID, err)
	}
	receipt := result.(*acquisition.ReviewedMixReport)
	if receipt.Item != nil || receipt.PlaylistID != 1 || len(receipt.Tracks) != 2 ||
		receipt.Tracks[0].Status != "placed" || receipt.Tracks[0].TrackID != 1 || receipt.Tracks[1].TrackID != 2 {
		t.Fatalf("placement receipt: %+v", receipt)
	}
	checkOrder := func(want []int64) {
		t.Helper()
		tracks, err := db.GetPlaylistTracks(ctx, database, 1)
		if err != nil {
			t.Fatal(err)
		}
		ids := make([]int64, 0, len(tracks))
		for _, track := range tracks {
			ids = append(ids, track.ID)
		}
		if !slices.Equal(ids, want) {
			t.Fatalf("playlist order: got %v, want %v", ids, want)
		}
	}
	checkOrder([]int64{3, 1, 2})
	if _, err := history.Undo(ctx, lib, undoID, history.UndoOptions{}); err != nil {
		t.Fatal(err)
	}
	checkOrder([]int64{2, 3})
}

func TestMixPlanImportLetsOtherWritesFinishAndUndoRestagesDownload(t *testing.T) {
	s, lib := testAPI(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	downloading := make(chan struct{})
	finish := make(chan struct{})
	metadata := testaudio.Metadata(`{"format":{"tags":{"title":"New song","artist":"New artist"}},"streams":[]}`)
	s.config.ToolRunner = func(ctx context.Context, tool string, args ...string) ([]byte, error) {
		switch tool {
		case "ffprobe":
			return metadata(ctx, tool, args...)
		case "fetch-mix":
			return []byte(`{"status":"preview","title":"Mix","tracks":[{"index":1,"title":"New song","artist":"New artist"}]}`), nil
		case "fetch-track":
			close(downloading)
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-finish:
			}
			out := slices.Index(args, "--out-dir")
			if out < 0 {
				return nil, fmt.Errorf("missing download destination: %v", args)
			}
			path := filepath.Join(args[out+1], "song.mp3")
			testaudio.Write(t, path)
			return fmt.Appendf(nil, `{"status":"success","output_file":%q}`, path), nil
		default:
			return nil, fmt.Errorf("unexpected tool %s", tool)
		}
	}
	preview, _, err := s.RunOperation(ctx, "mix.inspect", json.RawMessage(`{"query":"Mix","with_plan":true}`))
	if err != nil {
		t.Fatal(err)
	}
	request := fmt.Sprintf(`{"plan_token":%q,"tracks":[1],"import":true,"to_playlist":"1"}`, preview.(mixPlanReport).PlanToken)
	type outcome struct {
		value any
		id    string
		err   error
	}
	fetched := make(chan outcome, 1)
	go func() {
		value, id, err := s.RunOperation(ctx, "mix.fetch", json.RawMessage(request))
		fetched <- outcome{value, id, err}
	}()
	select {
	case result := <-fetched:
		t.Fatalf("fetch ended before the download: %v", result.err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	case <-downloading:
	}
	writeCtx, stopWrite := context.WithTimeout(ctx, 3*time.Second)
	_, _, err = s.RunOperation(writeCtx, "track.update", json.RawMessage(`{"identifier":"1","title":"Changed during download"}`))
	stopWrite()
	if err != nil {
		t.Fatalf("another collection write could not finish during download: %v", err)
	}
	close(finish)
	result := <-fetched
	if result.err != nil || result.id == "" {
		t.Fatalf("fetch: %q %v", result.id, result.err)
	}
	receipt := result.value.(*acquisition.ReviewedMixReport)
	row := receipt.Tracks[0]
	if row.Status != "imported" || row.TrackID == 0 || receipt.PlaylistID != 1 {
		t.Fatalf("import receipt: %+v", receipt)
	}
	if _, err := history.Undo(ctx, lib, result.id, history.UndoOptions{}); err != nil {
		t.Fatal(err)
	}
	file, err := staging.New(lib).Open(ctx, row.StagedID, false)
	if err != nil {
		t.Fatalf("undo did not restore the staged audio: %v", err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	database, err := db.Open(filepath.Join(lib, "Database2", "m.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	var title string
	if err := database.QueryRow("SELECT title FROM Track WHERE id=1").Scan(&title); err != nil || title != "Changed during download" {
		t.Fatalf("undo changed the earlier write: %q %v", title, err)
	}
	var count int
	if err := database.QueryRow("SELECT COUNT(*) FROM Track WHERE id=?", row.TrackID).Scan(&count); err != nil || count != 0 {
		t.Fatalf("undo left imported track %d in the collection: %d %v", row.TrackID, count, err)
	}
}

func TestMixPlanRejectsChangedSelectionBeforeDownloading(t *testing.T) {
	s, _ := testAPI(t)
	ctx := t.Context()
	calls := 0
	s.config.ToolRunner = func(_ context.Context, tool string, args ...string) ([]byte, error) {
		calls++
		if tool != "fetch-mix" || !slices.Contains(args, "--dry-run") {
			t.Fatalf("unexpected tool call %s %v", tool, args)
		}
		return []byte(`{"status":"preview","title":"Mix","tracks":[{"index":1,"artist":"Artist","title":"Opening"},{"index":2,"title":"ID ?"}]}`), nil
	}
	if _, _, err := s.RunOperation(ctx, "mix.inspect", json.RawMessage(`{"query":"Mix","with_plan":true,"auto_install":true}`)); err == nil || !strings.Contains(err.Error(), "auto_install") {
		t.Fatalf("unexpected auto-install result: %v", err)
	}
	preview, _, err := s.RunOperation(ctx, "mix.inspect", json.RawMessage(`{"query":"Mix","with_plan":true}`))
	if err != nil {
		t.Fatal(err)
	}
	token := preview.(mixPlanReport).PlanToken
	for _, tc := range []struct{ name, selection, want string }{
		{"changed query", `"query":"Another mix","tracks":[1]`, "query changed"},
		{"unidentified title", `"tracks":[2]`, "unidentified"},
		{"retry of unselected track", `"tracks":[1],"candidates":{"2":{"selection_token":"unused","candidate_url":"https://example.test/other"}}`, "retry source"},
		{"missing playlist", `"tracks":[1],"to_playlist":"99999"`, "playlist no longer exists"},
		{"unknown placement", `"owned":{"3":1},"to_playlist":"1"`, "placement is missing"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			input := json.RawMessage(fmt.Sprintf(`{"plan_token":%q,"import":true,%s}`, token, tc.selection))
			_, id, err := s.RunOperation(ctx, "mix.fetch", input)
			if id != "" || progress.ErrorCode(err) != "mix_plan_selection_invalid" || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("history %q, error %v", id, err)
			}
		})
	}
	if calls != 1 {
		t.Fatalf("expected only the initial preview, got %d tool calls", calls)
	}
}

func TestAnalysisOfReviewedMixIgnoresTracksThatWereNotImported(t *testing.T) {
	s, _ := testAPI(t)
	report := &acquisition.ReviewedMixReport{Tracks: []acquisition.MixDownloadResult{
		{Status: "collection", TrackID: 1}, {Status: "staged"}, {Status: "failed"},
	}}
	// An invalid range is only an error when the mix actually needs analysis.
	if err := s.analyzeReviewedMix(t.Context(), "1-2", report); err != nil {
		t.Fatalf("analyzed a mix without imports: %v", err)
	}
	report.Tracks[0].Status = "imported"
	if err := s.analyzeReviewedMix(t.Context(), "1-2", report); err == nil || !strings.Contains(err.Error(), "range") {
		t.Fatalf("expected invalid range for imported track, got %v", err)
	}
}
