package track

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"slices"

	"github.com/alexgorbatchev/engine-cli/internal/db"
	"github.com/alexgorbatchev/engine-cli/internal/fileidentity"
	"github.com/alexgorbatchev/engine-cli/internal/history"
	"github.com/alexgorbatchev/engine-cli/internal/mediapath"
)

// What a removal that deletes audio did with the track's file.
const (
	FileDeleted    = "deleted"
	FileShared     = "shared"
	FileUnverified = "unverified"
	FileMissing    = "missing"
)

// Removal reports one removed track. File is empty unless the removal also
// deletes audio.
type Removal struct {
	TrackID int64  `json:"track_id"`
	File    string `json:"file,omitempty"`
	// SharedTracks are the tracks of this library still using a kept file.
	SharedTracks []int64 `json:"shared_tracks,omitempty"`
	// SharedWith are the other known libraries using a kept file.
	SharedWith []string `json:"shared_with,omitempty"`
	// Unavailable are the known libraries that could not be read to check.
	Unavailable []string `json:"unavailable,omitempty"`
	Title       string   `json:"-"`
}

// MediaLookup reports the files every other known library references, by
// library path, and the known libraries it could not read.
type MediaLookup func(ctx context.Context) (files map[string][]string, unavailable []string, err error)

// media is one physical file and the tracks of this library that refer to it.
type media struct {
	retained  map[int64]bool
	libraries []string
	paths     []string // Left by tracks already removed in this request.
	removals  []*Removal
}

// Remover removes the tracks of one request. It deletes a file only with the
// last track that refers to it, so a request that stops early never leaves a
// retained track without its audio.
type Remover struct {
	database    *sql.DB
	deleteFiles bool
	paths       map[int64]string
	media       map[int64]*media
	unavailable []string
	keys        map[string]string
}

// NewRemover reads what this library and the other known libraries refer to
// when the removal also deletes audio.
func NewRemover(ctx context.Context, database *sql.DB, libDir string, deleteFiles bool, lookup MediaLookup) (*Remover, error) {
	if database == nil {
		return nil, fmt.Errorf("database cannot be nil")
	}
	r := &Remover{database: database, deleteFiles: deleteFiles, paths: map[int64]string{}, media: map[int64]*media{}, keys: map[string]string{}}
	if !deleteFiles {
		return r, nil
	}
	if lookup == nil {
		return nil, fmt.Errorf("deleting audio requires checking the other known libraries")
	}
	files, err := r.readTracks(ctx, libDir)
	if err != nil {
		return nil, err
	}
	known, unavailable, err := lookup(ctx)
	if err != nil {
		return nil, fmt.Errorf("checking other libraries for shared audio: %w", err)
	}
	r.unavailable = unavailable
	for library, paths := range known {
		for _, path := range paths {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			if m := files[r.key(path)]; m != nil && !slices.Contains(m.libraries, library) {
				m.libraries = append(m.libraries, library)
			}
		}
	}
	for _, m := range files {
		slices.Sort(m.libraries)
	}
	return r, nil
}

func (r *Remover) readTracks(ctx context.Context, libDir string) (map[string]*media, error) {
	rows, err := r.database.QueryContext(ctx, "SELECT id,path FROM Track WHERE path<>''")
	if err != nil {
		return nil, fmt.Errorf("reading audio paths: %w", err)
	}
	defer rows.Close()
	files := map[string]*media{}
	for rows.Next() {
		var id int64
		var stored string
		if err := rows.Scan(&id, &stored); err != nil {
			return nil, fmt.Errorf("reading audio paths: %w", err)
		}
		path := mediapath.Resolve(libDir, stored)
		key := r.key(path)
		m := files[key]
		if m == nil {
			m = &media{retained: map[int64]bool{}}
			files[key] = m
		}
		m.retained[id] = true
		r.paths[id], r.media[id] = path, m
	}
	return files, rows.Err()
}

