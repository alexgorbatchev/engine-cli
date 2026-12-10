package api

import (
	"bytes"
	"encoding/json"
	"image"
	"image/color"
	"image/jpeg"
	"os"
	"path/filepath"
	"testing"

	"github.com/alexgorbatchev/engine-cli/internal/db"
)

func testJPEGBytes(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			img.Set(x, y, color.RGBA{R: 90, G: 130, B: 220, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 85}); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestAPIHealthMaintenanceReviewedFlows(t *testing.T) {
	s, lib := testAPI(t)

	// Prepare a new folder with relocated audio, unused art, non-square art, and empty playlists
	extDir := filepath.Join(t.TempDir(), "Relocated")
	if err := os.MkdirAll(extDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(extDir, "song.mp3"), []byte("audio"), 0o644); err != nil {
		t.Fatal(err)
	}

	d, err := db.Open(filepath.Join(lib, "Database2", "m.db"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.InsertOrUpdateAlbumArt(t.Context(), d, "unused99", testJPEGBytes(t, 100, 50)); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`INSERT INTO Playlist (id, title, parentListId) VALUES (50, 'EmptyA', 0), (51, 'EmptyB', 0);`); err != nil {
		t.Fatal(err)
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}

	// 1. library.verify returns enriched summary fields
	verifyJob := runAPIJob(t, s, "library.verify", `{}`)
	verifyRes := verifyJob["result"].(map[string]any)
	if int(verifyRes["unusedArtworkCount"].(float64)) < 1 || int(verifyRes["nonSquareArtCount"].(float64)) < 1 {
		t.Fatalf("expected unused/nonSquare counts in verify: %+v", verifyRes)
	}

	// 2. track.relocate dry_run + apply with plan_token
	relocReq := map[string]any{"from": "song.mp3", "to": filepath.Join(extDir, "song.mp3"), "dry_run": true}
	relocPreview := runAPIJob(t, s, "track.relocate", string(mustJSON(t, relocReq)))["result"].(map[string]any)
	if int(relocPreview["found_count"].(float64)) != 1 {
		t.Fatalf("expected 1 found in relocate preview: %+v", relocPreview)
	}
	relocReq["dry_run"] = false
	relocReq["plan_token"] = relocPreview["plan_token"]
	relocApply := runAPIJob(t, s, "track.relocate", string(mustJSON(t, relocReq)))["result"].(map[string]any)
	if int(relocApply["updated"].(float64)) != 1 {
		t.Fatalf("expected 1 updated in relocate apply: %+v", relocApply)
	}

	// 3. library.refresh dry_run + apply
	refreshPreview := runAPIJob(t, s, "library.refresh", `{"identifiers":["1"],"dry_run":true}`)["result"].(map[string]any)
	if refreshPreview["plan_token"] == "" {
		t.Fatalf("missing refresh plan_token: %+v", refreshPreview)
	}
	refreshApply := runAPIJob(t, s, "library.refresh", string(mustJSON(t, map[string]any{
		"identifiers": []string{"1"},
		"plan_token":  refreshPreview["plan_token"],
	})))["result"].(map[string]any)
	if _, ok := refreshApply["totalDbTracks"]; !ok {
		t.Fatalf("missing totalDbTracks in refresh apply: %+v", refreshApply)
	}

	// 4. track.artwork.normalize dry_run + apply
	normPreview := runAPIJob(t, s, "track.artwork.normalize", `{"dry_run":true}`)["result"].(map[string]any)
	if int(normPreview["non_square_count"].(float64)) != 1 {
		t.Fatalf("expected 1 non-square cover: %+v", normPreview)
	}
	normApply := runAPIJob(t, s, "track.artwork.normalize", string(mustJSON(t, map[string]any{
		"plan_token": normPreview["plan_token"],
	})))["result"].(map[string]any)
	if int(normApply["normalizedCount"].(float64)) != 1 {
		t.Fatalf("expected 1 normalized cover: %+v", normApply)
	}

	// 5. library.prune dry_run + apply
	prunePreview := runAPIJob(t, s, "library.prune", `{"dry_run":true}`)["result"].(map[string]any)
	if int(prunePreview["included_count"].(float64)) < 1 {
		t.Fatalf("expected unused artwork to prune: %+v", prunePreview)
	}
	pruneApply := runAPIJob(t, s, "library.prune", string(mustJSON(t, map[string]any{
		"plan_token": prunePreview["plan_token"],
	})))["result"].(map[string]any)
	if int(pruneApply["deletedDbRows"].(float64)) < 1 {
		t.Fatalf("expected deletedDbRows >= 1: %+v", pruneApply)
	}

	// 6. playlist.rm batch dry_run + apply
	plPreview := runAPIJob(t, s, "playlist.rm", `{"identifiers":["50","51"],"dry_run":true}`)["result"].(map[string]any)
	if int(plPreview["included_count"].(float64)) != 2 {
		t.Fatalf("expected 2 empty playlists in preview: %+v", plPreview)
	}
	plApply := runAPIJob(t, s, "playlist.rm", string(mustJSON(t, map[string]any{
		"identifiers": []string{"50", "51"},
		"plan_token":  plPreview["plan_token"],
	})))["result"].(map[string]any)
	if int(plApply["count"].(float64)) != 2 {
		t.Fatalf("expected 2 playlists deleted: %+v", plApply)
	}

	// 7. library.media.aggregate preview includes required_bytes, destination_free_bytes, and file size
	aggPreview := runAPIJob(t, s, "library.media.aggregate", string(mustJSON(t, map[string]any{
		"path":        lib,
		"mode":        "copy",
		"shared_mode": "copy",
		"dry_run":     true,
	})))["result"].(map[string]any)
	if _, ok := aggPreview["destination_free_bytes"]; !ok {
		t.Fatalf("expected destination_free_bytes in aggregate plan: %+v", aggPreview)
	}
	if int(aggPreview["required_bytes"].(float64)) <= 0 {
		t.Fatalf("expected positive required_bytes for external file: %+v", aggPreview)
	}
	filesRaw, _ := json.Marshal(aggPreview["files"])
	if !bytes.Contains(filesRaw, []byte(`"size":5`)) {
		t.Fatalf("expected per-file size in aggregate plan: %s", filesRaw)
	}

	// 8. Validation errors across reviewed maintenance endpoints
	for _, tc := range []struct {
		op   string
		body string
	}{
		{"track.relocate", `{}`},
		{"track.relocate", `{"from":"/a"}`},
		{"playlist.rm", `{"identifiers":[]}`},
		{"track.duplicate.scan", `{"threshold":2.0}`},
	} {
		rec := requestAPI(t, s, "POST", "/v1/operations/"+tc.op, tc.body)
		if rec.Code < 400 {
			t.Fatalf("expected validation error for %s %s, got %d %s", tc.op, tc.body, rec.Code, rec.Body.String())
		}
	}
}
