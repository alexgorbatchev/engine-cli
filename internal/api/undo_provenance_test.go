package api

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/alexgorbatchev/engine-cli/internal/history"
)

// These tests undo Track info through the HTTP API where a column's current
// value belongs to a change other than the one undone: the review must name
// exactly the columns the apply keeps or overwrites, with the values Undo
// anyway leaves.

func (f *tagUndoFixture) save(t *testing.T, body string) string {
	t.Helper()
	return historyIdentity(t, runAPIJob(t, f.s, "track.update", body))
}

// trackConflicts lists each Track row conflict field of a review as
// "record field written→later, now→restored".
func trackConflicts(review history.UndoReview) []string {
	var result []string
	for _, c := range review.Conflicts {
		if c.Kind != "row" || c.Table != "Track" {
			continue
		}
		for i, f := range c.Fields {
			entry := c.Record + " " + f.Field + " " + display(f.From) + "→" + display(f.To)
			if i < len(c.Restores) {
				entry += ", " + display(c.Restores[i].From) + "→" + display(c.Restores[i].To)
			}
			result = append(result, entry)
		}
	}
	slices.Sort(result)
	return result
}

func display(value any) string {
	if s, ok := value.(string); ok {
		return s
	}
	return "?"
}

// Undoing a Take together with the newest of two later Artist saves leaves
// the Artist the unselected save in between set, under either policy.
func TestTagEditWithTakeUndoTogetherWithTheNewestSaveKeepsTheSaveBetween(t *testing.T) {
	for name, force := range undoPolicies {
		t.Run(name, func(t *testing.T) {
			f := newTagUndoFixture(t, "genre-written")
			takeID, _ := f.take(t)
			f.save(t, `{"identifier":"1","artist":"C"}`)
			newest := f.save(t, `{"identifier":"1","artist":"D"}`)
			review := f.undo(t, []string{takeID, newest}, force)
			if fc, ok := reviewChange(review, "artist"); !ok || fc.From != "D" || fc.To != "C" || len(trackConflicts(review)) != 0 {
				t.Fatalf("changes=%+v conflicts=%+v", review.Changes, review.Conflicts)
			}
			if artist, album, _ := f.track(t); artist != "C" || album != "Library album" {
				t.Fatalf("artist %q album %q", artist, album)
			}
		})
	}
}

// A later save whose saved images are missing leaves the Take's Album
// unresolved; a readable later Artist save owns Artist. The review lists only
// Album, and Undo anyway restores only Album.
func TestTagEditWithTakeUndoListsOnlyColumnsHistoryCannotAccountFor(t *testing.T) {
	for name, force := range undoPolicies {
		t.Run(name, func(t *testing.T) {
			f := newTagUndoFixture(t, "genre-written")
			takeID, _ := f.take(t)
			lost := f.save(t, `{"identifier":"1","comment":"Lost"}`)
			lib := filepath.Dir(f.path)
			entries, err := history.List(lib)
			if err != nil {
				t.Fatal(err)
			}
			for _, e := range entries {
				if e.ID == lost {
					if err := os.Remove(e.After.Databases[filepath.Join(lib, "Database2", "m.db")].Path); err != nil {
						t.Fatal(err)
					}
				}
			}
			f.save(t, `{"identifier":"1","artist":"C"}`)
			review := f.undo(t, []string{takeID}, force)
			if got := trackConflicts(review); !slices.Equal(got, []string{takeID + " album File album→File album, File album→Library album"}) {
				t.Fatalf("conflicts %v", got)
			}
			album := "File album"
			if force {
				album = "Library album"
			}
			if artist, got, _ := f.track(t); artist != "C" || got != album {
				t.Fatalf("artist %q album %q", artist, got)
			}
		})
	}
}

// Undoing two Artist saves together after a third names, for each conflict,
// the Artist Undo anyway finally leaves, not the one the newer save's undo
// would leave on its own.
func TestTrackUpdateUndoOfSeveralSavesNamesTheFinalRestoredValue(t *testing.T) {
	for name, force := range undoPolicies {
		t.Run(name, func(t *testing.T) {
			f := newTagUndoFixture(t)
			original, _, _ := f.track(t)
			first := f.save(t, `{"identifier":"1","artist":"B"}`)
			second := f.save(t, `{"identifier":"1","artist":"C"}`)
			f.save(t, `{"identifier":"1","artist":"D"}`)
			review := f.undo(t, []string{first, second}, force)
			want := []string{first + " artist B→D, D→" + original, second + " artist C→D, D→" + original}
			slices.Sort(want)
			if got := trackConflicts(review); !slices.Equal(got, want) {
				t.Fatalf("conflicts %v, want %v", got, want)
			}
			artist := "D"
			if force {
				artist = original
			}
			if got, _, _ := f.track(t); got != artist {
				t.Fatalf("artist %q, want %q", got, artist)
			}
		})
	}
}

// Two later saves whose Artist the person kept when undoing the rest of each
// leave the row exactly as the first save wrote it, with the second save's
// Artist. Undoing the first save meets no SQLite conflict, yet the review
// names that Artist as a later edit, the reviewed undo keeps it, Undo anyway
// overwrites it, and an undo without either refuses.
func TestTrackUpdateUndoKeepsAnArtistASelectiveUndoLeftInPlace(t *testing.T) {
	for name, force := range undoPolicies {
		t.Run(name, func(t *testing.T) {
			f := newTagUndoFixture(t)
			original, _, _ := f.track(t)
			first := f.save(t, `{"identifier":"1","artist":"B"}`)
			for _, body := range []string{`{"identifier":"1","artist":"C","comment":"x"}`, `{"identifier":"1","artist":"B","comment":"y"}`} {
				later := f.save(t, body)
				saved := undoReview(t, runAPIJob(t, f.s, "library.undo", reviewRequest(t, map[string]any{"id": later, "dry_run": true})))
				if len(saved.Changes) != 1 {
					t.Fatalf("save review=%+v", saved.Changes)
				}
				f.undo(t, []string{later}, false, saved.Changes[0].Entity+"#artist")
			}
			if artist, _, _ := f.track(t); artist != "B" {
				t.Fatalf("selective undos left artist %q", artist)
			}
			expectUndoFailure(t, f.s, reviewRequest(t, map[string]any{"id": first}), "later changes set")
			review := f.undo(t, []string{first}, force)
			if got := trackConflicts(review); !slices.Equal(got, []string{first + " artist B→B, B→" + original}) {
				t.Fatalf("conflicts %v", got)
			}
			if _, ok := reviewChange(review, "artist"); ok {
				t.Fatalf("changes %+v", review.Changes)
			}
			artist := "B"
			if force {
				artist = original
			}
			if got, _, _ := f.track(t); got != artist {
				t.Fatalf("artist %q, want %q", got, artist)
			}
		})
	}
}
