package duplicate

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/alexgorbatchev/engine-cli/internal/colors"
	"github.com/alexgorbatchev/engine-cli/internal/db"
	"github.com/alexgorbatchev/engine-cli/internal/db/dbtest"
	"github.com/alexgorbatchev/engine-cli/internal/history"
	"github.com/alexgorbatchev/engine-cli/internal/identity"
	"github.com/alexgorbatchev/engine-cli/internal/progress"
)

func TestRecommendBestCopyRuleChain(t *testing.T) {
	plays := func(n int) *int { return &n }

	t.Run("lossless beats lossy", func(t *testing.T) {
		id, reason, code := recommendBestCopy([]Track{
			{ID: 1, FileType: "mp3", Bitrate: 320, Length: 240},
			{ID: 2, FileType: "flac", Bitrate: 900, Length: 240},
		})
		if id == nil || *id != 2 || code != "lossless" || reason == "" {
			t.Fatalf("got id=%v code=%q reason=%q", id, code, reason)
		}
	})

	t.Run("higher bitrate beats lower bitrate", func(t *testing.T) {
		id, reason, code := recommendBestCopy([]Track{
			{ID: 1, FileType: "mp3", Bitrate: 128, Length: 240},
			{ID: 2, FileType: "mp3", Bitrate: 320, Length: 240},
		})
		if id == nil || *id != 2 || code != "bitrate" || reason == "" {
			t.Fatalf("got id=%v code=%q reason=%q", id, code, reason)
		}
	})

	t.Run("longer duration wins beyond tolerance", func(t *testing.T) {
		id, reason, code := recommendBestCopy([]Track{
			{ID: 1, FileType: "mp3", Bitrate: 320, Length: 180},
			{ID: 2, FileType: "mp3", Bitrate: 320, Length: 300},
		})
		if id == nil || *id != 2 || code != "length" || reason == "" {
			t.Fatalf("got id=%v code=%q reason=%q", id, code, reason)
		}
	})

	t.Run("saved timing beats untimed", func(t *testing.T) {
		id, reason, code := recommendBestCopy([]Track{
			{ID: 1, FileType: "mp3", Bitrate: 320, Length: 240},
			{ID: 2, FileType: "mp3", Bitrate: 320, Length: 240, HasCues: true, CueCount: 3, HasGrid: true},
		})
		if id == nil || *id != 2 || code != "timing" || reason == "" {
			t.Fatalf("got id=%v code=%q reason=%q", id, code, reason)
		}
	})

	t.Run("higher rating wins", func(t *testing.T) {
		id, reason, code := recommendBestCopy([]Track{
			{ID: 1, FileType: "mp3", Bitrate: 320, Length: 240, RatingStars: 2},
			{ID: 2, FileType: "mp3", Bitrate: 320, Length: 240, RatingStars: 5},
		})
		if id == nil || *id != 2 || code != "rating" || reason == "" {
			t.Fatalf("got id=%v code=%q reason=%q", id, code, reason)
		}
	})

	t.Run("more playlists wins", func(t *testing.T) {
		id, reason, code := recommendBestCopy([]Track{
			{ID: 1, FileType: "mp3", Bitrate: 320, Length: 240, Playlists: []string{"A"}},
			{ID: 2, FileType: "mp3", Bitrate: 320, Length: 240, Playlists: []string{"A", "B"}},
		})
		if id == nil || *id != 2 || code != "playlists" || reason == "" {
			t.Fatalf("got id=%v code=%q reason=%q", id, code, reason)
		}
	})

	t.Run("more plays wins", func(t *testing.T) {
		id, reason, code := recommendBestCopy([]Track{
			{ID: 1, FileType: "mp3", Bitrate: 320, Length: 240, PlayCount: plays(1)},
			{ID: 2, FileType: "mp3", Bitrate: 320, Length: 240, PlayCount: plays(8)},
		})
		if id == nil || *id != 2 || code != "plays" || reason == "" {
			t.Fatalf("got id=%v code=%q reason=%q", id, code, reason)
		}
	})

	t.Run("exact tie returns nil", func(t *testing.T) {
		id, reason, code := recommendBestCopy([]Track{
			{ID: 1, FileType: "mp3", Bitrate: 128, Length: 240},
			{ID: 2, FileType: "mp3", Bitrate: 128, Length: 240},
		})
		if id != nil || reason != "" || code != "tie" {
			t.Fatalf("expected tie, got id=%v code=%q reason=%q", id, code, reason)
		}
	})

	t.Run("defaultPerformanceFrom picks timed same-length copy", func(t *testing.T) {
		got := defaultPerformanceFrom([]Track{
			{ID: 1, Length: 240},
			{ID: 2, Length: 241, HasCues: true, CueCount: 4, HasGrid: true},
			{ID: 3, Length: 120, HasCues: true, CueCount: 8, HasGrid: true},
		}, 1)
		if got != 2 {
			t.Fatalf("defaultPerformanceFrom = %d, want 2", got)
		}
	})
}

