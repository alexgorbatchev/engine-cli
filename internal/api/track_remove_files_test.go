package api

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"testing"

	"github.com/alexgorbatchev/engine-cli/internal/history"
	"github.com/alexgorbatchev/engine-cli/internal/progress"
	"github.com/alexgorbatchev/engine-cli/internal/track"
)

// restrictFolder limits access to a folder until the test ends.
func restrictFolder(t *testing.T, path string, mode os.FileMode) {
	t.Helper()
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("folder permissions do not restrict access here")
	}
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(path, 0o755) })
}

func runRemoval(t *testing.T, s *Server, tracks, want string) string {
	t.Helper()
	result, id, err := s.RunOperation(t.Context(), "track.rm", json.RawMessage(`{"tracks":`+tracks+`,"delete_file":true}`))
	if err != nil {
		t.Fatal(err)
	}
	if got := removalResult(t, result); !reflect.DeepEqual(got, decodeJSON(t, want)) {
		t.Fatalf("result %v, want %s", got, want)
	}
	return id
}

func requireGone(t *testing.T, paths ...string) {
	t.Helper()
	for _, path := range paths {
		if _, err := os.Lstat(path); !os.IsNotExist(err) {
			t.Fatalf("%s kept: %v", path, err)
		}
	}
}

// lockedAlias links a path to song from a folder that cannot be searched.
func lockedAlias(t *testing.T, song string) string {
	t.Helper()
	folder := filepath.Join(t.TempDir(), "private")
	if err := os.Mkdir(folder, 0o755); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(folder, "link.mp3")
	if err := os.Symlink(song, alias); err != nil {
		t.Skipf("symbolic links unavailable: %v", err)
	}
	restrictFolder(t, folder, 0)
	return alias
}

func TestTrackRemovalKeepsAudioWhenAPathOfARetainedTrackCannotBeResolved(t *testing.T) {
	const want = `[{"track_id":1,"file":"unverified"}]`
	t.Run("this library", func(t *testing.T) {
		s, lib, song := removalLibrary(t)
		execAPIFixture(t, lib, `UPDATE Track SET path='`+lockedAlias(t, song)+`' WHERE id=20`)
		runRemoval(t, s, `["1"]`, want)
		requireAudio(t, song, "audio")
	})
	t.Run("other library", func(t *testing.T) {
		s, lib, song := removalLibrary(t)
		execAPIFixture(t, lib, `DELETE FROM Track WHERE id=20`)
		if err := s.state.Remember(t.Context(), peerLibrary(t, lockedAlias(t, song))); err != nil {
			t.Fatal(err)
		}
		runRemoval(t, s, `["1"]`, want)
		requireAudio(t, song, "audio")
	})
	// Dropping "link/.." without following the link would name an absent file.
	t.Run("other library through a linked folder", func(t *testing.T) {
		s, lib, song := removalLibrary(t)
		execAPIFixture(t, lib, `DELETE FROM Track WHERE id=20`)
		outer := t.TempDir()
		if err := os.Symlink(filepath.Join(filepath.Dir(lockedAlias(t, song)), "inner"), filepath.Join(outer, "link")); err != nil {
			t.Fatal(err)
		}
		if err := s.state.Remember(t.Context(), peerLibrary(t, outer+"/link/../song.mp3")); err != nil {
			t.Fatal(err)
		}
		runRemoval(t, s, `["1"]`, want)
		requireAudio(t, song, "audio")
	})
}

// Once removed, a track with an unresolved path no longer uses anything.
func TestTrackRemovalKeepsOnlyTheUnresolvedNameWhenItsTrackLeavesToo(t *testing.T) {
	for tracks, want := range map[string]string{
		`["1","20"]`: `[{"track_id":1,"file":"deleted"},{"track_id":20,"file":"unverified"}]`,
		`["20","1"]`: `[{"track_id":20,"file":"unverified"},{"track_id":1,"file":"deleted"}]`,
	} {
		t.Run(tracks, func(t *testing.T) {
			s, lib, song := removalLibrary(t)
			alias := lockedAlias(t, song)
			execAPIFixture(t, lib, `UPDATE Track SET path='`+alias+`' WHERE id=20`)
			runRemoval(t, s, tracks, want)
			requireGone(t, song)
			if err := os.Chmod(filepath.Dir(alias), 0o755); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Lstat(alias); err != nil {
				t.Fatalf("unverified name deleted: %v", err)
			}
		})
	}
}

