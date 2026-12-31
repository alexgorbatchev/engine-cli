package api

import (
	"database/sql"
	"encoding/json"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/alexgorbatchev/engine-cli/internal/db"
	u "github.com/alexgorbatchev/engine-cli/internal/undocoverage"
)

// leftoverLibrary holds what removals before 643b2dc left behind: rows of track 50,
// which no longer exists, beside the rows of track 1.
func leftoverLibrary(t *testing.T) (*Server, *sql.DB) {
	t.Helper()
	s, lib := testAPI(t)
	d, err := db.Open(filepath.Join(lib, "Database2", "m.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	d.SetMaxOpenConns(1)
	// The two tables as Engine declares them.
	if _, err := d.Exec(`PRAGMA foreign_keys=OFF;
		CREATE TABLE PerformanceData (trackId INTEGER PRIMARY KEY, beatData BLOB,
			FOREIGN KEY(trackId) REFERENCES Track(id) ON DELETE CASCADE ON UPDATE CASCADE);
		CREATE TABLE PreparelistEntity (id INTEGER PRIMARY KEY AUTOINCREMENT, trackId INTEGER, trackNumber INTEGER,
			FOREIGN KEY(trackId) REFERENCES Track(id) ON DELETE CASCADE);
		INSERT INTO PerformanceData(trackId) VALUES(1);
		INSERT INTO PerformanceData(trackId, beatData) VALUES(50, x'010203');
		INSERT INTO PreparelistEntity(trackId, trackNumber) VALUES(50, 1), (1, 2)`); err != nil {
		t.Fatal(err)
	}
	return s, d
}

func trackRows(t *testing.T, d *sql.DB, table string) []int64 {
	t.Helper()
	rows, err := d.Query("SELECT trackId FROM " + table + " ORDER BY trackId")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return ids
}

func TestPruneRemovesRowsOfRemovedTracks(t *testing.T) {
	s, d := leftoverLibrary(t)
	assertRows := func(want ...int64) {
		t.Helper()
		for _, table := range []string{"PerformanceData", "PreparelistEntity"} {
			if got := trackRows(t, d, table); !reflect.DeepEqual(got, want) {
				t.Fatalf("%s tracks = %v, want %v", table, got, want)
			}
		}
	}

	verified := runAPIJob(t, s, "library.verify", `{}`)["result"].(map[string]any)
	if got := verified["leftoverRowCount"]; got != float64(2) {
		t.Fatalf("leftoverRowCount = %v, want 2", got)
	}

	preview := runAPIJob(t, s, "library.prune", `{"dry_run":true}`)["result"]
	raw, err := json.Marshal(preview)
	if err != nil {
		t.Fatal(err)
	}
	var plan struct {
		PlanToken string `json:"plan_token"`
		Items     []struct {
			ID      string `json:"id"`
			Kind    string `json:"kind"`
			TrackID int64  `json:"track_id"`
		} `json:"items"`
	}
	if err := json.Unmarshal(raw, &plan); err != nil {
		t.Fatal(err)
	}
	var kinds []string
	for _, item := range plan.Items {
		if item.TrackID != 50 {
			t.Fatalf("item %+v does not name the removed track", item)
		}
		kinds = append(kinds, item.Kind)
	}
	if want := []string{"performance_data", "prepare_entry"}; !reflect.DeepEqual(kinds, want) {
		t.Fatalf("preview kinds = %v, want %v", kinds, want)
	}
	assertUndoCoverage(t, preview, u.Of(u.RestoresRemoved(2, u.UnitRow)))
	assertRows(1, 50)

	applied := runAPIJob(t, s, "library.prune", string(mustJSON(t, map[string]any{"plan_token": plan.PlanToken})))["result"].(map[string]any)
	if applied["deletedPerformanceRows"] != float64(1) || applied["deletedPrepareRows"] != float64(1) || applied["deletedDbRows"] != float64(0) {
		t.Fatalf("apply result = %v", applied)
	}
	assertRows(1)

	runAPIJob(t, s, "library.undo", `{}`)
	assertRows(1, 50)
}

func TestPruneKeepsExcludedLeftoverRows(t *testing.T) {
	s, d := leftoverLibrary(t)
	runAPIJob(t, s, "library.prune", `{"exclude":["performance:50"]}`)
	if got := trackRows(t, d, "PerformanceData"); !reflect.DeepEqual(got, []int64{1, 50}) {
		t.Fatalf("excluded performance data was removed: %v", got)
	}
	if got := trackRows(t, d, "PreparelistEntity"); !reflect.DeepEqual(got, []int64{1}) {
		t.Fatalf("prepare list = %v, want [1]", got)
	}
}

// A library that still holds leftover rows must be able to undo other changes.
func TestUndoWorksBesideLeftoverRows(t *testing.T) {
	s, d := leftoverLibrary(t)
	runAPIJob(t, s, "track.batch.update", `{"identifiers":["1"],"genre":"Techno"}`)
	runAPIJob(t, s, "library.undo", `{}`)
	var genre sql.NullString
	if err := d.QueryRow("SELECT genre FROM Track WHERE id=1").Scan(&genre); err != nil {
		t.Fatal(err)
	}
	if genre.String == "Techno" {
		t.Fatal("undo left the change in place")
	}
	if got := trackRows(t, d, "PreparelistEntity"); !reflect.DeepEqual(got, []int64{1, 50}) {
		t.Fatalf("prepare list = %v, want the leftover row untouched", got)
	}
}
