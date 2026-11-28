package api

import (
	"testing"

	"github.com/alexgorbatchev/engine-cli/internal/history"
)

// These tests undo a reviewed file tags write that took Artist and Album from
// the file, after Track info saves and their undos and redos, through the
// HTTP API with the reviewed plan and with Undo anyway.

var undoPolicies = map[string]bool{"reviewed": false, "forced": true}

// undoThroughAPI reviews an undo of ids and applies it, reviewed or forced,
// with exclude, and returns the review.
func (f *tagUndoFixture) undo(t *testing.T, ids []string, force bool, exclude ...string) history.UndoReview {
	t.Helper()
	request := map[string]any{"ids": ids, "dry_run": true}
	if len(exclude) > 0 {
		request["exclude"] = exclude
	}
	review := undoReview(t, runAPIJob(t, f.s, "library.undo", reviewRequest(t, request)))
	delete(request, "dry_run")
	request["plan_token"] = review.PlanToken
	if force {
		request["force"] = true
	}
	runAPIJob(t, f.s, "library.undo", reviewRequest(t, request))
	return review
}

// undoID applies a plain undo of one history entry, which may itself be an
// undo, and returns the new entry's ID.
func (f *tagUndoFixture) undoID(t *testing.T, id string) string {
	t.Helper()
	return historyIdentity(t, runAPIJob(t, f.s, "library.undo", reviewRequest(t, map[string]any{"id": id})))
}

func (f *tagUndoFixture) take(t *testing.T) (id, artist string) {
	t.Helper()
	artist, _, _ = f.track(t)
	id = f.write(t, `[{"identifier":"1","genre":"House","take":["artist","album"]}]`)
	f.fileTags["genre"] = "House"
	return id, artist
}

func reviewChange(review history.UndoReview, field string) (history.FieldChange, bool) {
	for _, change := range review.Changes {
		for _, fc := range change.Fields {
			if fc.Field == field {
				return fc, true
			}
		}
	}
	return history.FieldChange{}, false
}

// An Artist save that was undone no longer owns Artist: undoing the Take
// restores it although a later Comment save also changed the track.
func TestTagEditWithTakeUndoRestoresAnArtistWhoseLaterSaveWasUndone(t *testing.T) {
	for name, force := range undoPolicies {
		t.Run(name, func(t *testing.T) {
			f := newTagUndoFixture(t, "genre-written")
			takeID, original := f.take(t)
			save := historyIdentity(t, runAPIJob(t, f.s, "track.update", `{"identifier":"1","artist":"Edited artist"}`))
			f.undoID(t, save)
			runAPIJob(t, f.s, "track.update", `{"identifier":"1","comment":"Later"}`)

			review := f.undo(t, []string{takeID}, force)
			if fc, ok := reviewChange(review, "artist"); !ok || fc.From != "File artist" || fc.To != original {
				t.Fatalf("changes=%+v conflicts=%+v", review.Changes, review.Conflicts)
			}
			if artist, album, _ := f.track(t); artist != original || album != "Library album" {
				t.Fatalf("artist %q album %q", artist, album)
			}
		})
	}
}

// Undoing the Take and an Artist save together after a later Artist save that
// was undone, redone, and undone again. Only the redone save is a later edit
// to keep; Undo anyway takes it back through the undone save's own undo.
func TestTagEditWithTakeUndoOfSeveralRecordsFollowsUndosAndRedos(t *testing.T) {
	for name, force := range undoPolicies {
		t.Run(name, func(t *testing.T) {
			for _, c := range []struct {
				name       string
				redo, undo bool
				kept       bool
			}{
				{name: "undone save"},
				{name: "redone save", redo: true, kept: true},
				{name: "undone redo", redo: true, undo: true},
			} {
				t.Run(c.name, func(t *testing.T) {
					f := newTagUndoFixture(t, "genre-written")
					takeID, original := f.take(t)
					second := historyIdentity(t, runAPIJob(t, f.s, "track.update", `{"identifier":"1","artist":"C"}`))
					third := historyIdentity(t, runAPIJob(t, f.s, "track.update", `{"identifier":"1","artist":"D"}`))
					undone := f.undoID(t, third)
					if c.redo {
						redo := f.undoID(t, undone)
						if c.undo {
							f.undoID(t, redo)
						}
					}
					runAPIJob(t, f.s, "track.update", `{"identifier":"1","comment":"Later"}`)

					f.undo(t, []string{takeID, second}, force)
					want := original
					if c.kept && !force {
						want = "D"
					}
					if artist, album, _ := f.track(t); artist != want || album != "Library album" {
						t.Fatalf("artist %q album %q, want artist %q", artist, album, want)
					}
				})
			}
		})
	}
}

// Two Track info saves whose Artist the person kept when undoing the rest of
// each leave the row as the Take wrote it, with the second save's Artist.
// Undoing the Take keeps that Artist and restores Album.
func TestTagEditWithTakeUndoKeepsAnArtistASelectiveUndoLeftInPlace(t *testing.T) {
	for name, force := range undoPolicies {
		t.Run(name, func(t *testing.T) {
			f := newTagUndoFixture(t, "genre-written")
			takeID, _ := f.take(t)
			for _, body := range []string{`{"identifier":"1","artist":"C","comment":"x"}`, `{"identifier":"1","artist":"File artist","comment":"y"}`} {
				save := historyIdentity(t, runAPIJob(t, f.s, "track.update", body))
				review := undoReview(t, runAPIJob(t, f.s, "library.undo", reviewRequest(t, map[string]any{"id": save, "dry_run": true})))
				if len(review.Changes) != 1 {
					t.Fatalf("save review=%+v", review.Changes)
				}
				f.undo(t, []string{save}, false, review.Changes[0].Entity+"#artist")
			}
			if artist, _, _ := f.track(t); artist != "File artist" {
				t.Fatalf("selective undos left artist %q", artist)
			}

			review := f.undo(t, []string{takeID}, force)
			if _, ok := reviewChange(review, "artist"); ok {
				t.Fatalf("changes=%+v", review.Changes)
			}
			if artist, album, _ := f.track(t); artist != "File artist" || album != "Library album" {
				t.Fatalf("artist %q album %q", artist, album)
			}
		})
	}
}
