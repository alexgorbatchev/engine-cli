package state

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"
)

func TestSyncRunsPersistAndFilter(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "state.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.RecordSyncRun(ctx, SyncRun{}); err == nil {
		t.Fatal("expected error for empty sync run id")
	}
	src := filepath.Join(t.TempDir(), "Home")
	dstA := filepath.Join(t.TempDir(), "USB_A")
	dstB := filepath.Join(t.TempDir(), "USB_B")
	if err := s.RecordSyncRun(ctx, SyncRun{
		ID:                  "run-1",
		SourcePath:          src,
		SourceInstance:      "inst-src",
		DestinationPath:     dstA,
		DestinationInstance: "inst-a",
		CreatedAt:           "2026-12-01T10:00:00Z",
		CompletedAt:         "2026-12-01T10:01:00Z",
		Outcome:             "succeeded",
		OperationID:         "op-1",
		Mirror:              false,
		ScopeRoot:           true,
		Summary:             json.RawMessage(`{"tracks_added":12}`),
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordSyncRun(ctx, SyncRun{
		ID:                  "run-2",
		SourcePath:          src,
		SourceInstance:      "inst-src",
		DestinationPath:     dstB,
		DestinationInstance: "inst-b",
		CreatedAt:           "2026-12-02T10:00:00Z",
		CompletedAt:         "2026-12-02T10:01:00Z",
		Outcome:             "failed",
		ErrorCode:           "sync_conflicts",
		Mirror:              true,
		ScopeRoot:           false,
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	all, err := s.ListSyncRuns(ctx, SyncRunFilter{})
	if err != nil || len(all) != 2 {
		t.Fatalf("all=%+v err=%v", all, err)
	}
	if all[0].ID != "run-2" || !all[0].Mirror || all[0].ScopeRoot || all[0].ErrorCode != "sync_conflicts" {
		t.Fatalf("unexpected newest run: %+v", all[0])
	}
	if all[1].ID != "run-1" || string(all[1].Summary) != `{"tracks_added":12}` {
		t.Fatalf("unexpected older run: %+v", all[1])
	}
	filtered, err := s.ListSyncRuns(ctx, SyncRunFilter{Source: "inst-src", Destination: dstA, Limit: 10})
	if err != nil || len(filtered) != 1 || filtered[0].ID != "run-1" {
		t.Fatalf("filtered=%+v err=%v", filtered, err)
	}
}
