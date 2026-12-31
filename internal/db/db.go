package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"github.com/alexgorbatchev/engine-cli/internal/identity"
	"github.com/alexgorbatchev/engine-cli/internal/progress"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

const databaseTimeout = 5 * time.Second

// Open opens an Engine DJ SQLite database.
func Open(path string, readonly ...bool) (*sql.DB, error) {
	if path == "" {
		return nil, fmt.Errorf("empty database path")
	}

	absolute, err := filepath.Abs(path)
	if err != nil {
		return nil, fmt.Errorf("resolving database path: %w", err)
	}
	uriPath := filepath.ToSlash(absolute)
	if !strings.HasPrefix(uriPath, "/") {
		uriPath = "/" + uriPath
	}
	uri := url.URL{Scheme: "file", Path: uriPath}
	// Apply to every physical connection opened by the database/sql pool.
	query := url.Values{"mode": {"rwc"}, "_pragma": {fmt.Sprintf("busy_timeout(%d)", databaseTimeout.Milliseconds())}}
	if len(readonly) > 0 && readonly[0] {
		query.Set("mode", "ro")
	}
	uri.RawQuery = query.Encode()

	database, err := sql.Open("sqlite", uri.String())
	if err != nil {
		return nil, fmt.Errorf("opening database %s: %w", path, err)
	}

	// Validate connectivity
	ctx, cancel := context.WithTimeout(context.Background(), databaseTimeout)
	defer cancel()

	if err := database.PingContext(ctx); err != nil {
		_ = database.Close()
		return nil, fmt.Errorf("pinging database %s: %w", path, err)
	}

	return database, nil
}

// InitSchema creates the necessary Engine DJ schema tables for synthetic tests.
func InitSchema(ctx context.Context, database *sql.DB) error {
	schema := `
	CREATE TABLE IF NOT EXISTS Information (id INTEGER PRIMARY KEY, uuid TEXT);
	INSERT OR IGNORE INTO Information(id,uuid) VALUES(1,'fixture');
	CREATE TABLE IF NOT EXISTS Track (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		playOrder INTEGER,
		length INTEGER,
		bpm INTEGER,
		year INTEGER,
		path TEXT,
		filename TEXT,
		bitrate INTEGER,
		bpmAnalyzed REAL,
		albumArtId INTEGER,
		fileBytes INTEGER,
		title TEXT,
		artist TEXT,
		album TEXT,
		genre TEXT,
		comment TEXT,
		label TEXT,
		composer TEXT,
		remixer TEXT,
		key INTEGER,
		rating INTEGER,
		albumArt TEXT,
		fileType TEXT,
		isAnalyzed BOOLEAN,
		isAvailable BOOLEAN,
		dateAdded DATETIME,
		lastEditTime DATETIME,
		albumArtSourceHash CHAR(40),
		originDatabaseUuid TEXT,
		originTrackId INTEGER
	);
	CREATE TRIGGER IF NOT EXISTS trigger_after_insert_Track_fix_origin AFTER INSERT ON Track
	WHEN IFNULL(NEW.originTrackId,0)=0 OR IFNULL(NEW.originDatabaseUuid,'')=''
	BEGIN
		UPDATE Track SET originTrackId=NEW.id,originDatabaseUuid=(SELECT uuid FROM Information) WHERE id=NEW.id;
	END;

	CREATE TABLE IF NOT EXISTS AlbumArt (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		hash TEXT,
		albumArt BLOB
	);

	CREATE TABLE IF NOT EXISTS Playlist (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		title TEXT,
		parentListId INTEGER,
		isPersisted BOOLEAN,
		nextListId INTEGER,
		lastEditTime DATETIME,
		isExplicitlyExported BOOLEAN
	);

	CREATE TABLE IF NOT EXISTS PlaylistEntity (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		listId INTEGER,
		trackId INTEGER,
		databaseUuid TEXT,
		nextEntityId INTEGER,
		membershipReference INTEGER
	);
	CREATE TABLE IF NOT EXISTS Smartlist (
		listUuid TEXT NOT NULL PRIMARY KEY, title TEXT, parentPlaylistPath TEXT,
		nextPlaylistPath TEXT, nextListUuid TEXT, rules TEXT, lastEditTime DATETIME,
		UNIQUE(title,parentPlaylistPath), UNIQUE(parentPlaylistPath,nextPlaylistPath,nextListUuid)
	);
	`
	tx, err := database.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("starting schema initialization: %w", err)
	}
	defer tx.Rollback() // A committed transaction is already closed.
	_, err = tx.ExecContext(ctx, schema)
	if err != nil {
		return fmt.Errorf("initializing schema: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("committing schema initialization: %w", err)
	}
	return nil
}

