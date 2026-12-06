package api

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/alexgorbatchev/engine-cli/internal/db"
)

func saveUndoTrack(t *testing.T, s *Server, body string) string {
	t.Helper()
	return historyIdentity(t, runAPIJob(t, s, "track.update", body))
}

func undoTestArtist(t *testing.T, lib string) string {
	t.Helper()
	database, err := db.Open(filepath.Join(lib, "Database2", "m.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	var artist string
	if err := database.QueryRowContext(context.Background(), "SELECT COALESCE(artist,'') FROM Track WHERE id=1").Scan(&artist); err != nil {
		t.Fatal(err)
	}
	return artist
}

func TestGroupedUndoNamesAndWritesFinalArtist(t *testing.T) {
	s, lib := testAPI(t)
	original := undoTestArtist(t, lib)
	first := saveUndoTrack(t, s, `{"identifier":"1","artist":"B"}`)
	second := saveUndoTrack(t, s, `{"identifier":"1","artist":"C"}`)
	saveUndoTrack(t, s, `{"identifier":"1","artist":"D"}`)
	ids := []string{first, second}
	review := undoReview(t, runAPIJob(t, s, "library.undo", reviewRequest(t, map[string]any{"ids": ids, "dry_run": true})))
	if len(review.Conflicts) != 2 || undoTestArtist(t, lib) != "D" {
		t.Fatalf("unexpected grouped dry run: %+v", review)
	}
	for _, conflict := range review.Conflicts {
		if conflict.Restores == nil || len(*conflict.Restores) != 1 {
			t.Fatalf("expected one final restore, got %+v", conflict)
		}
		field := (*conflict.Restores)[0]
		if field.Field != "artist" || field.From != "D" || field.To != original {
			t.Fatalf("unexpected final restore: %+v", field)
		}
	}
	applied := runAPIJob(t, s, "library.undo", reviewRequest(t, map[string]any{"ids": ids, "plan_token": review.PlanToken, "force": true}))
	if got := undoTestArtist(t, lib); got != original {
		t.Fatalf("forced undo left %q, want %q", got, original)
	}
	runAPIJob(t, s, "library.undo", undoRequestBody(t, historyIdentity(t, applied), false, false))
	if got := undoTestArtist(t, lib); got != "D" {
		t.Fatalf("redo left %q, want D", got)
	}
}

func TestReviewedUndoKeepsSameArtistFromSelectiveUndos(t *testing.T) {
	s, lib := testAPI(t)
	first := saveUndoTrack(t, s, `{"identifier":"1","artist":"B"}`)
	for _, fields := range []string{`{"identifier":"1","artist":"C","comment":"x"}`, `{"identifier":"1","artist":"B","comment":"y"}`} {
		later := saveUndoTrack(t, s, fields)
		review := undoReview(t, runAPIJob(t, s, "library.undo", undoRequestBody(t, later, false, true)))
		if len(review.Changes) != 1 {
			t.Fatalf("unexpected review: %+v", review)
		}
		exclude := []string{review.Changes[0].Entity + "#artist"}
		review = undoReview(t, runAPIJob(t, s, "library.undo", reviewRequest(t, map[string]any{"id": later, "exclude": exclude, "dry_run": true})))
		runAPIJob(t, s, "library.undo", reviewRequest(t, map[string]any{"id": later, "exclude": exclude, "plan_token": review.PlanToken}))
	}
	if artist := undoTestArtist(t, lib); artist != "B" {
		t.Fatalf("selective undos left %q, want B", artist)
	}
	review := undoReview(t, runAPIJob(t, s, "library.undo", undoRequestBody(t, first, false, true)))
	if len(review.Conflicts) != 1 || len(review.Conflicts[0].Fields) != 1 {
		t.Fatalf("expected one conflict on the later-owned Artist, got %+v", review)
	}
	field := review.Conflicts[0].Fields[0]
	if field.Field != "artist" || field.From != "B" || field.To != "B" {
		t.Fatalf("expected the later-owned same Artist, got %+v", field)
	}
	expectUndoCode(t, s, undoRequestBody(t, first, false, false), "undo_conflict")
	runAPIJob(t, s, "library.undo", reviewRequest(t, map[string]any{"id": first, "plan_token": review.PlanToken}))
	if artist := undoTestArtist(t, lib); artist != "B" {
		t.Fatalf("reviewed undo restored %q over later Artist B", artist)
	}
}

func TestUndoAttributesConflictToTheArtistSave(t *testing.T) {
	s, lib := testAPI(t)
	first := saveUndoTrack(t, s, `{"identifier":"1","artist":"B"}`)
	artist := saveUndoTrack(t, s, `{"identifier":"1","artist":"C"}`)
	saveUndoTrack(t, s, `{"identifier":"1","comment":"unrelated"}`)
	review := undoReview(t, runAPIJob(t, s, "library.undo", undoRequestBody(t, first, false, true)))
	if len(review.Conflicts) != 1 {
		t.Fatalf("unexpected conflicts: %+v", review.Conflicts)
	}
	conflict := review.Conflicts[0]
	if conflict.Later == nil || conflict.Later.ID != artist || len(conflict.Fields) != 1 || conflict.Fields[0].Field != "artist" {
		t.Fatalf("Artist conflict attributed to another save: %+v", conflict)
	}
	if got := undoTestArtist(t, lib); got != "C" {
		t.Fatalf("reading the review changed Artist to %q", got)
	}
}

func TestGroupedUndoKeepsArtistFromAnUnselectedSave(t *testing.T) {
	s, lib := testAPI(t)
	first := saveUndoTrack(t, s, `{"identifier":"1","artist":"B"}`)
	middle := saveUndoTrack(t, s, `{"identifier":"1","artist":"C"}`)
	last := saveUndoTrack(t, s, `{"identifier":"1","artist":"D"}`)
	ids := []string{first, last}
	review := undoReview(t, runAPIJob(t, s, "library.undo", reviewRequest(t, map[string]any{"ids": ids, "dry_run": true})))
	if len(review.Conflicts) != 1 || review.Conflicts[0].Later == nil || review.Conflicts[0].Later.ID != middle {
		t.Fatalf("undo review did not protect the unselected intermediate save: %+v", review.Conflicts)
	}
	runAPIJob(t, s, "library.undo", reviewRequest(t, map[string]any{"ids": ids, "plan_token": review.PlanToken}))
	if got := undoTestArtist(t, lib); got != "C" {
		t.Fatalf("reviewed undo left %q, want the unselected Artist C", got)
	}
}
