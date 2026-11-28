package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/alexgorbatchev/engine-cli/internal/history"
	"github.com/alexgorbatchev/engine-cli/internal/systemcheck"
	"github.com/alexgorbatchev/engine-cli/internal/track"
)

func TestTagEditReviewsAsAReadAndWritesTheReviewOnce(t *testing.T) {
	s, lib := testAPI(t)
	ctx := context.Background()
	path := filepath.Join(lib, "song.mp3")
	if err := os.WriteFile(path, []byte("original"), 0o644); err != nil {
		t.Fatal(err)
	}
	s.config.ToolRunner = func(_ context.Context, tool string, args ...string) ([]byte, error) {
		switch tool {
		case "ffmpeg":
			return []byte("SHA256=same"), nil
		case "ffprobe":
			return []byte(`{"format":{"tags":{"title":"After"}},"streams":[{"codec_type":"audio","codec_name":"mp3"}]}`), nil
		}
		if slices.Contains(args, "inspect") {
			return []byte(`{"status":"success","results":[{"status":"success","inspection":{"title":"Before","artist":"Artist"}}]}`), nil
		}
		output := filepath.Join(args[slices.Index(args, "--out-dir")+1], "tagged.mp3")
		if err := os.WriteFile(output, []byte("tagged"), 0o600); err != nil {
			t.Fatal(err)
		}
		return json.Marshal(map[string]any{"status": "success", "results": []map[string]any{{"status": "success", "output_file": output}}})
	}
	guarded := 0
	s.config.CheckSystem = func(context.Context, []string) (*systemcheck.Report, error) {
		guarded++
		return &systemcheck.Report{Checks: map[string]systemcheck.Result{systemcheck.EngineDesktop: {Status: "ok", Running: new(false)}}}, nil
	}
	edits := `"edits":[{"identifier":"1","title":"After","artist":"Artist"}]`
	review, id, err := s.RunOperation(ctx, "track.tags.edit", json.RawMessage(`{`+edits+`,"dry_run":true}`))
	if err != nil || id != "" || guarded != 0 {
		t.Fatalf("review %v history %q guard calls %d", err, id, guarded)
	}
	plan := review.(*track.TagEditPlan)
	if plan.ChangedFields != 1 || plan.Files[0].Changes[0].After != "After" {
		t.Fatalf("plan %+v", plan)
	}
	_, id, err = s.RunOperation(ctx, "track.tags.edit", json.RawMessage(`{`+edits+`,"plan_token":"`+plan.PlanToken+`"}`))
	if err != nil || id == "" || guarded != 1 {
		t.Fatalf("write %v history %q guard calls %d", err, id, guarded)
	}
	title := func() string {
		value, err := s.database(ctx, func(d *sql.DB) (any, error) {
			var title string
			return title, d.QueryRow(`SELECT title FROM Track WHERE id=1`).Scan(&title)
		})
		if err != nil {
			t.Fatal(err)
		}
		return value.(string)
	}
	if data, _ := os.ReadFile(path); string(data) != "tagged" || title() != "Curated title" {
		t.Fatalf("file %q title %q", data, title())
	}
	// An Edit track info change made after a file tags write is not a conflict when undoing the file write.
	runAPIJob(t, s, "track.update", `{"identifier":"1","title":"Curated later"}`)
	undoPreview := undoReview(t, runAPIJob(t, s, "library.undo", reviewRequest(t, map[string]any{"id": id, "dry_run": true})))
	if len(undoPreview.Conflicts) != 0 || len(undoPreview.Files) != 1 || undoPreview.Files[0].Title != "Curated title" || len(undoPreview.Files[0].Fields) != 1 || undoPreview.Files[0].Fields[0] != (history.FieldChange{Field: "title", From: "After", To: "Before"}) {
		t.Fatalf("undo preview after track.update: %+v", undoPreview)
	}
	if _, err := history.Undo(ctx, lib, id, history.UndoOptions{}); err != nil {
		t.Fatal(err)
	}
	if data, _ := os.ReadFile(path); string(data) != "original" || title() != "Curated later" {
		t.Fatalf("undo file %q title %q", data, title())
	}
	runAPIJob(t, s, "track.update", `{"identifier":"1","title":"Curated title"}`)
	if _, _, err := s.RunOperation(ctx, "track.tags.edit", json.RawMessage(`{"edits":[]}`)); err == nil {
		t.Fatal("accepted an empty edit")
	}
	// Taking the file's title into track info is the same reviewed write, and one undo restores it.
	takes := `"edits":[{"identifier":"1","take":["title"]}]`
	review, _, err = s.RunOperation(ctx, "track.tags.edit", json.RawMessage(`{`+takes+`,"dry_run":true}`))
	if err != nil {
		t.Fatal(err)
	}
	plan = review.(*track.TagEditPlan)
	if plan.ChangedTracks != 1 || plan.Files[0].TrackChanges[0] != (track.TagChange{Field: "title", Before: "Curated title", After: "Before"}) {
		t.Fatalf("take plan %+v", plan)
	}
	_, id, err = s.RunOperation(ctx, "track.tags.edit", json.RawMessage(`{`+takes+`,"plan_token":"`+plan.PlanToken+`"}`))
	if err != nil || id == "" || title() != "Before" {
		t.Fatalf("take %v history %q title %q", err, id, title())
	}
	if data, _ := os.ReadFile(path); string(data) != "original" {
		t.Fatalf("taking a value wrote the file: %q", data)
	}
	if _, err := history.Undo(ctx, lib, id, history.UndoOptions{}); err != nil || title() != "Curated title" {
		t.Fatalf("undo take %v title %q", err, title())
	}
}