// GetAllTracks retrieves all tracks from the database.
func GetAllTracks(ctx context.Context, database *sql.DB) ([]Track, error) {
	return getTracks(ctx, database, "", nil)
}

// GetTracksByIDs reads explicit members in collection order in one bound query.
func GetTracksByIDs(ctx context.Context, database *sql.DB, ids []int64) ([]Track, error) {
	encoded, err := json.Marshal(ids)
	if err != nil {
		return nil, err
	}
	return getTracks(ctx, database, "WHERE id IN (SELECT value FROM json_each(?))", []any{string(encoded)})
}

func getTracks(ctx context.Context, database *sql.DB, where string, args []any) ([]Track, error) {
	query := `
		SELECT id, playOrder, length, bpm, year, path, filename, bitrate, bpmAnalyzed,
		       albumArtId, fileBytes, title, artist, album, genre, comment, label,
		       composer, remixer, key, rating, albumArt, fileType, isAnalyzed, isAvailable,
		       CAST(lastEditTime AS TEXT), albumArtSourceHash,
		       CASE WHEN typeof(dateAdded) = 'integer' AND dateAdded BETWEEN 0 AND 253402300799 THEN dateAdded END
		FROM Track
 ` + where + `
		ORDER BY id ASC;
	`
	rows, err := database.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("querying tracks: %w", err)
	}
	defer rows.Close()

	var tracks []Track
	for rows.Next() {
		var t Track
		err := rows.Scan(
			&t.ID, &t.PlayOrder, &t.Length, &t.BPM, &t.Year, &t.Path, &t.Filename, &t.Bitrate, &t.BPMAnalyzed,
			&t.AlbumArtID, &t.FileBytes, &t.Title, &t.Artist, &t.Album, &t.Genre, &t.Comment, &t.Label,
			&t.Composer, &t.Remixer, &t.Key, &t.Rating, &t.AlbumArt, &t.FileType, &t.IsAnalyzed, &t.IsAvailable,
			&t.LastEditTime, &t.AlbumArtSourceHash, &t.DateAdded,
		)
		if err != nil {
			return nil, fmt.Errorf("scanning track: %w", err)
		}
		tracks = append(tracks, t)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterating tracks: %w", err)
	}

	populateArtworkAvailability(ctx, database, tracks)
	return tracks, nil
}

// GetTrackByID retrieves a single track by its ID.
func GetTrackByID(ctx context.Context, database *sql.DB, id int64) (*Track, error) {
	t, err := ReadTrackByID(ctx, database, id)
	if err != nil || t == nil {
		return t, err
	}
	populated := []Track{*t}
	populateArtworkAvailability(ctx, database, populated)
	return &populated[0], nil
}

// ReadTrackByID reads the stored row on the caller's existing connection or transaction.
func ReadTrackByID(ctx context.Context, database Reader, id int64) (*Track, error) {
	query := `
		SELECT id, playOrder, length, bpm, year, path, filename, bitrate, bpmAnalyzed,
		       albumArtId, fileBytes, title, artist, album, genre, comment, label,
		       composer, remixer, key, rating, albumArt, fileType, isAnalyzed, isAvailable,
		       CAST(lastEditTime AS TEXT), albumArtSourceHash,
		       CASE WHEN typeof(dateAdded) = 'integer' AND dateAdded BETWEEN 0 AND 253402300799 THEN dateAdded END
		FROM Track
		WHERE id = ?;
	`
	row := database.QueryRowContext(ctx, query, id)
	var t Track
	err := row.Scan(
		&t.ID, &t.PlayOrder, &t.Length, &t.BPM, &t.Year, &t.Path, &t.Filename, &t.Bitrate, &t.BPMAnalyzed,
		&t.AlbumArtID, &t.FileBytes, &t.Title, &t.Artist, &t.Album, &t.Genre, &t.Comment, &t.Label,
		&t.Composer, &t.Remixer, &t.Key, &t.Rating, &t.AlbumArt, &t.FileType, &t.IsAnalyzed, &t.IsAvailable,
		&t.LastEditTime, &t.AlbumArtSourceHash, &t.DateAdded,
	)
	if err != nil {
		if err == sql.ErrNoRows {
			return nil, nil
		}
		return nil, fmt.Errorf("getting track %d: %w", id, err)
	}
	return &t, nil
}

