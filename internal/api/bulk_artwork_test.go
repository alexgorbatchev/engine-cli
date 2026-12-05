package api

import (
	"bytes"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/alexgorbatchev/engine-cli/internal/db"
	"github.com/alexgorbatchev/engine-cli/internal/history"
)

func TestBulkArtworkReviewOneWriteAndUndo(t *testing.T) {
	s, lib := testAPI(t)
	runner := coverRunner(t)
	s.config.ArtworkRunner = runner
	jpegs, err := runner(t.Context(), "ffmpeg")
	if err != nil {
		t.Fatal(err)
	}
	// A valid upload can exceed an ordinary JSON request's 1 MiB limit.
	image := append(jpegs, make([]byte, maxRequestBytes)...)
	d, err := db.Open(filepath.Join(lib, "Database2", "m.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if _, err := d.Exec(`INSERT INTO Track(id,title,artist,path) VALUES(2,'Second','Other','second.mp3')`); err != nil {
		t.Fatal(err)
	}
	content := []byte("audio remains byte-for-byte unchanged")
	for _, name := range []string{"song.mp3", "second.mp3"} {
		if err := os.WriteFile(filepath.Join(lib, name), content, 0600); err != nil {
			t.Fatal(err)
		}
	}
	const operation = "track.batch.update"
	set := map[string]any{"identifiers": []string{"1", "2"}, "artwork_image": image, "artist": "Together"}
	withoutReview := requestAPI(t, s, http.MethodPost, "/v1/operations/"+operation, string(mustJSON(t, set)))
	if withoutReview.Code != http.StatusBadRequest {
		t.Fatalf("unreviewed artwork was accepted (%d)", withoutReview.Code)
	}
	preview := func(params map[string]any) string {
		t.Helper()
		params["dry_run"] = true
		job := runAPIJob(t, s, operation, string(mustJSON(t, params)))
		result := job["result"].(map[string]any)
		if job["history_id"] != nil || result["can_apply"] != true || result["changed_tracks"] != float64(2) {
			t.Fatalf("review did not retain both tracks without history: %+v", job)
		}
		params["dry_run"] = false
		return result["plan_token"].(string)
	}
	set["plan_token"] = preview(set)
	cache := filepath.Join(lib, "Artwork")
	if _, err := os.Stat(cache); !os.IsNotExist(err) {
		t.Fatalf("preview wrote cache: %v", err)
	}
	if _, err := d.Exec(`CREATE TRIGGER reject_second_cover BEFORE UPDATE ON Track WHEN OLD.id=2 BEGIN SELECT RAISE(ABORT, 'reject'); END`); err != nil {
		t.Fatal(err)
	}
	failed := awaitAPIJob(t, s, submitAPIJob(t, s, operation, string(mustJSON(t, set))))
	if failed["state"] != "failed" || failed["history_id"] != nil {
		t.Fatalf("partially applied batch: %+v", failed)
	}
	if _, err := os.Stat(cache); !os.IsNotExist(err) {
		t.Fatalf("failed batch wrote cache: %v", err)
	}
	if _, err := d.Exec(`DROP TRIGGER reject_second_cover`); err != nil {
		t.Fatal(err)
	}
	applied := runAPIJob(t, s, operation, string(mustJSON(t, set)))
	omitted := applied["parameters_omitted"].([]any)
	if !slices.Contains(omitted, any("artwork_image")) || applied["parameters"].(map[string]any)["artwork_image"] != nil {
		t.Fatal("job retained uploaded image data")
	}
	entries, err := history.List(lib)
	if err != nil || len(entries) != 1 {
		t.Fatalf("entries=%d error=%v", len(entries), err)
	}
	assertCounts := func(wantLinks, wantImages int) {
		t.Helper()
		var links, images int
		query := `SELECT (SELECT COUNT(*) FROM Track t JOIN AlbumArt a ON a.id=t.albumArtId WHERE t.albumArtSourceHash=a.hash AND t.albumArt='image://planck/' || a.id), (SELECT COUNT(*) FROM AlbumArt)`
		if err := d.QueryRow(query).Scan(&links, &images); err != nil || links != wantLinks || images != wantImages {
			t.Fatalf("links=%d images=%d error=%v", links, images, err)
		}
	}
	assertCounts(2, 1)
	clear := map[string]any{"identifiers": []string{"1", "2"}, "clear_artwork": true}
	clear["plan_token"] = preview(clear)
	removed := runAPIJob(t, s, operation, string(mustJSON(t, clear)))
	assertCounts(0, 1)
	if _, err := history.Undo(t.Context(), lib, historyIdentity(t, removed), history.UndoOptions{}); err != nil {
		t.Fatal(err)
	}
	assertCounts(2, 1)
	if _, err := history.Undo(t.Context(), lib, historyIdentity(t, applied), history.UndoOptions{}); err != nil {
		t.Fatal(err)
	}
	assertCounts(0, 0)
	files, err := os.ReadDir(cache)
	if err != nil || len(files) != 0 {
		t.Fatalf("undo retained the cache: %v %v", files, err)
	}
	for _, name := range []string{"song.mp3", "second.mp3"} {
		data, err := os.ReadFile(filepath.Join(lib, name))
		if err != nil || !bytes.Equal(data, content) {
			t.Fatalf("changed audio %s: %v", name, err)
		}
	}
}
