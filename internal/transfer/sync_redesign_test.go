package transfer

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/alexgorbatchev/engine-cli/internal/colors"
	"github.com/alexgorbatchev/engine-cli/internal/progress"
	"github.com/alexgorbatchev/engine-cli/internal/tags"
	"github.com/alexgorbatchev/engine-cli/internal/testdesktop"
)

func TestSyncRichDiffsPerItemConflictChoicesAndExclusions(t *testing.T) {
	ctx := context.Background()
	source, s := library(t, "source")
	dest, d := library(t, "dest")
	execSQL(t, s, `
		INSERT INTO Track(title,artist,album,genre,rating,bpm,year,path,filename,fileBytes)
		VALUES('Tundra Neon','Juno Arcadia','Alpine','Techno',80,128,2025,'a.mp3','a.mp3',1000),
		      ('Ritual Gravity','Fenwick Rao','Pulse','House',60,124,2024,'b.mp3','b.mp3',2000);
		INSERT INTO Playlist(title,parentListId,nextListId) VALUES('Sets',0,0),('Peak',1,0);
		INSERT INTO PlaylistEntity(listId,trackId,databaseUuid,nextEntityId) VALUES(2,1,'source',2),(2,2,'source',0);
	`)
	put(t, filepath.Join(source, "a.mp3"), "audio-a-v1")
	put(t, filepath.Join(source, "b.mp3"), "audio-b-v1")

	base := Options{CheckMutation: testdesktop.AllowClosed, Source: source, Destination: dest, Scope: Scope{Root: true}, NoBackup: true}
	dryRun := base
	dryRun.DryRun = true
	preview, err := Run(ctx, dryRun)
	if err != nil || !preview.Applicable {
		t.Fatalf("initial preview: %+v %v", preview, err)
	}
	if size, ok := preview.PlaylistSizes[1]; !ok || size.Tracks != 2 || size.Bytes <= 0 {
		t.Fatalf("playlist subtree size: %+v", preview.PlaylistSizes)
	}
	foundTrack := false
	for _, c := range preview.Changes {
		if c.Entity == "track" && c.Label == "Tundra Neon" {
			foundTrack = true
			if c.Artist != "Juno Arcadia" || c.Bytes == 0 || len(c.PlaylistIDs) != 1 || c.PlaylistIDs[0] != 2 {
				t.Fatalf("enriched track change: %+v", c)
			}
		}
	}
	if !foundTrack {
		t.Fatalf("missing enriched track change: %+v", preview.Changes)
	}
	// Apply initial sync.
	if _, err := Run(ctx, base); err != nil {
		t.Fatal(err)
	}
	// Diverge both tracks, plus color and custom tags on Track 1.
	execSQL(t, s, `UPDATE Track SET title='Tundra Neon (Club Mix)', rating=100 WHERE id=1`)
	execSQL(t, d, `UPDATE Track SET title='Tundra Neon (USB Edit)', rating=40 WHERE id=1`)
	execSQL(t, s, `UPDATE Track SET genre='Deep Tech' WHERE id=2`)
	execSQL(t, d, `UPDATE Track SET genre='Minimal' WHERE id=2`)

	srcColorsCur, err := colors.Read(ctx, source)
	if err != nil {
		t.Fatal(err)
	}
	dstColorsCur, err := colors.Read(ctx, dest)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := colors.Replace(ctx, source, srcColorsCur.Revision(), colors.State{Assignments: []colors.Assignment{{OriginUUID: "source", OriginTrackID: 1, Color: "#FF0000"}}}); err != nil {
		t.Fatal(err)
	}
	if _, err := colors.Replace(ctx, dest, dstColorsCur.Revision(), colors.State{Assignments: []colors.Assignment{{OriginUUID: "source", OriginTrackID: 1, Color: "#0000FF"}}}); err != nil {
		t.Fatal(err)
	}
	srcTagsCur, err := tags.Read(ctx, source)
	if err != nil {
		t.Fatal(err)
	}
	dstTagsCur, err := tags.Read(ctx, dest)
	if err != nil {
		t.Fatal(err)
	}
	srcTags := tags.State{
		Categories:  []tags.Category{{ID: "cat-1", Name: "Mood", Mode: "multiple", Values: []tags.Value{{ID: "val-1", Name: "Peak"}}}},
		Assignments: []tags.Assignment{{OriginUUID: "source", OriginTrackID: 1, ValueID: "val-1"}},
	}
	dstTags := tags.State{
		Categories:  []tags.Category{{ID: "cat-1", Name: "Mood", Mode: "multiple", Values: []tags.Value{{ID: "val-2", Name: "Warm"}}}},
		Assignments: []tags.Assignment{{OriginUUID: "source", OriginTrackID: 1, ValueID: "val-2"}},
	}
	if _, err := tags.Replace(ctx, source, srcTagsCur.Revision(), srcTags); err != nil {
		t.Fatal(err)
	}
	if _, err := tags.Replace(ctx, dest, dstTagsCur.Revision(), dstTags); err != nil {
		t.Fatal(err)
	}

	// Dry run should report 4 diverged conflicts with labels, field, source/destination values, and diffs.
	conflicted, err := Run(ctx, dryRun)
	if err != nil || conflicted.Applicable || len(conflicted.Conflicts) != 4 {
		t.Fatalf("expected 4 conflicts: applicable=%t len=%d conflicts=%+v err=%v", conflicted.Applicable, len(conflicted.Conflicts), conflicted.Conflicts, err)
	}
	byEntity := map[string]Change{}
	for _, c := range conflicted.Conflicts {
		byEntity[c.Entity+":"+c.ID] = c
		if c.Label == "" || c.Field == "" || c.SourceValue == "" || c.DestinationValue == "" || len(c.Diffs) == 0 {
			t.Fatalf("conflict missing rich values: %+v", c)
		}
	}
	colorConflict := byEntity["color_assignment:color_assignment:track:source:1"]
	if colorConflict.SourceValue != "#FF0000" || colorConflict.DestinationValue != "#0000FF" || colorConflict.Label != "Tundra Neon (Club Mix)" {
		t.Fatalf("color conflict: %+v", colorConflict)
	}
	tagConflict := byEntity["tag_assignment:tag_assignment:track:source:1"]
	if tagConflict.SourceValue != "Mood: Peak" || tagConflict.DestinationValue != "Mood: Warm" {
		t.Fatalf("tag conflict: %+v", tagConflict)
	}

	// Resolve conflicts per-item: track 1 & color -> source, track 2 & tags -> destination.
	resolvedOpts := base
	resolvedOpts.ConflictChoices = map[string]string{
		"track:source:1":                  "source",
		"track:source:2":                  "destination",
		"color_assignment:track:source:1": "source",
		"tag_assignment:track:source:1":   "destination",
	}
	resolvedPreview := resolvedOpts
	resolvedPreview.DryRun = true
	rp, err := Run(ctx, resolvedPreview)
	if err != nil || !rp.Applicable || len(rp.Conflicts) != 0 {
		t.Fatalf("resolved preview: %+v %v", rp, err)
	}
	resolvedOpts.PlanToken = rp.PlanToken
	if _, err := Run(ctx, resolvedOpts); err != nil {
		t.Fatal(err)
	}
	var title1, genre2 string
	if err := d.QueryRow("SELECT title FROM Track WHERE id=1").Scan(&title1); err != nil || title1 != "Tundra Neon (Club Mix)" {
		t.Fatalf("track 1 title=%q err=%v", title1, err)
	}
	if err := d.QueryRow("SELECT genre FROM Track WHERE id=2").Scan(&genre2); err != nil || genre2 != "Minimal" {
		t.Fatalf("track 2 genre=%q err=%v", genre2, err)
	}

	// Verify per-item Exclude skips adding a new track and keeps a mirror removal.
	execSQL(t, s, `INSERT INTO Track(title,path,filename) VALUES('Excluded Track','c.mp3','c.mp3')`)
	put(t, filepath.Join(source, "c.mp3"), "audio-c")
	execSQL(t, d, `INSERT INTO Track(title,path,filename) VALUES('Keep USB Track','usb.mp3','usb.mp3')`)
	put(t, filepath.Join(dest, "usb.mp3"), "audio-usb")
	exOpts := base
	exOpts.Mirror = true
	exOpts.Exclude = []string{"track:source:3", "track:dest:3", "tag_value:val-2"}
	exDry := exOpts
	exDry.DryRun = true
	exPlan, err := Run(ctx, exDry)
	if err != nil || !exPlan.Applicable || exPlan.Summary.TracksAdded != 0 || exPlan.Summary.TracksRemoved != 0 {
		t.Fatalf("excluded plan: %+v %v", exPlan, err)
	}
	exOpts.PlanToken = exPlan.PlanToken
	if _, err := Run(ctx, exOpts); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := d.QueryRow("SELECT count(*) FROM Track").Scan(&count); err != nil || count != 3 {
		t.Fatalf("dest track count after excluded sync=%d err=%v", count, err)
	}
}

