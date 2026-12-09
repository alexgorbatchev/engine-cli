package tags

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"

	"github.com/alexgorbatchev/engine-cli/internal/companion"
	"github.com/alexgorbatchev/engine-cli/internal/db"
	"github.com/alexgorbatchev/engine-cli/internal/progress"
)

const schemaVersion = 3

const schema = `
CREATE TABLE Metadata (id INTEGER NOT NULL PRIMARY KEY CHECK(id=1), version INTEGER NOT NULL);
INSERT INTO Metadata VALUES(1,3);
CREATE TABLE Category (id TEXT NOT NULL PRIMARY KEY, name TEXT NOT NULL, nameKey TEXT NOT NULL UNIQUE,
 position INTEGER NOT NULL DEFAULT 0, mode TEXT NOT NULL DEFAULT 'multiple' CHECK(mode IN ('multiple','single')));
CREATE TABLE Value (id TEXT NOT NULL PRIMARY KEY, categoryId TEXT NOT NULL REFERENCES Category(id) ON DELETE CASCADE,
 name TEXT NOT NULL, nameKey TEXT NOT NULL, position INTEGER NOT NULL DEFAULT 0, UNIQUE(categoryId,nameKey));
CREATE TABLE Assignment (originUUID TEXT NOT NULL, originTrackId INTEGER NOT NULL CHECK(originTrackId>0),
 valueId TEXT NOT NULL REFERENCES Value(id) ON DELETE CASCADE, PRIMARY KEY(originUUID,originTrackId,valueId));
CREATE INDEX Assignment_value ON Assignment(valueId);
CREATE TABLE TagPlaylist (id TEXT NOT NULL PRIMARY KEY, playlistId INTEGER NOT NULL UNIQUE CHECK(playlistId>0),
 name TEXT NOT NULL, queryJson TEXT NOT NULL);
`

// Read never enrolls a companion database merely because a library was browsed.
func Read(ctx context.Context, library string) (state State, err error) {
	defer func() { err = storageError(err) }()
	path, err := companion.Database(library, companion.TagsName)
	if err != nil {
		return State{}, err
	}
	if path == "" {
		return emptyState(), ctx.Err()
	}
	d, err := db.Open(path, true)
	if err != nil {
		return State{}, err
	}
	defer d.Close()
	tx, err := d.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return State{}, err
	}
	defer tx.Rollback()
	return readState(ctx, tx)
}

func storageError(err error) error {
	var coded *progress.Error
	if err == nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) || errors.As(err, &coded) {
		return err
	}
	return &progress.Error{Code: "tag_store_unavailable", Cause: err}
}

func emptyState() State {
	return State{Categories: []Category{}, Assignments: []Assignment{}}
}

// ValidateDatabase checks a snapshot before any live Engine files are restored.
func ValidateDatabase(ctx context.Context, path string) error {
	d, err := db.Open(path, true)
	if err != nil {
		return err
	}
	defer d.Close()
	tx, err := d.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := readState(ctx, tx); err != nil {
		return err
	}
	if _, err := readTagPlaylistsTx(ctx, tx); err != nil {
		return err
	}
	rows, err := tx.QueryContext(ctx, "PRAGMA foreign_key_check")
	if err != nil {
		return err
	}
	defer rows.Close()
	if rows.Next() {
		return failure("tag_store_unavailable", "custom-tag storage has invalid references")
	}
	return rows.Err()
}