// UpdateTrackMetadata updates a track's metadata, path, fileBytes, and lastEditTime.
func UpdateTrackMetadata(ctx context.Context, database Executor, t *Track) error {
	nowISO := time.Now().UTC().Format("2006-01-02T15:04:05.000Z")
	query := `
		UPDATE Track
		SET title = ?,
		    artist = ?,
		    album = ?,
		    genre = ?,
		    year = ?,
		    comment = ?,
		    path = ?,
		    filename = ?,
		    fileBytes = ?,
		    albumArtId = ?,
		    albumArt = ?,
		    albumArtSourceHash = ?,
		    lastEditTime = ?
		WHERE id = ?;
	`
	_, err := database.ExecContext(ctx, query,
		t.Title, t.Artist, t.Album, t.Genre, t.Year, t.Comment,
		t.Path, t.Filename, t.FileBytes, t.AlbumArtID, t.AlbumArt, t.AlbumArtSourceHash,
		nowISO, t.ID,
	)
	if err != nil {
		return fmt.Errorf("updating track %d: %w", t.ID, err)
	}
	return nil
}

// GetAllPlaylists retrieves all playlists and folders from the database.
func GetAllPlaylists(ctx context.Context, database *sql.DB) ([]Playlist, error) {
	rows, err := playlistRows(ctx, database)
	if err != nil {
		return nil, err
	}
	byID := make(map[int64]Playlist, len(rows))
	var parents []int64
	for _, p := range rows {
		byID[p.ID] = p.Playlist
		if len(parents) == 0 || parents[len(parents)-1] != p.ParentListID {
			parents = append(parents, p.ParentListID)
		}
	}
	var playlists []Playlist
	for _, parent := range parents {
		order, err := siblingOrder(rows, parent)
		if err != nil {
			return nil, err
		}
		for _, id := range order {
			playlists = append(playlists, byID[id])
		}
	}
	return playlists, nil
}

