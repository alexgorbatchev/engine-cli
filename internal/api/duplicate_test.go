package api

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/alexgorbatchev/engine-cli/internal/db"
)

func testDuplicateAPI(t *testing.T) (*Server, string) {
	t.Helper()
	initial, lib := testAPI(t)
	initial.Close()
	path := filepath.Join(lib, "Database2", "m.db")
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	database, err := db.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	schema, err := os.ReadFile(filepath.Join("..", "duplicate", "testdata", "schema.sql"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.Exec(string(schema)); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Exec(`INSERT INTO Information(uuid) VALUES('api-fixture'); INSERT INTO Track(title,artist,filename,path,length) VALUES('Song','Artist','one.mp3','one.mp3',180),('Song','Artist','two.mp3','two.mp3',180); UPDATE PerformanceData SET quickCues=x'01' WHERE trackId=1`); err != nil {
		t.Fatal(err)
	}
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}
	s, err := New(Config{LibraryDir: lib, NoBackup: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	return s, lib
}

func TestAPIDuplicateInspectDetectsSameSizeReplacement(t *testing.T) {
	s, lib := testDuplicateAPI(t)
	path := filepath.Join(lib, "one.mp3")
	writeBeatPulseWAV(t, path, 1)
	writeBeatPulseWAV(t, filepath.Join(lib, "two.mp3"), 1)
	inspect := func() (map[string]any, map[string]any) {
		t.Helper()
		job := runAPIJob(t, s, "track.duplicate.inspect", `{"ids":[1,2]}`)
		tracks, ok := job["result"].([]any)
		if !ok || len(tracks) != 2 {
			t.Fatalf("inspected tracks=%+v", job)
		}
		return tracks[0].(map[string]any), tracks[1].(map[string]any)
	}
	before, otherBefore := inspect()
	if hash, ok := before["sha256"].(string); !ok || len(hash) != 64 {
		t.Fatalf("initial content identity missing: %+v", before)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	wav, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for i := 44; i < len(wav); i++ {
		wav[i] = 0
	}
	if err := os.WriteFile(path, wav, info.Mode()); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, info.ModTime(), info.ModTime()); err != nil {
		t.Fatal(err)
	}
	after, otherAfter := inspect()
	if hash, ok := after["sha256"].(string); !ok || len(hash) != 64 || hash == before["sha256"] {
		t.Fatalf("replacement identity: before=%+v after=%+v", before, after)
	}
	for _, field := range []string{"path", "file_bytes", "duration_seconds"} {
		if before[field] != after[field] {
			t.Fatalf("same-size replacement changed %s: before=%v after=%v", field, before[field], after[field])
		}
	}
	if otherAfter["sha256"] != otherBefore["sha256"] {
		t.Fatalf("unchanged copy identity changed: before=%+v after=%+v", otherBefore, otherAfter)
	}
}

func TestAPIDuplicateReadOperations(t *testing.T) {
	s, _ := testDuplicateAPI(t)
	for _, body := range []string{`{}`, `{"type":"metadata"}`} {
		job := runAPIJob(t, s, "track.duplicate.list", body)
		groups, ok := job["result"].([]any)
		if !ok || len(groups) != 1 {
			t.Fatalf("duplicate groups=%+v", job)
		}
		group, ok := groups[0].(map[string]any)
		if !ok {
			t.Fatalf("duplicate group=%+v", groups[0])
		}
		tracks, ok := group["tracks"].([]any)
		if !ok || len(tracks) != 2 {
			t.Fatalf("candidate tracks=%+v", group)
		}
		first, ok := tracks[0].(map[string]any)
		if !ok {
			t.Fatalf("candidate=%+v", tracks[0])
		}
		if playlists, ok := first["playlists"].([]any); !ok || len(playlists) != 0 {
			t.Fatalf("playlist memberships=%+v", first)
		}
	}
	job := runAPIJob(t, s, "track.duplicate.inspect", `{"ids":[1,2]}`)
	tracks, ok := job["result"].([]any)
	if !ok || len(tracks) != 2 {
		t.Fatalf("inspected tracks=%+v", job)
	}
	// Resolve via track refs as well (covers refs branch in duplicate.go)
	listJob := runAPIJob(t, s, "track.list", `{}`)
	listed := listJob["result"].([]any)
	if ref, ok := listed[0].(map[string]any)["ref"].(string); ok && ref != "" {
		refJob := runAPIJob(t, s, "track.duplicate.inspect", `{"refs":["`+ref+`"]}`)
		if got, ok := refJob["result"].([]any); !ok || len(got) != 1 {
			t.Fatalf("ref inspect=%+v", refJob)
		}
	}
	first, ok := tracks[0].(map[string]any)
	if !ok || first["has_cues"] != true || first["id"] != float64(1) {
		t.Fatalf("comparison data=%+v", tracks[0])
	}
	for _, tt := range []struct{ name, body string }{
		{"track.duplicate.list", `{"type":"invalid"}`},
		{"track.duplicate.inspect", `{"ids":[999]}`},
	} {
		id := submitAPIJob(t, s, tt.name, tt.body)
		if job := awaitAPIJob(t, s, id); job["state"] != "failed" {
			t.Fatalf("expected failed duplicate job=%+v", job)
		}
	}
}

func TestAPIAudioPreview(t *testing.T) {
	s, lib := testDuplicateAPI(t)
	job := runAPIJob(t, s, "track.duplicate.list", `{"type":"audio"}`)
	r, ok := job["result"].(map[string]any)
	if !ok || len(r["items"].([]any)) != 2 {
		t.Fatalf("audio preview: %v", job)
	}
	if _, err := os.Stat(filepath.Join(lib, ".engine-cli", "fingerprints")); !os.IsNotExist(err) {
		t.Fatalf("preview wrote cache: %v", err)
	}
	scanJob := runAPIJob(t, s, "track.duplicate.scan", `{"unscanned_only":true}`)
	if scanJob["state"] != "succeeded" {
		t.Fatalf("unscanned_only scan: %v", scanJob)
	}
}

func TestAPIDuplicateAndUpgradeParameterValidation(t *testing.T) {
	s, _ := testAPI(t)
	for _, tt := range []struct{ name, body string }{
		{"track.duplicate.inspect", `{"ids":[]}`},
		{"track.duplicate.inspect", `{"ids":[0]}`},
		{"track.duplicate.inspect", `{"ids":[-1]}`},
		{"track.duplicate.inspect", `{"ids":[1],"refs":["trk_1"]}`},
		{"track.duplicate.inspect", `{"refs":["bad-ref"]}`},
		{"track.upgrade", `{"identifier":"1","keep_timing":true,"clear_timing":true}`},
	} {
		w := requestAPI(t, s, http.MethodPost, "/v1/operations/"+tt.name, tt.body)
		if w.Code != http.StatusBadRequest {
			t.Fatalf("invalid params status=%d body=%s", w.Code, w.Body)
		}
		var response map[string]any
		if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil {
			t.Fatal(err)
		}
		if response["error"] == nil {
			t.Fatalf("missing validation error=%+v", response)
		}
	}
}
