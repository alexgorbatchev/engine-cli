package duplicate

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/alexgorbatchev/engine-cli/internal/colors"
	"github.com/alexgorbatchev/engine-cli/internal/db"
	"github.com/alexgorbatchev/engine-cli/internal/db/dbtest"
	"github.com/alexgorbatchev/engine-cli/internal/fingerprint"
)

func TestDuplicatePlanBlocksUnsafeRemovals(t *testing.T) {
	for _, tc := range []struct {
		name                        string
		keeperOrigin, removedOrigin int64
		used                        map[int64]bool
		code                        string
	}{
		{"repeated removal across groups", 1, 2, map[int64]bool{2: true}, MergeTrackRepeatedCode},
		{"removal without origin", 1, 0, nil, MergeIdentityMissingCode},
		{"keeper without origin", 0, 2, nil, MergeIdentityMissingCode},
	} {
		t.Run(tc.name, func(t *testing.T) {
			request := MergeGroupRequest{Keep: 1, Remove: []int64{2}}
			tracks := map[int64]Track{
				1: {ID: 1, originID: tc.keeperOrigin, originUUID: "collection"},
				2: {ID: 2, originID: tc.removedOrigin, originUUID: "collection"},
			}
			candidates := map[int64]map[int64]bool{1: {2: true}}
			plan, err := evaluateGroupPlan(t.Context(), t.TempDir(), request, nil, 0, tracks, candidates, colors.State{}, nil, tc.used)
			if err != nil || plan.CanApply || plan.BlockerCode != tc.code || plan.BlockerMessage == "" || plan.Kept == nil || plan.Kept.ID != 1 || len(plan.Removed) != 1 || plan.Removed[0].ID != 2 {
				t.Fatalf("review = %+v, %v; want blocker %s and both selected tracks", plan, err, tc.code)
			}
		})
	}
}

func TestDuplicateMetadataGroupsUseCachedDurationWithoutAssumingAudioAgreement(t *testing.T) {
	lib := t.TempDir()
	paths := []string{"first.wav", "second.wav"}
	index := fingerprint.Index{}
	for i, name := range paths {
		path := filepath.Join(lib, name)
		if err := os.WriteFile(path, []byte(name), 0600); err != nil {
			t.Fatal(err)
		}
		hash, err := fingerprint.FileHash(t.Context(), path)
		if err != nil {
			t.Fatal(err)
		}
		index[hash] = fingerprint.Audio{Profile: fingerprint.Profile, Duration: float64(120 + i*60)}
	}
	group := Group{MatchMethod: "metadata", Tracks: []Track{{ID: 1, Path: paths[0]}, {ID: 2, Path: paths[1]}}}
	enrichGroup(t.Context(), lib, &group, index)
	if group.MatchMethod != "metadata" || group.AudioVerified == nil || *group.AudioVerified || group.ClearCut {
		t.Fatalf("unverified audio promoted metadata match: %+v", group)
	}
	if group.Tracks[0].DurationSeconds != 120 || group.Tracks[1].DurationSeconds != 180 || group.SameLength {
		t.Fatalf("durations from the cache were lost: %+v", group.Tracks)
	}

	group.Tracks = append(group.Tracks, Track{ID: 3, Path: "missing.wav"})
	group.AudioVerified = nil
	enrichGroup(t.Context(), lib, &group, index)
	if group.AudioVerified != nil || group.Tracks[2].SHA256 != "" {
		t.Fatalf("missing file should leave audio agreement unknown: %+v", group)
	}
}

func TestDuplicateMergeReviewsCachedAudioDurations(t *testing.T) {
	lib := dbtest.Library(t, "local")
	ctx := t.Context()
	d, err := db.Open(filepath.Join(lib, "Database2", "m.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	execSQL(t, d, `INSERT INTO Track (id,title,artist,filename,path,length,originDatabaseUuid,originTrackId) VALUES
		(1,'Mix','Artist','radio.wav','radio.wav',120,'local',1),
		(2,'Mix','Artist','extended.wav','extended.wav',120,'local',2)`)

	opts := MergeOptions{Keep: 1, Remove: []int64{2}, PerformanceFrom: 2}
	before, err := PlanMerge(ctx, d, opts)
	if err != nil || len(before.Groups) != 1 || !before.Groups[0].SameLength {
		t.Fatalf("database durations = %+v, %v", before, err)
	}
	index := fingerprint.Index{}
	for name, duration := range map[string]float64{"radio.wav": 120, "extended.wav": 180} {
		path := filepath.Join(lib, name)
		if err := os.WriteFile(path, []byte(name), 0600); err != nil {
			t.Fatal(err)
		}
		hash, err := fingerprint.FileHash(ctx, path)
		if err != nil {
			t.Fatal(err)
		}
		index[hash] = fingerprint.Audio{Profile: fingerprint.Profile, Duration: duration}
	}
	if err := fingerprint.Save(ctx, lib, index); err != nil {
		t.Fatal(err)
	}
	after, err := PlanMerge(ctx, d, opts)
	if err != nil || len(after.Groups) != 1 {
		t.Fatalf("cached durations = %+v, %v", after, err)
	}
	group := after.Groups[0]
	if group.SameLength || group.KeeperDurationSeconds != 120 || group.SourceDurationSeconds != 180 {
		t.Fatalf("cache did not change timing review: before=%+v after=%+v", before.Groups[0], group)
	}
}