// GetPlaylistTracks retrieves all tracks that belong to a specific playlist ID.
func GetPlaylistTracks(ctx context.Context, database *sql.DB, listID int64) ([]Track, error) {
	query := `
		SELECT pe.id, pe.nextEntityId, t.id, t.playOrder, t.length, t.bpm, t.year, t.path, t.filename, t.bitrate, t.bpmAnalyzed,
		       t.albumArtId, t.fileBytes, t.title, t.artist, t.album, t.genre, t.comment, t.label,
		       t.composer, t.remixer, t.key, t.rating, t.albumArt, t.fileType, t.isAnalyzed, t.isAvailable,
		       CAST(t.lastEditTime AS TEXT), t.albumArtSourceHash,
		       CASE WHEN typeof(t.dateAdded) = 'integer' AND t.dateAdded BETWEEN 0 AND 253402300799 THEN t.dateAdded END
		FROM PlaylistEntity pe
		LEFT JOIN Track t ON t.originTrackId = pe.trackId AND t.originDatabaseUuid = pe.databaseUuid
		WHERE pe.listId = ?;
	`
	rows, err := database.QueryContext(ctx, query, listID)
	if err != nil {
		return nil, fmt.Errorf("querying playlist tracks for list %d: %w", listID, err)
	}
	defer rows.Close()

	links := make(map[int64]int64)
	byEntity := make(map[int64]Track)
	for rows.Next() {
		var t Track
		var entityID int64
		var nextID, trackID sql.NullInt64
		err := rows.Scan(
			&entityID, &nextID, &trackID, &t.PlayOrder, &t.Length, &t.BPM, &t.Year, &t.Path, &t.Filename, &t.Bitrate, &t.BPMAnalyzed,
			&t.AlbumArtID, &t.FileBytes, &t.Title, &t.Artist, &t.Album, &t.Genre, &t.Comment, &t.Label,
			&t.Composer, &t.Remixer, &t.Key, &t.Rating, &t.AlbumArt, &t.FileType, &t.IsAnalyzed, &t.IsAvailable,
			&t.LastEditTime, &t.AlbumArtSourceHash, &t.DateAdded,
		)
		if err != nil {
			return nil, fmt.Errorf("scanning playlist track: %w", err)
		}
		if _, duplicate := links[entityID]; duplicate {
			return nil, &progress.Error{Code: "playlist_membership_order_invalid", Cause: fmt.Errorf("membership origin resolves ambiguously")}
		}
		links[entityID] = nextID.Int64
		if trackID.Valid {
			t.ID = trackID.Int64
			byEntity[entityID] = t
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterating playlist tracks: %w", err)
	}

	order, err := OrderPlaylistMemberships(links)
	if err != nil {
		return nil, err
	}
	var tracks []Track
	for _, id := range order {
		if track, exists := byEntity[id]; exists {
			tracks = append(tracks, track)
		}
	}
	populateArtworkAvailability(ctx, database, tracks)
	return tracks, nil
}

// GetAllAlbumArt retrieves all entries from the AlbumArt table.
func GetAllAlbumArt(ctx context.Context, database *sql.DB) ([]AlbumArtRecord, error) {
	query := `
		SELECT id, hash, albumArt
		FROM AlbumArt
		ORDER BY id ASC;
	`
	rows, err := database.QueryContext(ctx, query)
	if err != nil {
		return nil, fmt.Errorf("querying album art: %w", err)
	}
	defer rows.Close()

	var records []AlbumArtRecord
	for rows.Next() {
		var r AlbumArtRecord
		var hashNull sql.NullString
		if err := rows.Scan(&r.ID, &hashNull, &r.AlbumArt); err != nil {
			return nil, fmt.Errorf("scanning album art: %w", err)
		}
		r.Hash = hashNull.String
		records = append(records, r)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterating album art: %w", err)
	}

	return records, nil
}

// UpdateAlbumArtByID updates an existing AlbumArt row directly by its ID.
func UpdateAlbumArtByID(ctx context.Context, database *sql.DB, id int64, hash string, blob []byte) error {
	_, err := database.ExecContext(ctx, "UPDATE AlbumArt SET hash = ?, albumArt = ? WHERE id = ?", hash, blob, id)
	if err != nil {
		return fmt.Errorf("updating album art %d: %w", id, err)
	}
	return nil
}

// InsertOrUpdateAlbumArt inserts or updates an album art record by hash.
func InsertOrUpdateAlbumArt(ctx context.Context, database *sql.DB, hash string, blob []byte) (int64, error) {
	var existingID int64
	err := database.QueryRowContext(ctx, "SELECT id FROM AlbumArt WHERE hash = ?", hash).Scan(&existingID)
	if err == nil {
		// Update existing blob if needed
		_, updateErr := database.ExecContext(ctx, "UPDATE AlbumArt SET albumArt = ? WHERE id = ?", blob, existingID)
		if updateErr != nil {
			return 0, fmt.Errorf("updating album art %d: %w", existingID, updateErr)
		}
		return existingID, nil
	} else if err != sql.ErrNoRows {
		return 0, fmt.Errorf("checking album art hash: %w", err)
	}

	// Insert new
	res, insertErr := database.ExecContext(ctx, "INSERT INTO AlbumArt (hash, albumArt) VALUES (?, ?)", hash, blob)
	if insertErr != nil {
		return 0, fmt.Errorf("inserting album art: %w", insertErr)
	}
	id, errID := res.LastInsertId()
	if errID != nil {
		return 0, fmt.Errorf("getting inserted album art id: %w", errID)
	}
	return id, nil
}

// FindPlaylist finds a playlist by library-scoped numeric ID.
func FindPlaylist(ctx context.Context, database *sql.DB, idOrTitle string) (*Playlist, error) {
	if database == nil {
		return nil, fmt.Errorf("database cannot be nil")
	}
	idOrTitle = strings.TrimSpace(idOrTitle)
	if strings.HasPrefix(idOrTitle, "eng:") {
		id, err := identity.ResolveDatabase(ctx, database, "playlist", idOrTitle)
		if err != nil {
			return nil, err
		}
		idOrTitle = strconv.FormatInt(id, 10)
	}
	if idOrTitle == "" {
		return nil, fmt.Errorf("empty playlist identifier")
	}

	// Try numeric ID first
	if id, err := strconv.ParseInt(idOrTitle, 10, 64); err == nil && id > 0 {
		var p Playlist
		err := database.QueryRowContext(ctx, "SELECT id, title, parentListId FROM Playlist WHERE id = ?", id).
			Scan(&p.ID, &p.Title, &p.ParentListID)
		if err == nil {
			return &p, nil
		} else if err != sql.ErrNoRows {
			return nil, fmt.Errorf("querying playlist by id %d: %w", id, err)
		}
	}

	if id, err := strconv.ParseInt(idOrTitle, 10, 64); err != nil || id <= 0 {
		return nil, fmt.Errorf("playlist identifier must be a positive numeric ID; list playlists to choose an ID")
	}

	return nil, nil
}

// CreatePlaylist creates a new playlist or folder in the Playlist table.
func CreatePlaylist(ctx context.Context, database Executor, title string, parentListID int64, isFolder bool) (int64, error) {
	if database == nil {
		return 0, fmt.Errorf("database cannot be nil")
	}
	title = strings.TrimSpace(title)
	if title == "" {
		return 0, fmt.Errorf("playlist title cannot be empty")
	}

	if parentListID > 0 {
		var parentExists bool
		err := database.QueryRowContext(ctx, "SELECT 1 FROM Playlist WHERE id = ?", parentListID).Scan(&parentExists)
		if err != nil {
			if err == sql.ErrNoRows {
				return 0, fmt.Errorf("parent playlist ID %d does not exist", parentListID)
			}
			return 0, fmt.Errorf("checking parent playlist: %w", err)
		}
	}

	// Engine uses the same persisted row for playlists and folders. Its insert
	// triggers link the new tail (nextListId=0) into the parent's sibling chain.
	query := "INSERT INTO Playlist (title, parentListId, isPersisted, nextListId, lastEditTime, isExplicitlyExported) VALUES (?, ?, 1, 0, ?, 1)"
	res, err := database.ExecContext(ctx, query, title, parentListID, time.Now().UTC().Format(time.RFC3339Nano))
	if err != nil {
		return 0, fmt.Errorf("creating playlist %q: %w", title, err)
	}

	id, err := res.LastInsertId()
	if err != nil {
		return 0, fmt.Errorf("getting inserted playlist id: %w", err)
	}

	return id, nil
}

// DeletePlaylist deletes a playlist and its associated PlaylistEntity records.
// If the playlist has children and force is false, it returns an error.
func DeletePlaylist(ctx context.Context, database *sql.DB, id int64, force bool) error {
	if database == nil {
		return fmt.Errorf("database cannot be nil")
	}

	tx, err := database.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	rows, err := playlistRows(ctx, tx)
	if err != nil {
		return err
	}
	paths, err := playlistPaths(rows)
	if err != nil {
		return err
	}
	path, exists := paths[id]
	if !exists || id == 0 {
		return fmt.Errorf("playlist ID %d not found", id)
	}
	var source playlistRow
	childCount := 0
	for _, p := range rows {
		if p.ID == id {
			source = p
		}
		if p.ParentListID == id {
			childCount++
		}
	}
	var smartlistCount int
	hasSaved, err := hasSmartlistTable(ctx, tx)
	if err != nil {
		return err
	}
	if hasSaved {
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM Smartlist WHERE parentPlaylistPath=?`, path).Scan(&smartlistCount); err != nil {
			return fmt.Errorf("checking Smartlist children: %w", err)
		}
	}
	childCount += smartlistCount
	if childCount > 0 && !force {
		return &progress.Error{Code: "playlist_not_empty", Cause: fmt.Errorf("playlist ID %d contains child playlists or saved Smartlists; use --force to delete them recursively", id)}
	}
	if err := unlinkSmartlistPredecessor(ctx, tx, source, paths); err != nil {
		return err
	}
	// Delete descendants first so minimal synthetic schemas and Engine's
	// recursive deletion trigger have the same final membership boundary.
	var allToDelete []int64
	children := make(map[int64][]int64)
	for _, p := range rows {
		children[p.ParentListID] = append(children[p.ParentListID], p.ID)
	}
	var collect func(int64)
	collect = func(parent int64) {
		for _, child := range children[parent] {
			collect(child)
		}
		allToDelete = append(allToDelete, parent)
	}
	collect(id)
	for _, delID := range allToDelete {
		// Titles may contain semicolons, so a path prefix does not establish
		// ancestry. Delete saved lists only at identity-selected parent paths.
		if hasSaved {
			if _, err := tx.ExecContext(ctx, `DELETE FROM Smartlist WHERE parentPlaylistPath=?`, paths[delID]); err != nil {
				return err
			}
		}
		if _, err := tx.ExecContext(ctx, "DELETE FROM PlaylistEntity WHERE listId = ?", delID); err != nil {
			return fmt.Errorf("deleting playlist entities for %d: %w", delID, err)
		}
		if _, err := tx.ExecContext(ctx, "DELETE FROM Playlist WHERE id = ?", delID); err != nil {
			return fmt.Errorf("deleting playlist %d: %w", delID, err)
		}
	}

	if _, err := tx.ExecContext(ctx, `UPDATE Playlist SET nextListId=? WHERE parentListId=? AND nextListId=?`, source.next, source.ParentListID, id); err != nil {
		return err
	}
	return tx.Commit()
}

// AddTrackToPlaylist adds a track to a playlist, maintaining the linked list in PlaylistEntity.
func AddTrackToPlaylist(ctx context.Context, database Executor, listID int64, trackID int64) (int64, error) {
	id, _, err := AddTrackToPlaylistChecked(ctx, database, listID, trackID)
	return id, err
}

// AddTrackToPlaylistChecked adds a track to a playlist and reports whether a new
// PlaylistEntity row was inserted (false when the track was already a member).
func AddTrackToPlaylistChecked(ctx context.Context, database Executor, listID int64, trackID int64) (int64, bool, error) {
	if database == nil {
		return 0, false, fmt.Errorf("database cannot be nil")
	}
	if connection, ok := database.(*sql.DB); ok {
		tx, err := connection.BeginTx(ctx, nil)
		if err != nil {
			return 0, false, fmt.Errorf("starting membership insertion: %w", err)
		}
		defer tx.Rollback()
		id, added, err := addTrackToPlaylistChecked(ctx, tx, listID, trackID)
		if err != nil {
			return 0, false, err
		}
		if err := tx.Commit(); err != nil {
			return 0, false, fmt.Errorf("committing membership insertion: %w", err)
		}
		return id, added, nil
	}
	return addTrackToPlaylistChecked(ctx, database, listID, trackID)
}

func addTrackToPlaylistChecked(ctx context.Context, database Executor, listID int64, trackID int64) (int64, bool, error) {
	var pExists bool
	err := database.QueryRowContext(ctx, "SELECT 1 FROM Playlist WHERE id = ?", listID).Scan(&pExists)
	if err != nil {
		if err == sql.ErrNoRows {
			return 0, false, &progress.Error{Code: "playlist_not_found", Cause: fmt.Errorf("playlist ID %d not found", listID)}
		}
		return 0, false, fmt.Errorf("checking playlist %d: %w", listID, err)
	}

	var originID int64
	var originUUID string
	err = database.QueryRowContext(ctx, "SELECT originTrackId, originDatabaseUuid FROM Track WHERE id = ?", trackID).Scan(&originID, &originUUID)
	if err != nil {
		if err == sql.ErrNoRows {
			return 0, false, &progress.Error{Code: "track_not_found", Cause: fmt.Errorf("track ID %d not found", trackID)}
		}
		return 0, false, fmt.Errorf("checking track %d: %w", trackID, err)
	}

	// Check if already in playlist
	var existingEntityID int64
	err = database.QueryRowContext(ctx, "SELECT id FROM PlaylistEntity WHERE listId = ? AND trackId = ? AND databaseUuid = ?", listID, originID, originUUID).Scan(&existingEntityID)
	if err == nil {
		return existingEntityID, false, nil // already present
	} else if err != sql.ErrNoRows {
		return 0, false, fmt.Errorf("checking existing playlist entity: %w", err)
	}

	// Find the current tail entity (where nextEntityId = 0 or last entity by id)
	var tailID int64
	err = database.QueryRowContext(ctx, "SELECT id FROM PlaylistEntity WHERE listId = ? AND (nextEntityId = 0 OR nextEntityId IS NULL) ORDER BY id DESC LIMIT 1", listID).Scan(&tailID)
	if err != nil && err != sql.ErrNoRows {
		return 0, false, fmt.Errorf("finding playlist tail: %w", err)
	}

	res, err := database.ExecContext(ctx, "INSERT INTO PlaylistEntity (listId, trackId, databaseUuid, nextEntityId, membershipReference) VALUES (?, ?, ?, 0, 0)", listID, originID, originUUID)
	if err != nil {
		return 0, false, fmt.Errorf("inserting playlist entity: %w", err)
	}

	newID, err := res.LastInsertId()
	if err != nil {
		return 0, false, fmt.Errorf("getting inserted entity id: %w", err)
	}

	if tailID > 0 && tailID != newID {
		if _, err := database.ExecContext(ctx, "UPDATE PlaylistEntity SET nextEntityId = ? WHERE id = ?", newID, tailID); err != nil {
			return 0, false, fmt.Errorf("linking playlist tail: %w", err)
		}
	}

	return newID, true, nil
}

// RemoveTrackFromPlaylist removes a track from a playlist and relinks adjacent PlaylistEntities.
func RemoveTrackFromPlaylist(ctx context.Context, database *sql.DB, listID int64, trackID int64) error {
	if database == nil {
		return fmt.Errorf("database cannot be nil")
	}
	tx, err := database.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("starting membership removal: %w", err)
	}
	defer tx.Rollback()
	if err := removeTrackFromPlaylist(ctx, tx, listID, trackID); err != nil {
		return err
	}
	return tx.Commit()
}

func removeTrackFromPlaylist(ctx context.Context, database Executor, listID int64, trackID int64) error {
	var entityID int64
	var nextEntityID sql.NullInt64
	err := database.QueryRowContext(ctx, `SELECT pe.id, pe.nextEntityId FROM PlaylistEntity pe
	JOIN Track t ON t.originTrackId=pe.trackId AND t.originDatabaseUuid=pe.databaseUuid
	WHERE pe.listId=? AND t.id=?`, listID, trackID).Scan(&entityID, &nextEntityID)
	if err != nil {
		if err == sql.ErrNoRows {
			return &progress.Error{Code: "track_not_in_playlist", Cause: fmt.Errorf("track ID %d not found in playlist %d", trackID, listID)}
		}
		return fmt.Errorf("checking track in playlist: %w", err)
	}

	// Relink previous node to nextEntityID
	var targetNext int64
	if nextEntityID.Valid {
		targetNext = nextEntityID.Int64
	}
	if _, err := database.ExecContext(ctx, "UPDATE PlaylistEntity SET nextEntityId = ? WHERE listId = ? AND nextEntityId = ?", targetNext, listID, entityID); err != nil {
		return fmt.Errorf("relinking playlist entity %d: %w", entityID, err)
	}

	// Delete target entity
	_, err = database.ExecContext(ctx, "DELETE FROM PlaylistEntity WHERE id = ?", entityID)
	if err != nil {
		return fmt.Errorf("deleting playlist entity %d: %w", entityID, err)
	}

	return nil
}

// MoveTrackInPlaylist moves a track membership from srcListID to dstListID.
func MoveTrackInPlaylist(ctx context.Context, database *sql.DB, srcListID int64, dstListID int64, trackID int64) error {
	_, _, err := MoveTrackInPlaylistChecked(ctx, database, srcListID, dstListID, trackID)
	return err
}

// MoveTrackInPlaylistChecked moves a track from srcListID to dstListID and reports
// whether membership changed and whether the track was already in dstListID.
func MoveTrackInPlaylistChecked(ctx context.Context, database *sql.DB, srcListID int64, dstListID int64, trackID int64) (bool, bool, error) {
	if srcListID == dstListID {
		return false, true, nil
	}
	if database == nil {
		return false, false, fmt.Errorf("database cannot be nil")
	}
	tx, err := database.BeginTx(ctx, nil)
	if err != nil {
		return false, false, fmt.Errorf("starting membership move: %w", err)
	}
	defer tx.Rollback()
	if err := removeTrackFromPlaylist(ctx, tx, srcListID, trackID); err != nil {
		return false, false, fmt.Errorf("removing from source playlist: %w", err)
	}
	_, added, err := addTrackToPlaylistChecked(ctx, tx, dstListID, trackID)
	if err != nil {
		return false, false, fmt.Errorf("adding to destination playlist: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return false, false, err
	}
	return true, !added, nil
}

// InsertTrack inserts a new Track record into the Track table and returns its ID.
func InsertTrack(ctx context.Context, database Executor, t *Track) (int64, error) {
	if database == nil {
		return 0, fmt.Errorf("database cannot be nil")
	}
	nowISO := time.Now().UTC().Format("2006-01-02T15:04:05.000Z")
	t.LastEditTime = sql.NullString{String: nowISO, Valid: true}

	query := `
		INSERT INTO Track (
			playOrder, length, bpm, year, path, filename, bitrate, bpmAnalyzed,
			albumArtId, fileBytes, title, artist, album, genre, comment, label,
			composer, remixer, key, rating, albumArt, fileType, isAnalyzed, isAvailable,
			lastEditTime, albumArtSourceHash
		) VALUES (
			?, ?, ?, ?, ?, ?, ?, ?,
			?, ?, ?, ?, ?, ?, ?, ?,
			?, ?, ?, ?, ?, ?, ?, ?,
			?, ?
		);
	`
	res, err := database.ExecContext(ctx, query,
		t.PlayOrder, t.Length, t.BPM, t.Year, t.Path, t.Filename, t.Bitrate, t.BPMAnalyzed,
		t.AlbumArtID, t.FileBytes, t.Title, t.Artist, t.Album, t.Genre, t.Comment, t.Label,
		t.Composer, t.Remixer, t.Key, t.Rating, t.AlbumArt, t.FileType, t.IsAnalyzed, t.IsAvailable,
		t.LastEditTime, t.AlbumArtSourceHash,
	)
	if err != nil {
		return 0, fmt.Errorf("inserting track: %w", err)
	}

	id, err := res.LastInsertId()
	if err != nil {
		return 0, fmt.Errorf("getting inserted track id: %w", err)
	}
	t.ID = id
	return id, nil
}

// DeleteTrack deletes a track with its playlist, prepare list and performance rows.
func DeleteTrack(ctx context.Context, database *sql.DB, id int64) error {
	if database == nil {
		return fmt.Errorf("database cannot be nil")
	}

	tx, err := database.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("starting deletion of track %d: %w", id, err)
	}
	defer tx.Rollback()

	if _, err := tx.ExecContext(ctx, `DELETE FROM PlaylistEntity WHERE (trackId,databaseUuid) IN
	(SELECT originTrackId,originDatabaseUuid FROM Track WHERE id=?)`, id); err != nil {
		return fmt.Errorf("deleting playlist entities for track %d: %w", id, err)
	}

	// Engine's schema cascades these rows with the track, which SQLite only
	// does with foreign keys enabled. Older libraries may lack a table.
	for _, table := range []string{"PerformanceData", "PreparelistEntity"} {
		var exists bool
		if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name=?)", table).Scan(&exists); err != nil {
			return fmt.Errorf("inspecting %s: %w", table, err)
		}
		if !exists {
			continue
		}
		if _, err := tx.ExecContext(ctx, "DELETE FROM "+table+" WHERE trackId = ?", id); err != nil {
			return fmt.Errorf("deleting %s rows for track %d: %w", table, id, err)
		}
	}

	result, err := tx.ExecContext(ctx, "DELETE FROM Track WHERE id = ?", id)
	if err != nil {
		return fmt.Errorf("deleting track %d: %w", id, err)
	}
	deleted, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("checking deletion of track %d: %w", id, err)
	}
	if deleted == 0 {
		return fmt.Errorf("track ID %d not found", id)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("committing deletion of track %d: %w", id, err)
	}

	return nil
}

// FindTrack finds a track by numeric ID or its exact stored path.
func FindTrack(ctx context.Context, database *sql.DB, idOrPath string) (*Track, error) {
	if database == nil {
		return nil, fmt.Errorf("database cannot be nil")
	}
	idOrPath = strings.TrimSpace(idOrPath)
	if strings.HasPrefix(idOrPath, "eng:") {
		id, err := identity.ResolveDatabase(ctx, database, "track", idOrPath)
		if err != nil {
			return nil, err
		}
		return GetTrackByID(ctx, database, id)
	}
	if idOrPath == "" {
		return nil, fmt.Errorf("empty track identifier")
	}

	// Try numeric ID first
	if id, err := strconv.ParseInt(idOrPath, 10, 64); err == nil && id > 0 {
		t, err := GetTrackByID(ctx, database, id)
		if err != nil {
			return nil, err
		}
		return t, nil
	}

	t, err := ReadTrackByPath(ctx, database, idOrPath)
	if err != nil || t == nil {
		return t, err
	}
	populated := []Track{*t}
	populateArtworkAvailability(ctx, database, populated)
	return &populated[0], nil
}

// ReadTrackByPath reads the stored row by exact path on the caller's connection or transaction.
func ReadTrackByPath(ctx context.Context, database Reader, path string) (*Track, error) {
	query := `
		SELECT id, playOrder, length, bpm, year, path, filename, bitrate, bpmAnalyzed,
		       albumArtId, fileBytes, title, artist, album, genre, comment, label,
		       composer, remixer, key, rating, albumArt, fileType, isAnalyzed, isAvailable,
		       CAST(lastEditTime AS TEXT), albumArtSourceHash,
		       CASE WHEN typeof(dateAdded) = 'integer' AND dateAdded BETWEEN 0 AND 253402300799 THEN dateAdded END
		FROM Track
		WHERE path = ?;
	`
	row := database.QueryRowContext(ctx, query, path)
	var t Track
	err := row.Scan(
		&t.ID, &t.PlayOrder, &t.Length, &t.BPM, &t.Year, &t.Path, &t.Filename, &t.Bitrate, &t.BPMAnalyzed,
		&t.AlbumArtID, &t.FileBytes, &t.Title, &t.Artist, &t.Album, &t.Genre, &t.Comment, &t.Label,
		&t.Composer, &t.Remixer, &t.Key, &t.Rating, &t.AlbumArt, &t.FileType, &t.IsAnalyzed, &t.IsAvailable,
		&t.LastEditTime, &t.AlbumArtSourceHash, &t.DateAdded,
	)
	if err != nil {
		if err == sql.ErrNoRows {
			return nil, nil
		}
		return nil, fmt.Errorf("finding track %q: %w", path, err)
	}
	return &t, nil
}

// DeleteAlbumArt removes an AlbumArt row by ID.
func DeleteAlbumArt(ctx context.Context, database *sql.DB, id int64) error {
	_, err := database.ExecContext(ctx, "DELETE FROM AlbumArt WHERE id = ?", id)
	if err != nil {
		return fmt.Errorf("deleting album art %d: %w", id, err)
	}
	return nil
}