func TestSyncPlaylistTitleConflictCarriesDestinationTitle(t *testing.T) {
	ctx := context.Background()
	source, s := library(t, "source")
	dest, d := library(t, "dest")
	execSQL(t, s, `INSERT INTO Playlist(title,parentListId,nextListId) VALUES('Peak Time',0,0)`)
	execSQL(t, d, `INSERT INTO Playlist(title,parentListId,nextListId) VALUES('Peak Time',0,0)`)
	r, err := Run(ctx, Options{CheckMutation: testdesktop.AllowClosed, Source: source, Destination: dest, Scope: Scope{Root: true}, DryRun: true})
	if err != nil || r.Applicable || len(r.Conflicts) != 1 {
		t.Fatalf("title conflict: %+v %v", r, err)
	}
	c := r.Conflicts[0]
	if c.Code != "sync_playlist_title_conflict" || c.Label != "Peak Time" || c.DestinationTitle != "Peak Time" || c.SourceID != 1 || c.DestinationID != 1 {
		t.Fatalf("unexpected title conflict payload: %+v", c)
	}
}

func TestSyncAtomicFileRollbackOnFailedCommit(t *testing.T) {
	ctx := context.Background()
	source, s := library(t, "source")
	dest, d := library(t, "dest")
	execSQL(t, s, `INSERT INTO Track(title,path,filename) VALUES('Track One','one.mp3','one.mp3')`)
	put(t, filepath.Join(source, "one.mp3"), "audio-v1")
	base := Options{CheckMutation: testdesktop.AllowClosed, Source: source, Destination: dest, Scope: Scope{Root: true}, NoBackup: true}
	if _, err := Run(ctx, base); err != nil {
		t.Fatal(err)
	}
	// Replace audio of Track 1 and add an extra destination track to be mirror-removed.
	put(t, filepath.Join(source, "one.mp3"), "audio-v2-replacement")
	execSQL(t, d, `INSERT INTO Track(title,path,filename) VALUES('USB Only','usb.mp3','usb.mp3')`)
	put(t, filepath.Join(dest, "usb.mp3"), "usb-audio-keep")

	var destRel string
	if err := d.QueryRow("SELECT path FROM Track WHERE id=1").Scan(&destRel); err != nil {
		t.Fatal(err)
	}
	destTrackFile := mediaPath(dest, destRel)

	// Cancel right at sync.finalize (before conn.Commit) — replaced and removed audio MUST remain intact!
	cancelCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	phases := []string{}
	cancelCtx = progress.WithReporter(cancelCtx, func(e progress.Event) {
		if e.Phase != "" {
			phases = append(phases, e.Phase)
		}
		if e.Phase == "sync.finalize" {
			cancel()
		}
	})
	mirrorOpts := base
	mirrorOpts.Mirror = true
	mirrorOpts.Conflict = "source"
	if _, err := Run(cancelCtx, mirrorOpts); err == nil {
		t.Fatal("expected cancellation error")
	}
	gotReplaced, err := os.ReadFile(destTrackFile)
	if err != nil || string(gotReplaced) != "audio-v1" {
		t.Fatalf("replaced audio was modified before commit: %q %v", gotReplaced, err)
	}
	gotUSB, err := os.ReadFile(filepath.Join(dest, "usb.mp3"))
	if err != nil || string(gotUSB) != "usb-audio-keep" {
		t.Fatalf("mirror-removed audio was deleted before commit: %q %v", gotUSB, err)
	}
	// Verify no staged .engine-sync-* temp files leaked.
	entries, err := os.ReadDir(filepath.Dir(destTrackFile))
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if filepath.Ext(entry.Name()) == "" && len(entry.Name()) > 12 && entry.Name()[:13] == ".engine-sync-" {
			t.Fatalf("leaked temp file: %s", entry.Name())
		}
	}
	// Verify Normalize rejects invalid conflict_choices and exclude.
	bad := base
	bad.ConflictChoices = map[string]string{"track:1": "invalid"}
	if _, err := Normalize(bad); err == nil {
		t.Fatal("accepted invalid conflict choice")
	}
	bad.ConflictChoices = map[string]string{"": "source"}
	if _, err := Normalize(bad); err == nil {
		t.Fatal("accepted empty conflict choice key")
	}
	bad.ConflictChoices = nil
	bad.Exclude = []string{" "}
	if _, err := Normalize(bad); err == nil {
		t.Fatal("accepted empty exclude")
	}
}