func readState(ctx context.Context, tx *sql.Tx) (State, error) {
	s := emptyState()
	var version int
	if err := tx.QueryRowContext(ctx, "SELECT version FROM Metadata WHERE id=1").Scan(&version); err != nil {
		return s, fmt.Errorf("reading custom-tag schema: %w", err)
	}
	if version != 1 && version != 2 && version != schemaVersion {
		return s, failure("tag_store_unavailable", "custom-tag storage has an unsupported schema")
	}
	// Version 1 stores had no order or mode; they read in identity order as multiple-choice until a write upgrades them.
	categories, values := "SELECT id,name,'multiple' FROM Category ORDER BY id", `SELECT v.id,v.categoryId,v.name,COUNT(a.valueId) FROM Value v
 LEFT JOIN Assignment a ON a.valueId=v.id GROUP BY v.id ORDER BY v.id`
	if version >= 2 {
		categories, values = "SELECT id,name,mode FROM Category ORDER BY position,id", `SELECT v.id,v.categoryId,v.name,COUNT(a.valueId) FROM Value v
 LEFT JOIN Assignment a ON a.valueId=v.id GROUP BY v.id ORDER BY v.position,v.id`
	}
	rows, err := tx.QueryContext(ctx, categories)
	if err != nil {
		return s, err
	}
	byID := map[string]int{}
	for rows.Next() {
		c := Category{Values: []Value{}}
		if err := rows.Scan(&c.ID, &c.Name, &c.Mode); err != nil {
			rows.Close()
			return s, err
		}
		byID[c.ID] = len(s.Categories)
		s.Categories = append(s.Categories, c)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return s, err
	}
	rows, err = tx.QueryContext(ctx, values)
	if err != nil {
		return s, err
	}
	for rows.Next() {
		var v Value
		var category string
		if err := rows.Scan(&v.ID, &category, &v.Name, &v.TrackCount); err != nil {
			rows.Close()
			return s, err
		}
		i, ok := byID[category]
		if !ok {
			rows.Close()
			return s, failure("tag_store_unavailable", "custom-tag values reference a missing category")
		}
		s.Categories[i].Values = append(s.Categories[i].Values, v)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return s, err
	}
	rows, err = tx.QueryContext(ctx, "SELECT originUUID,originTrackId,valueId FROM Assignment ORDER BY originUUID,originTrackId,valueId")
	if err != nil {
		return s, err
	}
	defer rows.Close()
	for rows.Next() {
		var a Assignment
		if err := rows.Scan(&a.OriginUUID, &a.OriginTrackID, &a.ValueID); err != nil {
			return s, err
		}
		s.Assignments = append(s.Assignments, a)
	}
	return s, rows.Err()
}

// upgrade brings an older store to the current schema inside a write, keeping its
// identity order as the saved order and every category multiple-choice.
func upgrade(ctx context.Context, tx *sql.Tx) error {
	var version int
	if err := tx.QueryRowContext(ctx, "SELECT version FROM Metadata WHERE id=1").Scan(&version); err != nil {
		return err
	}
	if version == schemaVersion {
		return nil
	}
	if version < 2 {
		if _, err := tx.ExecContext(ctx, `ALTER TABLE Category ADD COLUMN position INTEGER NOT NULL DEFAULT 0;
ALTER TABLE Category ADD COLUMN mode TEXT NOT NULL DEFAULT 'multiple' CHECK(mode IN ('multiple','single'));
ALTER TABLE Value ADD COLUMN position INTEGER NOT NULL DEFAULT 0;
UPDATE Category SET position=(SELECT COUNT(*) FROM Category c WHERE c.id<Category.id);
UPDATE Value SET position=(SELECT COUNT(*) FROM Value v WHERE v.categoryId=Value.categoryId AND v.id<Value.id);
UPDATE Metadata SET version=2 WHERE id=1;`); err != nil {
			return err
		}
	}
	if version < 3 {
		if _, err := tx.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS TagPlaylist (id TEXT NOT NULL PRIMARY KEY, playlistId INTEGER NOT NULL UNIQUE CHECK(playlistId>0),
 name TEXT NOT NULL, queryJson TEXT NOT NULL);
UPDATE Metadata SET version=3 WHERE id=1;`); err != nil {
			return err
		}
	}
	return nil
}

func List(ctx context.Context, library string) (*Taxonomy, error) {
	s, err := Read(ctx, library)
	if err != nil {
		return nil, err
	}
	if len(s.Assignments) == 0 {
		return taxonomy(s, nil), nil
	}
	present, err := companion.Origins(ctx, filepath.Join(library, "Database2", "m.db"))
	if err != nil {
		return nil, err
	}
	return taxonomy(s, present), nil
}

func taxonomy(s State, present map[companion.Origin]bool) *Taxonomy {
	storedRevision := revision(s)
	_, unavailable := missingAssignments(s, present)
	counts := map[string]map[companion.Origin]bool{}
	for _, a := range s.Assignments {
		origin := companion.Origin{UUID: a.OriginUUID, ID: a.OriginTrackID}
		if present[origin] {
			if counts[a.ValueID] == nil {
				counts[a.ValueID] = map[companion.Origin]bool{}
			}
			counts[a.ValueID][origin] = true
		}
	}
	for i := range s.Categories {
		valueIDs := map[string]bool{}
		for j := range s.Categories[i].Values {
			v := &s.Categories[i].Values[j]
			v.TrackCount = len(counts[v.ID])
			valueIDs[v.ID] = true
		}
		held := map[companion.Origin]int{}
		for _, a := range s.Assignments {
			origin := companion.Origin{UUID: a.OriginUUID, ID: a.OriginTrackID}
			if valueIDs[a.ValueID] && present[origin] {
				held[origin]++
			}
		}
		conflicts := 0
		for _, n := range held {
			if n > 1 {
				conflicts++
			}
		}
		s.Categories[i].ConflictTracks = conflicts
	}
	return &Taxonomy{Revision: storedRevision, Categories: s.Categories, UnavailableTracks: unavailable}
}
