package track

import (
	"context"
	"errors"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alexgorbatchev/engine-cli/internal/db"
	"github.com/alexgorbatchev/engine-cli/internal/history"
	"github.com/alexgorbatchev/engine-cli/internal/progress"
)

func TestTagEditPublicationRequiresRecovery(t *testing.T) {
	for _, tool := range []string{"ffmpeg", "ffprobe", "tag-track"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s not available: %v", tool, err)
		}
	}
	for _, stage := range []string{"commit", "directory sync"} {
		t.Run(stage, func(t *testing.T) { testTagEditPublicationRecovery(t, stage) })
	}
}

func testTagEditPublicationRecovery(t *testing.T, stage string) {
	t.Helper()
	d, lib, dbPath := createTestDB(t)
	d.SetMaxOpenConns(1)
	ctx := context.Background()
	// SQLite accepts the UPDATE and refuses only its deferred COMMIT.
	if stage == "commit" {
		if _, err := d.Exec(`PRAGMA foreign_keys=ON;
		CREATE TABLE allowed_tag_publication(id INTEGER PRIMARY KEY);
		CREATE TABLE tag_publication_ref(id INTEGER REFERENCES allowed_tag_publication(id) DEFERRABLE INITIALLY DEFERRED);
		CREATE TRIGGER refuse_tag_commit AFTER UPDATE OF title ON Track WHEN NEW.id=2
		BEGIN INSERT INTO tag_publication_ref VALUES(123); END;`); err != nil {
			t.Fatal(err)
		}
	}
	runner := func(ctx context.Context, command string, args ...string) ([]byte, error) {
		return exec.CommandContext(ctx, command, args...).CombinedOutput()
	}
	names := []string{"first.flac", "second.flac", "third.flac"}
	for i, name := range names {
		if out, err := runner(ctx, "ffmpeg", "-v", "error", "-f", "lavfi", "-i", "sine=duration=0.1", "-metadata", "title=Original", "-metadata", "artist=Original artist", filepath.Join(lib, name)); err != nil {
			t.Fatalf("creating fixture %s: %v: %s", name, err, out)
		}
		if _, err := d.Exec(`INSERT INTO Track(id,title,artist,path) VALUES(?,?,?,?)`, i+1, "Original", "Original artist", name); err != nil {
			t.Fatal(err)
		}
	}
	opts := TagEditOptions{Library: lib, Runner: runner}
	wantError := "committing track info for the tagged file"
	if stage == "directory sync" {
		wantError = "syncing the tagged file's directory"
		syncs := 0
		opts.syncDir = func(path string) error {
			syncs++
			if syncs == 2 {
				return errors.New("injected directory sync failure")
			}
			return syncAudioDirectory(path)
		}
	}
	edits := []TagEdit{{Identifier: "1", Title: text("New first")}, {Identifier: "2", Title: text("New second")}, {Identifier: "3", Title: text("New third")}}
	plan, err := PreviewTagEdits(ctx, d, edits, opts)
	if err != nil {
		t.Fatal(err)
	}
	var result *TagEditResult
	entry, err := history.Run(ctx, lib, "track.tags.edit", history.ScopeCollection, nil, func(ctx context.Context) error {
		var writeErr error
		result, writeErr = ApplyTagEdits(ctx, d, edits, plan.PlanToken, opts)
		return writeErr
	})
	if progress.ErrorCode(err) != history.RecoveryRequiredCode || entry == nil || entry.After != nil {
		t.Fatalf("entry = %+v, error = %v, result = %+v", entry, err, result)
	}
	if result == nil || result.Succeeded != 1 || result.Failed != 1 || len(result.Files) != 2 ||
		result.Files[1].ErrorCode != history.RecoveryRequiredCode ||
		!strings.Contains(result.Files[1].Error, wantError) || result.TrackInfoCommitted {
		t.Fatalf("result = %+v", result)
	}
	read := func(wantTags, wantTitles []string) {
		t.Helper()
		current, err := db.Open(dbPath, true)
		if err != nil {
			t.Fatal(err)
		}
		defer current.Close()
		for i, name := range names {
			tags, err := probeEmbeddedTags(ctx, runner, filepath.Join(lib, name))
			if err != nil || tags["title"] != wantTags[i] || tags["artist"] != "Original artist" {
				t.Fatalf("%s tags = %v, error = %v, want title %q", name, tags, err, wantTags[i])
			}
			var title, artist string
			if err := current.QueryRow("SELECT title, artist FROM Track WHERE id=?", i+1).Scan(&title, &artist); err != nil {
				t.Fatal(err)
			}
			if title != wantTitles[i] || artist != "Original artist" {
				t.Fatalf("%s row = %q, %q, want title %q", name, title, artist, wantTitles[i])
			}
		}
	}
	read([]string{"New first", "New second", "Original"}, []string{"New first", "Original", "Original"})
	_, err = history.Run(ctx, lib, "track.tags.edit", history.ScopeCollection, nil, func(context.Context) error {
		t.Fatal("another write reached the library before recovery")
		return nil
	})
	if progress.ErrorCode(err) != history.RecoveryRequiredCode {
		t.Fatalf("write before recovery: %v", err)
	}
	review, err := history.ReviewUndo(ctx, lib, history.UndoRequest{IDs: []string{entry.ID}})
	if err != nil || review.PlanToken == "" || len(review.Files) != 2 {
		t.Fatalf("review = %+v, error = %v", review, err)
	}
	if _, err := history.Undo(ctx, lib, entry.ID, history.UndoOptions{Force: true, PlanToken: review.PlanToken}); err != nil {
		t.Fatal(err)
	}
	restored := []string{"Original", "Original", "Original"}
	read(restored, restored)
}
