package api

import (
	"bytes"
	"context"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"image"
	"image/png"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/alexgorbatchev/engine-cli/internal/db"
	"github.com/alexgorbatchev/engine-cli/internal/history"
	"github.com/alexgorbatchev/engine-cli/internal/undocoverage"
)

func TestApplyAlbumArtworkReviewsAlbumArtistAndPreservesFiles(t *testing.T) {
	s, library := testAPI(t)
	d, err := db.Open(filepath.Join(library, "Database2", "m.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	const album = "Same title"
	var imageData bytes.Buffer
	if err := png.Encode(&imageData, image.NewRGBA(image.Rect(0, 0, 2, 2))); err != nil {
		t.Fatal(err)
	}
	hash := sha1.Sum(imageData.Bytes())
	if err := os.Mkdir(filepath.Join(library, "Artwork"), 0700); err != nil {
		t.Fatal(err)
	}
	coverPath := filepath.Join(library, "Artwork", hex.EncodeToString(hash[:])+".jpg")
	if err := os.WriteFile(coverPath, imageData.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`UPDATE Track SET album=?, albumArtId=1, albumArt='image://planck/1', albumArtSourceHash=x'1234' WHERE id=1`, album); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`INSERT INTO AlbumArt(id,hash) VALUES(1,?)`, hash[:]); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`INSERT INTO Track(id,title,album,path) VALUES
		(2,'Match','Same title','match.mp3'),(3,'Same title, other release','Same title','other.mp3'),
		(4,'No album artist','Same title','unknown.mp3'),(5,'Other album','Different title','other-album.mp3')`); err != nil {
		t.Fatal(err)
	}
	artists := map[string]string{"song.mp3": "Album Artist", "match.mp3": " album artist ", "other.mp3": "Other Artist"}
	files := []string{"song.mp3", "match.mp3", "other.mp3", "unknown.mp3", "other-album.mp3"}
	for _, name := range files {
		if err := os.WriteFile(filepath.Join(library, name), []byte(name), 0600); err != nil {
			t.Fatal(err)
		}
	}
	s.config.ToolRunner = func(_ context.Context, executable string, args ...string) ([]byte, error) {
		if executable != "ffprobe" {
			return nil, fmt.Errorf("unexpected tool %s", executable)
		}
		return []byte(fmt.Sprintf(`{"format":{"tags":{"ALBUMARTIST":%q}},"streams":[{"codec_type":"audio","codec_name":"mp3"}]}`,
			artists[filepath.Base(args[len(args)-1])])), nil
	}
	sourceCover := requestAPI(t, s, http.MethodGet, "/v1/tracks/1/artwork", "")
	if sourceCover.Code != http.StatusOK || !bytes.Equal(sourceCover.Body.Bytes(), imageData.Bytes()) {
		t.Fatalf("the source cache-only cover is unavailable: %d", sourceCover.Code)
	}
	const op = "track.artwork.apply-album"
	invalid := requestAPI(t, s, http.MethodPost, "/v1/operations/"+op, `{"source_id":1}`)
	if invalid.Code != http.StatusBadRequest {
		t.Fatalf("apply without review returned %d", invalid.Code)
	}
	preview := runAPIJob(t, s, op, `{"source_id":1,"dry_run":true}`)
	plan := preview["result"].(map[string]any)
	if preview["history_id"] != nil || plan["album"] != album || plan["album_artist"] != "Album Artist" ||
		plan["unverified_tracks"] != float64(1) || plan["changed_tracks"] != float64(1) {
		t.Fatalf("unexpected review: %+v", preview)
	}
	// The matching track has no cover yet, so Undo removes the one this adds.
	assertUndoCoverage(t, plan, undocoverage.Of(undocoverage.RemovesAdded(1, undocoverage.UnitCover)))
	if _, err := d.Exec(`UPDATE Track SET albumArt='image://planck/9' WHERE id=2`); err != nil {
		t.Fatal(err)
	}
	replacing := runAPIJob(t, s, op, `{"source_id":1,"dry_run":true}`)["result"].(map[string]any)
	assertUndoCoverage(t, replacing, undocoverage.Of(undocoverage.RestoresValues(1, undocoverage.UnitCover)))
	if _, err := d.Exec(`UPDATE Track SET albumArt=NULL WHERE id=2`); err != nil {
		t.Fatal(err)
	}
	for _, row := range plan["tracks"].([]any) {
		if row.(map[string]any)["track_id"] != float64(2) {
			t.Fatalf("review included another track: %+v", row)
		}
	}
	params, err := json.Marshal(map[string]any{"source_id": 1, "plan_token": plan["plan_token"]})
	if err != nil {
		t.Fatal(err)
	}
	artists["unknown.mp3"] = "Album Artist"
	stale := awaitAPIJob(t, s, submitAPIJob(t, s, op, string(params)))
	if stale["state"] != "failed" || stale["history_id"] != nil || stale["error"].(map[string]any)["code"] != "album_artwork_plan_stale" {
		t.Fatalf("changed album scope did not refuse: %+v", stale)
	}
	delete(artists, "unknown.mp3")
	applied := runAPIJob(t, s, op, string(params))
	verifyLinks := func(want int) {
		t.Helper()
		var count int
		if err := d.QueryRow(`SELECT count(*) FROM Track WHERE id<>1 AND albumArtId=1 AND albumArt='image://planck/1'
			AND albumArtSourceHash=x'1234'`).Scan(&count); err != nil || count != want {
			t.Fatalf("cover links=%d want %d error=%v", count, want, err)
		}
	}
	verifyLinks(1)
	cover := requestAPI(t, s, http.MethodGet, "/v1/tracks/2/artwork", "")
	if cover.Code != http.StatusOK || !bytes.Equal(cover.Body.Bytes(), imageData.Bytes()) {
		t.Fatalf("the target did not inherit the cache-only cover: %d", cover.Code)
	}
	if _, err := history.Undo(t.Context(), library, historyIdentity(t, applied), history.UndoOptions{}); err != nil {
		t.Fatal(err)
	}
	verifyLinks(0)
	for _, name := range files {
		data, err := os.ReadFile(filepath.Join(library, name))
		if err != nil || string(data) != name {
			t.Fatalf("audio changed: %s %s %v", name, data, err)
		}
	}
}
