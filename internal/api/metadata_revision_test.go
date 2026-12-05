package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"path/filepath"
	"testing"

	"github.com/alexgorbatchev/engine-cli/internal/db"
)

func TestTrackMetadataRevisionsRefuseStaleSingleAndBatchWrites(t *testing.T) {
	s, lib := testAPI(t)
	external, err := db.Open(filepath.Join(lib, "Database2", "m.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer external.Close()
	if _, err := external.Exec("INSERT INTO Track(id,title,path) VALUES(2,'Other track','other.mp3')"); err != nil {
		t.Fatal(err)
	}
	read := func(resource, key string) string {
		t.Helper()
		response := requestAPI(t, s, http.MethodGet, resource, "")
		var fields map[string]any
		if err := json.Unmarshal(response.Body.Bytes(), &fields); response.Code != http.StatusOK || err != nil {
			t.Fatalf("GET %s: %d %s (%v)", resource, response.Code, response.Body, err)
		}
		value, ok := fields[key].(string)
		if !ok || value == "" {
			t.Fatalf("GET %s omitted %s: %+v", resource, key, fields)
		}
		return value
	}
	first := read("/v1/tracks/1", "metadataRevision")
	second := read("/v1/tracks/2", "metadataRevision")
	collection := read("/v1/tracks/revision", "revision")
	if read("/v1/tracks/revision", "revision") != collection {
		t.Fatal("polling changed the library revision")
	}
	// Leave lastEditTime untouched to cover clients that cannot rely on its precision.
	if _, err := external.Exec("UPDATE Track SET title='Written elsewhere' WHERE id=1"); err != nil {
		t.Fatal(err)
	}
	current := read("/v1/tracks/1", "metadataRevision")
	if current == first || read("/v1/tracks/revision", "revision") == collection {
		t.Fatal("the external commit did not change both revisions")
	}
	for name, body := range map[string]string{
		"track.update":       fmt.Sprintf(`{"identifier":"1","title":"My title","expected_revision":%q}`, first),
		"track.batch.update": fmt.Sprintf(`{"identifiers":["1","2"],"title":"My title","expected_revisions":{"1":%q,"2":%q}}`, first, second),
	} {
		job := awaitAPIJob(t, s, submitAPIJob(t, s, name, body))
		failure, _ := job["error"].(map[string]any)
		if failure["code"] != "track_changed_since_view" || job["history_id"] != nil {
			t.Fatalf("%s accepted a stale edit: %+v", name, job)
		}
	}
	for id, want := range map[int]string{1: "Written elsewhere", 2: "Other track"} {
		var title string
		if err := external.QueryRow("SELECT title FROM Track WHERE id=?", id).Scan(&title); err != nil || title != want {
			t.Fatalf("stale edit changed track %d to %q (%v)", id, title, err)
		}
	}
	job := runAPIJob(t, s, "track.update", fmt.Sprintf(`{"identifier":"1","title":"My title","expected_revision":%q}`, current))
	if job["history_id"] == nil || read("/v1/tracks/1", "title") != "My title" {
		t.Fatalf("fresh edit was not recorded: %+v", job)
	}
}
