package main

import (
	"bytes"
	"encoding/json"
	"path/filepath"
	"testing"

	"github.com/alexgorbatchev/engine-cli/internal/db"
	"github.com/alexgorbatchev/engine-cli/internal/track"
)

func TestTrackBatchTransformCLI(t *testing.T) {
	libDir := t.TempDir()
	runCLIExpectOK(t, "library", "create", libDir)
	d, err := db.Open(filepath.Join(libDir, "Database2", "m.db"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`
		INSERT INTO Track(id,title,artist,path) VALUES
		(1,'Dust Signal - VELOCITY FERAL','','1.mp3'),
		(2,'NIGHT MARKET','RAO & KELL','2.mp3');
		INSERT INTO Playlist(id,title,parentListId,isPersisted,nextListId,lastEditTime,isExplicitlyExported) VALUES(1,'Crate',0,1,0,0,1);
		INSERT INTO PlaylistEntity(id,listId,trackId,databaseUuid,nextEntityId,membershipReference) VALUES(1,1,1,'u',2,0),(2,1,2,'u',0,0);
	`); err != nil {
		t.Fatal(err)
	}
	_ = d.Close()

	steps := `[{"kind":"split_artist_title"},{"kind":"capitalize","fields":["title","artist"],"recipe":"fix_case"}]`
	exclude := `[{"track_id":2,"field":"title"}]`

	// Preview with --library, --exclude, --keep-as-written-add
	out := runCLIExpectOK(t, "-l", libDir, "--no-backup", "track", "batch", "transform",
		"--library", "--steps", steps, "--exclude", exclude, "--keep-as-written-add", "RAO & KELL", "--dry-run", "--json")
	var plan track.MetadataTransformPlan
	if err := json.Unmarshal([]byte(out), &plan); err != nil {
		t.Fatalf("unmarshal plan: %v\n%s", err, out)
	}
	if !plan.CanApply || plan.ChangedTracks != 1 {
		t.Fatalf("unexpected CLI plan: %+v", plan)
	}

	// Apply exact reviewed plan
	applyOut := runCLIExpectOK(t, "-l", libDir, "--no-backup", "track", "batch", "transform",
		"--library", "--steps", steps, "--exclude", exclude, "--keep-as-written-add", "RAO & KELL",
		"--plan-token", plan.PlanToken, "--json")
	var result track.MetadataTransformResult
	if err := json.Unmarshal([]byte(applyOut), &result); err != nil {
		t.Fatalf("unmarshal result: %v\n%s", err, applyOut)
	}
	if len(result.TrackIDs) != 1 || result.TrackIDs[0] != 1 {
		t.Fatalf("unexpected result: %+v", result)
	}

	// Preview with --playlist and --keep-as-written-remove
	_ = runCLIExpectOK(t, "-l", libDir, "--no-backup", "track", "batch", "transform",
		"--playlist", "1", "--steps", steps, "--keep-as-written-remove", "RAO & KELL", "--dry-run", "--json")

	// Preview with explicit track ID arg
	_ = runCLIExpectOK(t, "-l", libDir, "--no-backup", "track", "batch", "transform",
		"2", "--steps", steps, "--dry-run", "--json")

	// CLI flag validation errors
	for _, badArgs := range [][]string{
		{"-l", libDir, "track", "batch", "transform", "--library", "--dry-run"},
		{"-l", libDir, "track", "batch", "transform", "--library", "--steps", "{bad", "--dry-run"},
		{"-l", libDir, "track", "batch", "transform", "--library", "--steps", steps, "--exclude", "{bad", "--dry-run"},
	} {
		cmd := newRootCommand()
		var stdout, stderr bytes.Buffer
		cmd.SetOut(&stdout)
		cmd.SetErr(&stderr)
		cmd.SetArgs(badArgs)
		if err := cmd.Execute(); err == nil {
			t.Errorf("expected error for %v", badArgs)
		}
	}
}

func runCLIExpectOK(t *testing.T, args ...string) string {
	t.Helper()
	cmd := newRootCommand()
	var stdout, stderr bytes.Buffer
	cmd.SetOut(&stdout)
	cmd.SetErr(&stderr)
	cmd.SetArgs(args)
	if err := cmd.Execute(); err != nil {
		t.Fatalf("cli %v failed: %v\nstderr: %s", args, err, stderr.String())
	}
	return stdout.String()
}
