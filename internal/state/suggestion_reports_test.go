package state

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"testing"
)

func TestSuggestionReportsLifecycle(t *testing.T) {
	ctx := context.Background()
	store, err := Open("")
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	if err := store.SaveSuggestionReport(ctx, SuggestionReport{LibraryPath: "/lib"}); err == nil {
		t.Fatal("accepted missing id")
	}
	if err := store.SaveSuggestionReport(ctx, SuggestionReport{ID: "r1"}); err == nil {
		t.Fatal("accepted missing library")
	}

	report := SuggestionReport{
		ID:                 "rep-1",
		LibraryPath:        "/music/lib",
		ScopeLabel:         "Club Sets",
		ScopeKind:          "playlists",
		Harness:            "codex",
		Model:              "gpt-5.4",
		Effort:             "low",
		Thinking:           "auto",
		Rules:              json.RawMessage(`{"fix_case":true}`),
		Status:             "partial",
		ErrorCode:          "timeout",
		Error:              "Timed out",
		RequestedTrackIDs:  []int64{1, 2, 3},
		UnfinishedTrackIDs: []int64{3},
		Processed:          2,
		Total:              3,
		ProposalCount:      1,
		Items:              json.RawMessage(`[{"id":1}]`),
	}
	if err := store.SaveSuggestionReport(ctx, report); err != nil {
		t.Fatal(err)
	}
	list, err := store.ListSuggestionReports(ctx, "/music/lib", 0)
	if err != nil || len(list) != 1 || list[0].ID != "rep-1" || list[0].UnfinishedCount != 1 || list[0].ProposalCount != 1 {
		t.Fatalf("unexpected list: %+v %v", list, err)
	}
	got, err := store.GetSuggestionReport(ctx, "/music/lib", "rep-1")
	if err != nil || got.ScopeLabel != "Club Sets" || len(got.RequestedTrackIDs) != 3 || len(got.UnfinishedTrackIDs) != 1 || string(got.Rules) != `{"fix_case":true}` {
		t.Fatalf("unexpected get: %+v %v", got, err)
	}
	report.Status = "completed"
	report.UnfinishedTrackIDs = nil
	report.Processed = 3
	if err := store.SaveSuggestionReport(ctx, report); err != nil {
		t.Fatal(err)
	}
	got, err = store.GetSuggestionReport(ctx, "/music/lib", "rep-1")
	if err != nil || got.Status != "completed" || len(got.UnfinishedTrackIDs) != 0 {
		t.Fatalf("expected updated report: %+v %v", got, err)
	}
	if err := store.DismissSuggestionReport(ctx, "/music/lib", "rep-1"); err != nil {
		t.Fatal(err)
	}
	list, err = store.ListSuggestionReports(ctx, "/music/lib", 10)
	if err != nil || len(list) != 0 {
		t.Fatalf("dismissed report still listed: %+v %v", list, err)
	}
	if err := store.DismissSuggestionReport(ctx, "/music/lib", "missing"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("expected ErrNoRows for missing dismiss, got %v", err)
	}
	if _, err := store.GetSuggestionReport(ctx, "/music/lib", "missing"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("expected ErrNoRows for missing get, got %v", err)
	}

	// Default scope_kind/status, over-limit clamping, and malformed stored JSON fallback.
	if err := store.SaveSuggestionReport(ctx, SuggestionReport{
		ID:          "rep-defaults",
		LibraryPath: "/music/lib",
	}); err != nil {
		t.Fatal(err)
	}
	list, err = store.ListSuggestionReports(ctx, "/music/lib", maxSuggestionReports+50)
	if err != nil || len(list) != 1 || list[0].ScopeKind != "tracks" || list[0].Status != "running" {
		t.Fatalf("unexpected default report: %+v %v", list, err)
	}
	if _, err := store.database.ExecContext(ctx, `UPDATE suggestion_reports SET requested_track_ids_json='bad', unfinished_track_ids_json='bad' WHERE id='rep-defaults'`); err != nil {
		t.Fatal(err)
	}
	got, err = store.GetSuggestionReport(ctx, "/music/lib", "rep-defaults")
	if err != nil || len(got.RequestedTrackIDs) != 0 || len(got.UnfinishedTrackIDs) != 0 {
		t.Fatalf("expected empty slices on malformed json: %+v %v", got, err)
	}

	// Closed database surfaces errors cleanly.
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	if err := store.SaveSuggestionReport(ctx, SuggestionReport{ID: "x", LibraryPath: "/music/lib"}); err == nil {
		t.Fatal("expected error saving on closed store")
	}
	if _, err := store.ListSuggestionReports(ctx, "/music/lib", 5); err == nil {
		t.Fatal("expected error listing on closed store")
	}
	if _, err := store.GetSuggestionReport(ctx, "/music/lib", "rep-defaults"); err == nil {
		t.Fatal("expected error getting on closed store")
	}
	if err := store.DismissSuggestionReport(ctx, "/music/lib", "rep-defaults"); err == nil {
		t.Fatal("expected error dismissing on closed store")
	}
}