// key names a physical file, so symbolic links, hard links and other spellings
// of one file are equal. A file that cannot be observed is named by its path.
func (r *Remover) key(path string) string {
	real := filepath.Clean(path)
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		real = resolved
	}
	if key, ok := r.keys[real]; ok {
		return key
	}
	key := "path:" + real
	if info, err := os.Stat(real); err == nil {
		if id, err := fileidentity.Identity(real, info); err == nil {
			key = "file:" + id
		}
	}
	r.keys[real] = key
	return key
}

// Remove removes one track. Later removals of the same Remover update the
// returned outcome until the request ends.
func (r *Remover) Remove(ctx context.Context, identifier string) (*Removal, error) {
	t, err := db.FindTrack(ctx, r.database, identifier)
	if err != nil {
		return nil, fmt.Errorf("finding track %q: %w", identifier, err)
	}
	if t == nil {
		return nil, fmt.Errorf("track %q not found in collection", identifier)
	}
	removal := &Removal{TrackID: t.ID, Title: t.Title.String}
	if removal.Title == "" {
		removal.Title = t.Filename.String
	}
	if !r.deleteFiles {
		return removal, db.DeleteTrack(ctx, r.database, t.ID, nil)
	}
	m, path := r.media[t.ID], r.paths[t.ID]
	if m == nil {
		removal.File = FileMissing
		return removal, db.DeleteTrack(ctx, r.database, t.ID, nil)
	}
	if _, err := os.Lstat(path); os.IsNotExist(err) {
		removal.File = FileMissing
	}
	// The removed track is the last use of the file, under any of its names.
	last := len(m.retained) == 1 && len(m.libraries) == 0 && len(r.unavailable) == 0
	var doomed []string
	if last {
		doomed = filesToDelete(m.paths, path)
		if err := history.Preserve(ctx, doomed...); err != nil {
			return nil, err
		}
	}
	if err := db.DeleteTrack(ctx, r.database, t.ID, func() error { return deleteAudio(doomed) }); err != nil {
		return nil, err
	}
	delete(m.retained, t.ID)
	if removal.File != FileMissing {
		m.paths = append(m.paths, path)
		m.removals = append(m.removals, removal)
	}
	r.settle(m, last)
	return removal, nil
}

// settle reports the same outcome for every removed track of one file.
func (r *Remover) settle(m *media, deleted bool) {
	tracks := make([]int64, 0, len(m.retained))
	for id := range m.retained {
		tracks = append(tracks, id)
	}
	slices.Sort(tracks)
	for _, removal := range m.removals {
		removal.File, removal.SharedTracks, removal.SharedWith, removal.Unavailable = FileDeleted, nil, nil, nil
		if deleted {
			continue
		}
		removal.File, removal.SharedTracks, removal.SharedWith, removal.Unavailable = FileShared, tracks, m.libraries, r.unavailable
		if len(tracks) == 0 && len(m.libraries) == 0 {
			removal.File = FileUnverified
		}
	}
}

// filesToDelete lists the distinct names a file leaves, the track's own last:
// deleting another name can then fail without harming the track it belongs to.
func filesToDelete(others []string, own string) []string {
	names := []string{}
	seen := map[string]bool{directoryEntry(own): true}
	for _, path := range others {
		if entry := directoryEntry(path); !seen[entry] {
			seen[entry] = true
			names = append(names, path)
		}
	}
	return append(names, own)
}

// directoryEntry resolves a path's folder but not its last name, which is what
// deleting the path removes.
func directoryEntry(path string) string {
	if folder, err := filepath.EvalSymlinks(filepath.Dir(path)); err == nil {
		return filepath.Join(folder, filepath.Base(path))
	}
	return filepath.Clean(path)
}

func deleteAudio(paths []string) error {
	for _, path := range paths {
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("deleting audio file %q: %w", path, err)
		}
	}
	return nil
}