func TestTagEditUndoReviewReportsFileTagValuesAndIgnoresLaterTrackInfo(t *testing.T) {
	s, lib := testAPI(t)
	ctx := context.Background()
	path := filepath.Join(lib, "song.mp3")
	if err := os.WriteFile(path, []byte("original-bytes"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := s.database(ctx, func(d *sql.DB) (any, error) {
		return d.ExecContext(ctx, `UPDATE Track SET fileBytes=? WHERE id=1`, len("original-bytes"))
	}); err != nil {
		t.Fatal(err)
	}
	currentTags := map[string]string{"title": "Before", "artist": "Artist", "genre": "House", "date": "2020", "comment": ""}
	writeVersion := 0
	s.config.ToolRunner = func(_ context.Context, tool string, args ...string) ([]byte, error) {
		switch tool {
		case "ffmpeg":
			return []byte("SHA256=same"), nil
		case "ffprobe":
			probePath := args[len(args)-1]
			data, err := os.ReadFile(probePath)
			if err != nil {
				return nil, err
			}
			tags := map[string]string{"title": "Before", "artist": "Artist", "genre": "House", "date": "2020", "comment": ""}
			switch string(data) {
			case "tagged-first-v1":
				tags["title"], tags["genre"], tags["date"] = "First", "Techno", "2021"
			case "tagged-second-v2-longer":
				tags["title"], tags["genre"], tags["date"], tags["comment"] = "Second", "Acid", "2021", "peak"
			case "external-edit-bytes":
				tags["title"], tags["genre"], tags["date"], tags["comment"] = "External", "Ambient", "2024", "outside"
			}
			return json.Marshal(map[string]any{
				"format":  map[string]any{"tags": tags},
				"streams": []map[string]any{{"codec_type": "audio", "codec_name": "mp3"}},
			})
		}
		if slices.Contains(args, "inspect") {
			return json.Marshal(map[string]any{
				"status": "success",
				"results": []map[string]any{{
					"status":     "success",
					"inspection": currentTags,
				}},
			})
		}
		writeVersion++
		payload := "tagged-first-v1"
		if writeVersion == 2 {
			payload = "tagged-second-v2-longer"
		}
		output := filepath.Join(args[slices.Index(args, "--out-dir")+1], "tagged.mp3")
		if err := os.WriteFile(output, []byte(payload), 0o600); err != nil {
			t.Fatal(err)
		}
		return json.Marshal(map[string]any{"status": "success", "results": []map[string]any{{"status": "success", "output_file": output}}})
	}

	applyEdit := func(editsJSON string) string {
		t.Helper()
		review, _, err := s.RunOperation(ctx, "track.tags.edit", json.RawMessage(`{"edits":`+editsJSON+`,"dry_run":true}`))
		if err != nil {
			t.Fatal(err)
		}
		plan := review.(*track.TagEditPlan)
		_, id, err := s.RunOperation(ctx, "track.tags.edit", json.RawMessage(`{"edits":`+editsJSON+`,"plan_token":"`+plan.PlanToken+`"}`))
		if err != nil || id == "" {
			t.Fatalf("apply %s: %v %q", editsJSON, err, id)
		}
		return id
	}

	firstID := applyEdit(`[{"identifier":"1","title":"First","genre":"Techno","date":"2021"}]`)
	currentTags["title"], currentTags["genre"], currentTags["date"] = "First", "Techno", "2021"

	// An intervening Edit track info change must not conflict with undoing a file tags write.
	runAPIJob(t, s, "track.update", `{"identifier":"1","title":"Library title","genre":"Breaks"}`)

	// A second file tags write to the same file creates a real file conflict with named later and restored values.
	secondID := applyEdit(`[{"identifier":"1","title":"Second","genre":"Acid","comment":"peak"}]`)
	currentTags["title"], currentTags["genre"], currentTags["comment"] = "Second", "Acid", "peak"

	review := undoReview(t, runAPIJob(t, s, "library.undo", reviewRequest(t, map[string]any{"id": firstID, "dry_run": true})))
	if len(review.Conflicts) != 1 || review.Blocked {
		t.Fatalf("expected exactly one file conflict, got %+v", review.Conflicts)
	}
	c := review.Conflicts[0]
	if c.Kind != "file" || c.TrackID != 1 || c.Title != "Curated title" || c.Later == nil || c.Later.ID != secondID || c.Later.Operation != "track.tags.edit" {
		t.Fatalf("file conflict header=%+v", c)
	}
	wantFields := []history.FieldChange{
		{Field: "title", From: "First", To: "Second"},
		{Field: "genre", From: "Techno", To: "Acid"},
		{Field: "comment", From: "", To: "peak"},
	}
	if !slices.Equal(c.Fields, wantFields) {
		t.Fatalf("conflict fields=%+v want %+v", c.Fields, wantFields)
	}
	wantRestores := []history.FieldChange{
		{Field: "title", From: "Second", To: "Before"},
		{Field: "genre", From: "Acid", To: "House"},
		{Field: "date", From: "2021", To: "2020"},
		{Field: "comment", From: "peak", To: ""},
	}
	if !slices.Equal(c.Restores, wantRestores) {
		t.Fatalf("conflict restores=%+v want %+v", c.Restores, wantRestores)
	}

	// Forced Undo (Undo anyway...) restores the original file bytes and fileBytes while preserving Edit track info.
	undoneJob := runAPIJob(t, s, "library.undo", reviewRequest(t, map[string]any{"id": firstID, "force": true, "plan_token": review.PlanToken}))
	undoneID := historyIdentity(t, undoneJob)
	if data, _ := os.ReadFile(path); string(data) != "original-bytes" {
		t.Fatalf("forced undo file=%q", data)
	}
	var dbTitle, dbGenre string
	var dbBytes int64
	if _, err := s.database(ctx, func(d *sql.DB) (any, error) {
		return nil, d.QueryRow(`SELECT title, genre, fileBytes FROM Track WHERE id=1`).Scan(&dbTitle, &dbGenre, &dbBytes)
	}); err != nil {
		t.Fatal(err)
	}
	if dbTitle != "Library title" || dbGenre != "Breaks" || dbBytes != int64(len("original-bytes")) {
		t.Fatalf("forced undo track row=%q %q %d", dbTitle, dbGenre, dbBytes)
	}

	// The forced Undo recorded the values it restored, so the Redo review names
	// the later values Redo puts back, not the first write's.
	redoReview := undoReview(t, runAPIJob(t, s, "library.undo", reviewRequest(t, map[string]any{"id": undoneID, "dry_run": true})))
	wantRedo := []history.FieldChange{
		{Field: "title", From: "Before", To: "Second"},
		{Field: "genre", From: "House", To: "Acid"},
		{Field: "date", From: "2020", To: "2021"},
		{Field: "comment", From: "", To: "peak"},
	}
	if len(redoReview.Files) != 1 || !slices.Equal(redoReview.Files[0].Fields, wantRedo) || redoReview.Files[0].FieldsUnknown {
		t.Fatalf("redo review files=%+v want %+v", redoReview.Files, wantRedo)
	}

	// Redo puts the overwritten file bytes back while still keeping Edit track info.
	runAPIJob(t, s, "library.undo", reviewRequest(t, map[string]any{"id": undoneID}))
	if data, _ := os.ReadFile(path); string(data) != "tagged-second-v2-longer" {
		t.Fatalf("redo file=%q", data)
	}

	// An external modification outside Engine reports Later=nil and still extracts later and restored tag values from disk.
	if err := os.WriteFile(path, []byte("external-edit-bytes"), 0o644); err != nil {
		t.Fatal(err)
	}
	external := undoReview(t, runAPIJob(t, s, "library.undo", reviewRequest(t, map[string]any{"id": firstID, "dry_run": true})))
	if len(external.Conflicts) != 1 || external.Conflicts[0].Kind != "file" || external.Conflicts[0].Later != nil {
		t.Fatalf("external conflicts=%+v", external.Conflicts)
	}
	wantExtRestores := []history.FieldChange{
		{Field: "title", From: "External", To: "Before"},
		{Field: "genre", From: "Ambient", To: "House"},
		{Field: "date", From: "2024", To: "2020"},
		{Field: "comment", From: "outside", To: ""},
	}
	if !slices.Equal(external.Conflicts[0].Restores, wantExtRestores) {
		t.Fatalf("external restores=%+v want %+v", external.Conflicts[0].Restores, wantExtRestores)
	}
}