// A path that does not exist refers to nothing, so it keeps no audio.
func TestTrackRemovalDeletesAudioBesideTracksWithMissingAudio(t *testing.T) {
	s, lib, song := removalLibrary(t)
	execAPIFixture(t, lib, `UPDATE Track SET path='absent/song.mp3' WHERE id=20`)
	if err := s.state.Remember(t.Context(), peerLibrary(t, filepath.Join(t.TempDir(), "absent.mp3"))); err != nil {
		t.Fatal(err)
	}
	runRemoval(t, s, `["1"]`, `[{"track_id":1,"file":"deleted"}]`)
	requireGone(t, song)
}

// A name that cannot be deleted stays, without stopping the request.
func TestTrackRemovalContinuesPastANameThatCannotBeDeleted(t *testing.T) {
	s, lib, song := removalLibrary(t)
	locked, last, other := filepath.Join(lib, "Locked", "b.mp3"), filepath.Join(lib, "c.mp3"), filepath.Join(lib, "other.mp3")
	if err := os.Mkdir(filepath.Dir(locked), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{locked, last} {
		if err := os.Link(song, name); err != nil {
			t.Skipf("hard links unavailable: %v", err)
		}
	}
	if err := os.WriteFile(other, []byte("other"), 0o644); err != nil {
		t.Fatal(err)
	}
	restrictFolder(t, filepath.Dir(locked), 0o555)
	execAPIFixture(t, lib, `UPDATE Track SET path='Locked/b.mp3' WHERE id=20; INSERT INTO Track(id,path,title) VALUES(21,'c.mp3','C'),(22,'other.mp3','Other')`)
	id := runRemoval(t, s, `["1","20","21","22"]`, `[{"track_id":1,"file":"deleted"},{"track_id":20,"file":"not_deleted"},{"track_id":21,"file":"deleted"},{"track_id":22,"file":"deleted"}]`)
	requireAudio(t, locked, "audio")
	requireGone(t, song, last, other)
	if _, err := history.Undo(t.Context(), lib, id, history.UndoOptions{}); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{song, locked, last} {
		requireAudio(t, name, "audio")
	}
	requireAudio(t, other, "other")
}

// Both tracks lose their audio when their shared target is deleted. The link
// itself stays in place and resolves again after Undo, in either order.
func TestTrackRemovalDeletesAFileRemovedBesideASymbolicLinkToIt(t *testing.T) {
	for tracks, want := range map[string]string{
		`["1","20"]`: `[{"track_id":1,"file":"deleted"},{"track_id":20,"file":"deleted"}]`,
		`["20","1"]`: `[{"track_id":20,"file":"deleted"},{"track_id":1,"file":"deleted"}]`,
	} {
		t.Run(tracks, func(t *testing.T) {
			s, lib, song := removalLibrary(t)
			link := filepath.Join(lib, "link.mp3")
			if err := os.Symlink(song, link); err != nil {
				t.Skipf("symbolic links unavailable: %v", err)
			}
			execAPIFixture(t, lib, `UPDATE Track SET path='link.mp3' WHERE id=20`)
			id := runRemoval(t, s, tracks, want)
			requireRemoved := func() {
				t.Helper()
				requireGone(t, song)
				if target, err := os.Readlink(link); err != nil || target != song {
					t.Fatalf("link %q %v", target, err)
				}
			}
			requireRemoved()
			undo, err := history.Undo(t.Context(), lib, id, history.UndoOptions{})
			if err != nil {
				t.Fatal(err)
			}
			requireAudio(t, song, "audio")
			requireAudio(t, link, "audio")
			if _, err := history.Undo(t.Context(), lib, undo.ID, history.UndoOptions{}); err != nil {
				t.Fatal(err)
			}
			requireRemoved()
		})
	}
}

// Another folder that opens this library's own database is not another library.
func TestTrackRemovalIgnoresAnotherRootOfTheSameDatabase(t *testing.T) {
	s, lib, song := removalLibrary(t)
	execAPIFixture(t, lib, `UPDATE Track SET path='`+song+`'`)
	alias := t.TempDir()
	if err := os.Symlink(filepath.Join(lib, "Database2"), filepath.Join(alias, "Database2")); err != nil {
		t.Skipf("symbolic links unavailable: %v", err)
	}
	if err := s.state.Remember(t.Context(), alias); err != nil {
		t.Fatal(err)
	}
	runRemoval(t, s, `["1","20"]`, `[{"track_id":1,"file":"deleted"},{"track_id":20,"file":"deleted"}]`)
	requireGone(t, song)
}

// Distinct databases with one identity are distinct libraries.
func TestTrackRemovalKeepsAudioACopyOfTheLibraryUses(t *testing.T) {
	s, lib, song := removalLibrary(t)
	execAPIFixture(t, lib, `UPDATE Track SET path='`+song+`'`)
	copied := t.TempDir()
	if err := os.Mkdir(filepath.Join(copied, "Database2"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := history.SnapshotDatabase(t.Context(), filepath.Join(lib, "Database2", "m.db"), filepath.Join(copied, "Database2", "m.db")); err != nil {
		t.Fatal(err)
	}
	if err := s.state.Remember(t.Context(), copied); err != nil {
		t.Fatal(err)
	}
	shared := `"file":"shared","shared_with":["` + copied + `"]`
	runRemoval(t, s, `["1","20"]`, `[{"track_id":1,`+shared+`},{"track_id":20,`+shared+`}]`)
	requireAudio(t, song, "audio")
}

func previewRemoval(t *testing.T, s *Server, tracks string, count int, size int64) string {
	t.Helper()
	result, id, err := s.RunOperation(t.Context(), "track.rm", json.RawMessage(`{"tracks":`+tracks+`,"delete_file":true,"dry_run":true}`))
	plan, ok := result.(*track.RemovalPreview)
	if err != nil || id != "" || !ok || plan.FileCount != count || plan.TotalBytes != size || plan.PlanToken == "" {
		t.Fatalf("preview = %+v, history = %q, error = %v, want %d files and %d bytes", plan, id, err, count, size)
	}
	return plan.PlanToken
}

func TestTrackRemovalPreviewCountsLiveFilesOnce(t *testing.T) {
	s, lib, song := removalLibrary(t)
	execAPIFixture(t, lib, `UPDATE Track SET fileBytes=999; INSERT INTO Track(id,path,title) VALUES(21,'missing.mp3','Missing')`)
	previewRemoval(t, s, `["1","21"]`, 0, 0)
	token := previewRemoval(t, s, `["1","20","21"]`, 1, 5)
	requireAudio(t, song, "audio")
	params := json.RawMessage(`{"tracks":["1","20","21"],"delete_file":true,"plan_token":"` + token + `"}`)
	if err := os.WriteFile(song, []byte("changed audio"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, _, err := s.RunOperation(t.Context(), "track.rm", params)
	if pe, ok := errors.AsType[*progress.Error](err); !ok || pe.Code != "remove_plan_stale" {
		t.Fatalf("stale preview: %v", err)
	}
	requireAudio(t, song, "changed audio")

	token = previewRemoval(t, s, `["1","20","21"]`, 1, 13)
	params = json.RawMessage(`{"tracks":["1","20","21"],"delete_file":true,"plan_token":"` + token + `"}`)
	_, id, err := s.RunOperation(t.Context(), "track.rm", params)
	if err != nil {
		t.Fatal(err)
	}
	requireGone(t, song)
	if _, err := history.Undo(t.Context(), lib, id, history.UndoOptions{}); err != nil {
		t.Fatal(err)
	}
	requireAudio(t, song, "changed audio")
}

func TestTrackRemovalPreviewAccountsForHardLinksAndKnownLibraries(t *testing.T) {
	s, lib, song := removalLibrary(t)
	alias := filepath.Join(lib, "alias.mp3")
	if err := os.Link(song, alias); err != nil {
		t.Skipf("hard links unavailable: %v", err)
	}
	execAPIFixture(t, lib, `UPDATE Track SET path='alias.mp3' WHERE id=20`)
	previewRemoval(t, s, `["1","20"]`, 1, 5)

	if err := s.state.Remember(t.Context(), peerLibrary(t, alias)); err != nil {
		t.Fatal(err)
	}
	previewRemoval(t, s, `["1","20"]`, 0, 0)
}