func TestListEnrichedFieldsAndBatchMergeLifecycle(t *testing.T) {
	lib := dbtest.Library(t, "local")
	d, err := db.Open(filepath.Join(lib, "Database2", "m.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()

	execSQL(t, d, `INSERT INTO Track(title,artist,filename,path,length,bitrate,fileBytes,fileType,bpmAnalyzed,key,rating,originDatabaseUuid,originTrackId,timeLastPlayed,isPlayed) VALUES
		('Mirage','Hex','mirage.mp3','Incoming/mirage.mp3',240,128,4000000,'mp3',126.5,8,40,'u1',101,100,1),
		('Mirage','Hex','mirage.flac','Lossless/mirage.flac',240,950,28000000,'flac',126.5,8,80,'u2',102,200,1),
		('Orbit','Tess','orbit-a.mp3','Incoming/orbit-a.mp3',180,192,4300000,'mp3',124.0,5,60,'u3',103,50,1),
		('Orbit','Tess','orbit-b.mp3','Archive/orbit-b.mp3',180,320,7200000,'mp3',124.0,5,60,'u4',104,60,1);
		INSERT INTO Playlist(title,parentListId,nextListId) VALUES('Warmup',0,0),('Peak Time',0,1);
		INSERT INTO PlaylistEntity(listId,trackId,databaseUuid,nextEntityId) VALUES(1,101,'u1',0),(2,102,'u2',0),(1,103,'u3',0);
		UPDATE PerformanceData SET quickCues=x'0102',beatData=x'0304' WHERE trackId=1;`)

	emptyColors, err := colors.Read(t.Context(), lib)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := colors.Replace(t.Context(), lib, emptyColors.Revision(), colors.State{Assignments: []colors.Assignment{
		{OriginUUID: "u1", OriginTrackID: 101, Color: "#FF0000"},
		{OriginUUID: "u2", OriginTrackID: 102, Color: "#00FF00"},
		{OriginUUID: "u3", OriginTrackID: 103, Color: "#8E4EC6"},
	}}); err != nil {
		t.Fatal(err)
	}

	groups, err := List(t.Context(), d, "all")
	if err != nil {
		t.Fatal(err)
	}
	if len(groups) != 2 {
		t.Fatalf("groups=%d want 2", len(groups))
	}
	g0 := groups[0]
	if g0.RecommendedKeepID == nil || *g0.RecommendedKeepID != 2 || g0.RecommendedReasonCode != "lossless" || !g0.ClearCut || !g0.SameLength || g0.MatchMethod != "metadata" {
		t.Fatalf("group 0 recommendation=%+v", g0)
	}
	if g0.Tracks[0].Folder != "Incoming" || g0.Tracks[1].Folder != "Lossless" || g0.Tracks[1].RatingStars != 4 || g0.Tracks[0].BPM != 126.5 || g0.Tracks[0].Key == nil || *g0.Tracks[0].Key != 8 || !g0.Tracks[0].HasGrid {
		t.Fatalf("enriched track fields=%+v", g0.Tracks)
	}

	// Plan without color override for group 1: color conflict blocks group 1 while group 2 is ready.
	plan, err := PlanMerge(t.Context(), d, MergeOptions{
		Groups: []MergeGroupRequest{
			{GroupKey: "1,2", Keep: 2, Remove: []int64{1}, PerformanceFrom: 1},
			{GroupKey: "3,4", Keep: 4, Remove: []int64{3}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if plan.CanApply || plan.BlockedGroups != 1 || plan.Groups[0].BlockerCode != "color_merge_conflict" || len(plan.Groups[0].AvailableColors) != 2 {
		t.Fatalf("expected color conflict in plan: %+v", plan)
	}
	if !plan.Groups[1].CanApply || plan.Groups[1].ResultingColor != "#8E4EC6" || !reflect.DeepEqual(plan.Groups[1].PlaylistsGained, []string{"Warmup"}) {
		t.Fatalf("group 2 plan unexpected: %+v", plan.Groups[1])
	}
	if !plan.Groups[0].KeeperTimingReplaced || !plan.Groups[0].SameLength {
		t.Fatalf("timing fields unexpected: %+v", plan.Groups[0])
	}

	// Exclude blocked group -> narrowed plan is ready to apply.
	narrowed, err := PlanMerge(t.Context(), d, MergeOptions{
		Groups: []MergeGroupRequest{
			{GroupKey: "1,2", Keep: 2, Remove: []int64{1}, PerformanceFrom: 1},
			{GroupKey: "3,4", Keep: 4, Remove: []int64{3}},
		},
		Exclude: []string{"1,2"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !narrowed.CanApply || narrowed.IncludedGroups != 1 || narrowed.ExcludedGroups != 1 || narrowed.TracksRemoved != 1 {
		t.Fatalf("narrowed plan=%+v", narrowed)
	}

	// Resolve color conflict and plan both groups together.
	readyOpts := MergeOptions{
		Groups: []MergeGroupRequest{
			{GroupKey: "1,2", Keep: 2, Remove: []int64{1}, PerformanceFrom: 1, Color: "#00FF00"},
			{GroupKey: "3,4", Keep: 4, Remove: []int64{3}},
		},
	}
	readyPlan, err := PlanMerge(t.Context(), d, readyOpts)
	if err != nil {
		t.Fatal(err)
	}
	if !readyPlan.CanApply || readyPlan.IncludedGroups != 2 || readyPlan.TracksRemoved != 2 || readyPlan.UndoCoverage.GroupCount != 2 {
		t.Fatalf("readyPlan=%+v", readyPlan)
	}

	// Stale token refused before commit.
	staleOpts := readyOpts
	staleOpts.PlanToken = "stale-token"
	if err := CheckBatchMerge(t.Context(), d, staleOpts); progress.ErrorCode(err) != MergePlanStaleCode {
		t.Fatalf("expected stale plan error, got %v", err)
	}

	// Apply both groups in one history record.
	applyOpts := readyOpts
	applyOpts.PlanToken = readyPlan.PlanToken
	var merged *BatchMergeResult
	entry, err := history.Run(t.Context(), lib, "track.duplicate.merge", history.ScopeCollection, nil, func(ctx context.Context) error {
		var applyErr error
		merged, applyErr = ApplyBatchMerge(ctx, d, applyOpts)
		return applyErr
	})
	if err != nil {
		t.Fatal(err)
	}
	if merged.MergedCount != 2 || merged.RemovedCount != 2 || entry.PlanToken != readyPlan.PlanToken || entry.Summary.MergedGroups != 2 {
		t.Fatalf("merged=%+v entry=%+v", merged, entry)
	}

	// Re-applying the exact same token reports duplicate_merge_plan_applied.
	if _, err := ApplyBatchMerge(t.Context(), d, applyOpts); progress.ErrorCode(err) != MergePlanAppliedCode {
		t.Fatalf("expected already-applied code, got %v (code=%q)", err, progress.ErrorCode(err))
	}

	// Single Undo restores all tracks, memberships, and colors.
	if _, err := history.Undo(t.Context(), lib, entry.ID, history.UndoOptions{}); err != nil {
		t.Fatal(err)
	}
	restoredGroups, err := List(t.Context(), d, "all")
	if err != nil || len(restoredGroups) != 2 {
		t.Fatalf("undo did not restore both groups: %d %v", len(restoredGroups), err)
	}
}

func TestBatchMergeValidationAndEdgeCases(t *testing.T) {
	d := library(t)
	seed(t, d)

	// Cross-group repeated track conflict.
	plan, err := PlanMerge(t.Context(), d, MergeOptions{
		Groups: []MergeGroupRequest{
			{GroupKey: "g1", Keep: 1, Remove: []int64{2}},
			{GroupKey: "g2", Keep: 2, Remove: []int64{3}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if plan.CanApply || plan.Groups[1].BlockerCode != MergeTrackRepeatedCode {
		t.Fatalf("expected cross-group conflict: %+v", plan.Groups)
	}

	// Timing missing code.
	execSQL(t, d, "DELETE FROM PerformanceData WHERE trackId=2")
	plan, err = PlanMerge(t.Context(), d, MergeOptions{
		Groups: []MergeGroupRequest{{Keep: 1, Remove: []int64{2}, PerformanceFrom: 2}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if plan.CanApply || plan.Groups[0].BlockerCode != MergeTimingMissingCode {
		t.Fatalf("expected merge_timing_missing, got %+v", plan.Groups[0])
	}

	// Batch limit exceeded.
	tooMany := make([]MergeGroupRequest, MaxMergeGroups+1)
	if _, err := PlanMerge(t.Context(), d, MergeOptions{Groups: tooMany}); progress.ErrorCode(err) != "batch_limit_exceeded" {
		t.Fatalf("expected batch_limit_exceeded, got %v", err)
	}

	// Mixing top-level and groups refused.
	if _, err := PlanMerge(t.Context(), d, MergeOptions{Keep: 1, Groups: []MergeGroupRequest{{Keep: 1, Remove: []int64{2}}}}); err == nil {
		t.Fatal("expected error when mixing top-level keep with groups")
	}

	// All excluded -> merge_nothing_selected on apply.
	if _, err := ApplyBatchMerge(t.Context(), d, MergeOptions{
		Groups:  []MergeGroupRequest{{GroupKey: "1,2", Keep: 1, Remove: []int64{2}}},
		Exclude: []string{"1,2"},
	}); progress.ErrorCode(err) != MergeNothingSelectedCode {
		t.Fatalf("expected merge_nothing_selected, got %v", err)
	}
}

func TestBatchMergeRefsBlockersAndHelpers(t *testing.T) {
	// Helper edge cases
	if got := formatLabel(Track{Filename: "song.ogg"}); got != "OGG" {
		t.Fatalf("formatLabel ext=%q", got)
	}
	if got := formatLabel(Track{}); got != "Audio" {
		t.Fatalf("formatLabel empty=%q", got)
	}
	if !groupSameLength([]Track{{ID: 1, Length: 100}}) || !groupSameLength([]Track{{ID: 1}, {ID: 2}}) || groupSameLength([]Track{{ID: 1}, {ID: 2, Length: 100}}) {
		t.Fatal("unexpected groupSameLength")
	}
	if got := relativeFolder("/lib", "/lib/Crate/track.mp3"); got != "Crate" {
		t.Fatalf("relativeFolder=%q", got)
	}
	if got := relativeFolder("/lib", "track.mp3"); got != "" {
		t.Fatalf("relativeFolder root=%q", got)
	}
	if got := formatDurationShort(-5); got != "0:00" {
		t.Fatalf("formatDurationShort=%q", got)
	}
	if got := defaultPerformanceFrom([]Track{{ID: 1}}, 999); got != 999 {
		t.Fatalf("defaultPerformanceFrom missing=%d", got)
	}

	lib := dbtest.Library(t, "local")
	d, err := db.Open(filepath.Join(lib, "Database2", "m.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	seed(t, d)

	if _, err := identity.Register(t.Context(), d, lib, false); err != nil {
		t.Fatal(err)
	}
	groups, err := List(t.Context(), d, "metadata")
	if err != nil || len(groups) != 1 {
		t.Fatalf("list=%v %v", groups, err)
	}
	keepRef, removeRef := groups[0].Tracks[0].Ref, groups[0].Tracks[1].Ref

	// Top-level single-group PlanMerge using refs + Inspect
	plan, err := PlanMerge(t.Context(), d, MergeOptions{KeepRef: keepRef, RemoveRefs: []string{removeRef}, PerformanceFromRef: removeRef})
	if err != nil || !plan.CanApply || plan.IncludedGroups != 1 || plan.Groups[0].PerformanceFrom != 2 {
		t.Fatalf("ref plan=%+v err=%v", plan, err)
	}
	if err := CheckBatchMerge(t.Context(), d, MergeOptions{KeepRef: keepRef, RemoveRefs: []string{removeRef}, PerformanceFromRef: removeRef, PlanToken: plan.PlanToken}); err != nil {
		t.Fatalf("CheckBatchMerge=%v", err)
	}

	// Mixing refs and IDs fails
	if _, err := PlanMerge(t.Context(), d, MergeOptions{Keep: 1, KeepRef: keepRef, Remove: []int64{2}}); err == nil {
		t.Fatal("expected error mixing keep and keep_ref")
	}

	// Blocker codes in PlanMerge + CheckBatchMerge refusal
	for _, tc := range []struct {
		name string
		req  MergeGroupRequest
		code string
	}{
		{"missing ref", MergeGroupRequest{KeepRef: "eng:missing:track:missing", Remove: []int64{2}}, MergeTrackMissingCode},
		{"missing keeper", MergeGroupRequest{Keep: 999, Remove: []int64{2}}, MergeKeeperMissingCode},
		{"nothing removed", MergeGroupRequest{Keep: 1}, MergeNothingSelectedCode},
		{"repeated track", MergeGroupRequest{Keep: 1, Remove: []int64{1}}, MergeTrackRepeatedCode},
		{"missing removed", MergeGroupRequest{Keep: 1, Remove: []int64{999}}, MergeTrackMissingCode},
		{"not duplicate", MergeGroupRequest{Keep: 1, Remove: []int64{5}}, MergeNotDuplicateCode},
		{"timing outside", MergeGroupRequest{Keep: 1, Remove: []int64{2}, PerformanceFrom: 5}, MergeTimingOutsideCode},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, err := PlanMerge(t.Context(), d, MergeOptions{Groups: []MergeGroupRequest{tc.req}})
			if err != nil {
				t.Fatalf("PlanMerge err=%v", err)
			}
			if p.CanApply || p.Groups[0].BlockerCode != tc.code {
				t.Fatalf("got code=%q want %q (group=%+v)", p.Groups[0].BlockerCode, tc.code, p.Groups[0])
			}
			if err := CheckBatchMerge(t.Context(), d, MergeOptions{Groups: []MergeGroupRequest{tc.req}}); progress.ErrorCode(err) != tc.code {
				t.Fatalf("CheckBatchMerge code=%q want %q (%v)", progress.ErrorCode(err), tc.code, err)
			}
		})
	}

	// Verify file write + Inspect doesn't break without cached fingerprint
	if err := os.WriteFile(filepath.Join(lib, "one.mp3"), []byte("x"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := d.ExecContext(t.Context(), `UPDATE Track SET timeLastPlayed = 1700000000 WHERE id = 1`); err != nil {
		t.Fatal(err)
	}
	inspected, err := Inspect(t.Context(), d, 1)
	if err != nil || inspected.Ref != keepRef || inspected.BPM != 0 || inspected.LastPlayed == nil || *inspected.LastPlayed != 1700000000 {
		t.Fatalf("inspect=%+v err=%v", inspected, err)
	}

	// Cover CheckMerge (valid, missing keeper, and color override) + timingScore branches
	if err := CheckMerge(t.Context(), d, MergeOptions{Keep: 1, Remove: []int64{2}}); err != nil {
		t.Fatalf("CheckMerge valid=%v", err)
	}
	if err := CheckMerge(t.Context(), d, MergeOptions{Keep: 999, Remove: []int64{2}}); err == nil {
		t.Fatal("expected CheckMerge error for missing keeper")
	}
	if err := CheckMerge(t.Context(), d, MergeOptions{KeepRef: "eng:missing:track:missing", Remove: []int64{2}}); err == nil {
		t.Fatal("expected CheckMerge error for invalid ref")
	}
	if score := timingScore(Track{HasGrid: true, CueCount: 3, LoopCount: 2}); score <= 0 {
		t.Fatalf("expected positive timingScore, got %d", score)
	}
	if score := timingScore(Track{HasCues: true, HasLoops: true}); score <= 0 {
		t.Fatalf("expected positive fallback timingScore, got %d", score)
	}
}
