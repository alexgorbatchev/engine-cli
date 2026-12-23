package api

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/alexgorbatchev/engine-cli/internal/acquire"
	"github.com/alexgorbatchev/engine-cli/internal/artwork"
	"github.com/alexgorbatchev/engine-cli/internal/history"
	"github.com/alexgorbatchev/engine-cli/internal/progress"
	"github.com/alexgorbatchev/engine-cli/internal/systemcheck"
	"github.com/alexgorbatchev/engine-cli/internal/track"
)

func testSquareJPEG(t *testing.T, size int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, size, size))
	for y := 0; y < size; y++ {
		for x := 0; x < size; x++ {
			img.Set(x, y, color.RGBA{R: 20, G: 180, B: 90, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 85}); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func testRectPNG(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.Set(x, y, color.RGBA{R: 180, G: 40, B: 60, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func desktopRunningReport(running bool) func(context.Context, []string) (*systemcheck.Report, error) {
	return func(context.Context, []string) (*systemcheck.Report, error) {
		return &systemcheck.Report{
			Checks: map[string]systemcheck.Result{
				systemcheck.EngineDesktop: {Status: "ok", Running: new(running)},
			},
		}, nil
	}
}

func TestFileTagsLoosePathsLookupProbeCoversAndFilesScopeUndo(t *testing.T) {
	s, lib := testAPI(t)
	ctx := context.Background()

	// Create loose file outside collection and a collection file inside lib.
	looseDir := t.TempDir()
	loosePath := filepath.Join(looseDir, "loose.flac")
	if err := os.WriteFile(loosePath, []byte("original-loose"), 0o644); err != nil {
		t.Fatal(err)
	}
	colPath := filepath.Join(lib, "song.mp3")
	if err := os.WriteFile(colPath, []byte("original-col"), 0o644); err != nil {
		t.Fatal(err)
	}
	coverPath := filepath.Join(lib, "cover.png")
	if err := os.WriteFile(coverPath, testRectPNG(t, 160, 90), 0o644); err != nil {
		t.Fatal(err)
	}

	unknownPath, unansweredPath := filepath.Join(looseDir, "unknown.flac"), filepath.Join(looseDir, "unanswered.flac")
	unidentified := map[string]string{unknownPath: acquire.LookupNoMatch, unansweredPath: acquire.LookupFailed}

	s.config.ToolRunner = func(_ context.Context, tool string, args ...string) ([]byte, error) {
		switch tool {
		case "ffmpeg":
			if slices.Contains(args, "image2pipe") {
				// Return matching dimensions for 1400, 256, or original keep.
				for _, a := range args {
					if a == "crop=min(iw\\,ih):min(iw\\,ih),scale=256:256" || a == "scale=256:256:force_original_aspect_ratio=decrease,pad=256:256:(ow-iw)/2:(oh-ih)/2" {
						return testSquareJPEG(t, 256), nil
					}
					if a == "crop=min(iw\\,ih):min(iw\\,ih),scale=1400:1400" || a == "scale=1400:1400:force_original_aspect_ratio=decrease,pad=1400:1400:(ow-iw)/2:(oh-ih)/2" {
						return testSquareJPEG(t, 1400), nil
					}
				}
				return testSquareJPEG(t, 160), nil
			}
			return []byte("SHA256=same"), nil
		case "ffprobe":
			codec := "flac"
			if filepath.Ext(args[len(args)-1]) == ".mp3" {
				codec = "mp3"
			}
			return []byte(`{"format":{"tags":{"title":"After"}},"streams":[{"codec_type":"audio","codec_name":"` + codec + `"}]}`), nil
		}
		if slices.Contains(args, "--version") {
			return []byte("1.4.0\n"), nil
		}
		if slices.Contains(args, "inspect") {
			if _, err := os.Stat(args[len(args)-1]); err != nil {
				return nil, err
			}
			return []byte(`{"status":"success","results":[{"status":"success","inspection":{"title":"Before","artist":"Artist","raw_tags":{"publisher":"Kompakt","composer":"J. Doe","remixer":"Dub","track":"4","album_artist":"VA"}}}]}`), nil
		}
		if slices.Contains(args, "--dry-run") {
			if outcome, ok := unidentified[args[len(args)-1]]; ok {
				return []byte(`{"status":"success","results":[{"status":"success","dry_run":true,"metadata":{"title":"file name","source":"Filename Fallback","lookup":"` + outcome + `"}}]}`), nil
			}
			return []byte(`{"status":"success","results":[{"status":"success","dry_run":true,"metadata":{"title":"Looked Up","artist":"Artist","album":"EP","genre":"Techno","releaseDate":"2024","source":"MusicBrainz","lookup":"text"}}]}`), nil
		}
		outIdx := slices.Index(args, "--out-dir")
		ext := filepath.Ext(args[len(args)-1])
		output := filepath.Join(args[outIdx+1], "tagged"+ext)
		if err := os.WriteFile(output, []byte("tagged-bytes"), 0o600); err != nil {
			t.Fatal(err)
		}
		return json.Marshal(map[string]any{"status": "success", "results": []map[string]any{{"status": "success", "output_file": output}}})
	}

	// Desktop is running! Loose reads, lookups, loose tag writes, loose cover writes, and files-scope undo must all succeed.
	s.config.CheckSystem = desktopRunningReport(true)

	// 1. library.files lists audio & image files under lib.
	filesRes, _, err := s.RunOperation(ctx, "library.files", json.RawMessage(`{"kind":"audio"}`))
	if err != nil {
		t.Fatalf("library.files failed: %v", err)
	}
	listing := filesRes.(*track.FileListing)
	if len(listing.Files) != 1 || listing.Files[0].Name != "song.mp3" {
		t.Fatalf("unexpected library.files audio listing: %+v", listing.Files)
	}

	// 2. track.tags.inspect enriches raw_tags and collection ownership and classifies missing/dir/unsupported errors.
	inspectRes, _, err := s.RunOperation(ctx, "track.tags.inspect", json.RawMessage(`{"paths":[`+jsonString(t, colPath)+`,`+jsonString(t, filepath.Join(looseDir, "missing.mp3"))+`,`+jsonString(t, looseDir)+`]}`))
	if err != nil {
		t.Fatalf("track.tags.inspect batch failed: %v", err)
	}
	batch := inspectRes.(*MediaBatchResult)
	if batch.Status != "partial" || batch.Succeeded != 1 || batch.Failed != 2 {
		t.Fatalf("unexpected inspect batch status: %+v", batch)
	}
	inspected := batch.Results[0]["result"].(*acquire.TagResult).Results[0].Inspection
	if inspected.Label != "Kompakt" || inspected.Composer != "J. Doe" || inspected.Remixer != "Dub" || inspected.TrackID != 1 {
		t.Fatalf("expected enriched raw_tags + collection track_id, got %+v", inspected)
	}
	if batch.Results[1]["error_code"] != "file_not_found" || batch.Results[2]["error_code"] != "path_is_directory" {
		t.Fatalf("expected classified error codes, got %+v %+v", batch.Results[1], batch.Results[2])
	}

	// 3. track.tags.lookup is a read-only online lookup (works while Desktop runs, writes nothing).
	lookupRes, lookupHist, err := s.RunOperation(ctx, "track.tags.lookup", json.RawMessage(`{"paths":[`+jsonString(t, loosePath)+`,`+jsonString(t, unknownPath)+`,`+jsonString(t, unansweredPath)+`]}`))
	if err != nil || lookupHist != "" {
		t.Fatalf("track.tags.lookup failed: %v hist=%q", err, lookupHist)
	}
	lookupBatch := lookupRes.(*MediaBatchResult)
	if lookupBatch.Succeeded != 3 {
		t.Fatalf("unexpected lookup batch: %+v", lookupBatch)
	}
	looked := func(index int) acquire.TagMetadata {
		return *lookupBatch.Results[index]["result"].(*acquire.TagResult).Results[0].Metadata
	}
	if match := looked(0); match.Lookup != acquire.LookupText || match.Title != "Looked Up" {
		t.Fatalf("a match must keep its values and how it was found: %+v", match)
	}
	// Values from the file name are not suggestions, so a file no service identified reports only its outcome.
	for index, outcome := range map[int]string{1: acquire.LookupNoMatch, 2: acquire.LookupFailed} {
		if got := looked(index); got != (acquire.TagMetadata{Lookup: outcome}) {
			t.Fatalf("unidentified file: got %+v, want only %q", got, outcome)
		}
	}
	single, _, err := s.RunOperation(ctx, "track.tags.lookup", json.RawMessage(`{"path":`+jsonString(t, unknownPath)+`}`))
	if err != nil || *single.(*acquire.TagResult).Results[0].Metadata != (acquire.TagMetadata{Lookup: acquire.LookupNoMatch}) {
		t.Fatalf("single unidentified file: %+v, %v", single, err)
	}

	// 4. track.tags.edit on a loose file succeeds while Desktop runs, with IncludesCollection=false and ScopeFiles history.
	looseEditReq := `{"edits":[{"path":` + jsonString(t, loosePath) + `,"title":"New Loose Title"}],"dry_run":true}`
	planAny, _, err := s.RunOperation(ctx, "track.tags.edit", json.RawMessage(looseEditReq))
	if err != nil {
		t.Fatalf("loose preview failed: %v", err)
	}
	plan := planAny.(*track.TagEditPlan)
	if plan.IncludesCollection || !plan.CanApply || plan.ChangedFiles != 1 {
		t.Fatalf("unexpected loose plan: %+v", plan)
	}
	applyReq := `{"edits":[{"path":` + jsonString(t, loosePath) + `,"title":"New Loose Title"}],"plan_token":` + jsonString(t, plan.PlanToken) + `}`
	_, histID, err := s.RunOperation(ctx, "track.tags.edit", json.RawMessage(applyReq))
	if err != nil || histID == "" {
		t.Fatalf("loose write failed while Desktop running: %v hist=%q", err, histID)
	}
	if got, _ := os.ReadFile(loosePath); string(got) != "tagged-bytes" {
		t.Fatalf("expected loose file rewritten in place, got %q", got)
	}

	// 5. library.undo review reports scope:"files" and apply succeeds while Desktop is running!
	undoReviewAny, _, err := s.RunOperation(ctx, "library.undo", json.RawMessage(`{"id":`+jsonString(t, histID)+`,"dry_run":true}`))
	if err != nil {
		t.Fatalf("files-scope undo review failed: %v", err)
	}
	undoRev := undoReviewAny.(*history.UndoReview)
	if undoRev.Scope != history.ScopeFiles {
		t.Fatalf("expected ScopeFiles on undo review, got %q", undoRev.Scope)
	}
	if _, _, err := s.RunOperation(ctx, "library.undo", json.RawMessage(`{"id":`+jsonString(t, histID)+`,"plan_token":`+jsonString(t, undoRev.PlanToken)+`}`)); err != nil {
		t.Fatalf("files-scope undo should succeed while Desktop runs, got %v", err)
	}
	if got, _ := os.ReadFile(loosePath); string(got) != "original-loose" {
		t.Fatalf("expected loose file restored by undo, got %q", got)
	}

	// 6. track.tags.edit on a collection path detects IncludesCollection=true and refuses write while Desktop runs!
	colEditPreview := `{"edits":[{"path":` + jsonString(t, colPath) + `,"title":"New Col Title"}],"dry_run":true}`
	colPlanAny, _, err := s.RunOperation(ctx, "track.tags.edit", json.RawMessage(colEditPreview))
	if err != nil {
		t.Fatalf("collection path preview failed: %v", err)
	}
	colPlan := colPlanAny.(*track.TagEditPlan)
	if !colPlan.IncludesCollection || colPlan.Files[0].TrackID != 1 {
		t.Fatalf("expected IncludesCollection=true and TrackID=1, got %+v", colPlan)
	}
	colApply := `{"edits":[{"path":` + jsonString(t, colPath) + `,"title":"New Col Title"}],"plan_token":` + jsonString(t, colPlan.PlanToken) + `}`
	if _, _, err := s.RunOperation(ctx, "track.tags.edit", json.RawMessage(colApply)); progress.ErrorCode(err) != "engine_desktop_running" {
		t.Fatalf("expected engine_desktop_running for collection path write, got %v (%q)", err, progress.ErrorCode(err))
	}

	// 7. track.artwork.probe reads cover dimensions/thumbnail and classifies missing image as artwork_not_found.
	probeAny, _, err := s.RunOperation(ctx, "track.artwork.probe", json.RawMessage(`{"path":`+jsonString(t, coverPath)+`}`))
	if err != nil {
		t.Fatalf("track.artwork.probe failed: %v", err)
	}
	probe := probeAny.(*artwork.ImageProbe)
	if probe.Width != 160 || probe.Height != 90 || probe.IsSquare {
		t.Fatalf("unexpected probe: %+v", probe)
	}
	if _, _, err := s.RunOperation(ctx, "track.artwork.probe", json.RawMessage(`{"path":`+jsonString(t, filepath.Join(lib, "missing.png"))+`}`)); progress.ErrorCode(err) != "artwork_not_found" {
		t.Fatalf("expected artwork_not_found, got %v", err)
	}

	// 8. track.artwork.write on loose paths with artwork_path & shape="pad" succeeds while Desktop runs!
	coverPreviewReq := `{"paths":[` + jsonString(t, loosePath) + `],"artwork_path":` + jsonString(t, coverPath) + `,"shape":"pad","dry_run":true}`
	coverPlanAny, _, err := s.RunOperation(ctx, track.FileCoverOperation, json.RawMessage(coverPreviewReq))
	if err != nil {
		t.Fatalf("loose cover preview failed: %v", err)
	}
	coverPlan := coverPlanAny.(*track.FileCoverPlan)
	if coverPlan.IncludesCollection || !coverPlan.CanApply || coverPlan.ResultWidth != 1400 || coverPlan.ResultHeight != 1400 {
		t.Fatalf("unexpected loose cover plan: %+v", coverPlan)
	}
	_, coverHist, err := s.RunOperation(ctx, track.FileCoverOperation, json.RawMessage(`{"plan_token":`+jsonString(t, coverPlan.PlanToken)+`}`))
	if err != nil || coverHist == "" {
		t.Fatalf("loose cover write failed while Desktop running: %v", err)
	}

	// 9. Collection-scope undo still refuses while Desktop is running!
	s.config.CheckSystem = desktopRunningReport(false)
	_, colHist, err := s.RunOperation(ctx, "track.tags.edit", json.RawMessage(colApply))
	if err != nil || colHist == "" {
		t.Fatalf("collection write should succeed when Desktop closed: %v", err)
	}
	s.config.CheckSystem = desktopRunningReport(true)
	if _, _, err := s.RunOperation(ctx, "library.undo", json.RawMessage(`{"id":`+jsonString(t, colHist)+`}`)); progress.ErrorCode(err) != "engine_desktop_running" {
		t.Fatalf("expected engine_desktop_running for collection-scope undo, got %v (%q)", err, progress.ErrorCode(err))
	}
}

func jsonString(t *testing.T, v string) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
