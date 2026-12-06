package track

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"

	"github.com/alexgorbatchev/engine-cli/internal/db"
	"github.com/alexgorbatchev/engine-cli/internal/fileidentity"
	"github.com/alexgorbatchev/engine-cli/internal/history"
	"github.com/alexgorbatchev/engine-cli/internal/mediapath"
)

// What a removal that deletes audio did with the track's file.
const (
	FileDeleted    = "deleted"
	FileNotDeleted = "not_deleted"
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
	path        string
}

// MediaLookup reports the files every other known library references, by
// library path, and the known libraries it could not read.
type MediaLookup func(ctx context.Context) (files map[string][]string, unavailable []string, err error)

// media is one physical file and the tracks of this library that refer to it.
type media struct {
	retained  map[int64]bool
	libraries []string
	removals  []*Removal // Removed in this request and not yet settled.
}

// Remover removes the tracks of one request. It deletes a file only after the
// removal of the last track that refers to it was committed, so neither a
// request that stops early nor a failed deletion leaves a retained track
// without its audio.
type Remover struct {
	database    *sql.DB
	deleteFiles bool
	paths       map[int64]string
	media       map[int64]*media
	removed     []*media
	unavailable []string
	// Paths that cannot be resolved might name any file: those of this
	// library's retained tracks, and whether another library has one.
	unresolved      map[int64]bool
	otherUnresolved bool
	keys            map[string]string
	reviewed        map[string]removalFile
}

// NewRemover reads what this library and the other known libraries refer to
// when the removal also deletes audio.
func NewRemover(ctx context.Context, database *sql.DB, libDir string, deleteFiles bool, lookup MediaLookup) (*Remover, error) {
	if database == nil {
		return nil, fmt.Errorf("database cannot be nil")
	}
	r := &Remover{database: database, deleteFiles: deleteFiles, paths: map[int64]string{}, media: map[int64]*media{}, unresolved: map[int64]bool{}, keys: map[string]string{}}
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
			key, ok := r.key(path)
			if !ok {
				r.otherUnresolved = true
			} else if m := files[key]; m != nil && !slices.Contains(m.libraries, library) {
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
		r.paths[id] = path
		key, ok := r.key(path)
		if !ok {
			r.unresolved[id] = true
			continue
		}
		m := files[key]
		if m == nil {
			m = &media{retained: map[int64]bool{}}
			files[key] = m
		}
		m.retained[id] = true
		r.media[id] = m
	}
	return files, rows.Err()
}

// key names a physical file, so symbolic links, hard links and other spellings
// of one file are equal. A file that does not exist is named by its path. It
// reports false when the path cannot be resolved for any other reason.
func (r *Remover) key(path string) (string, bool) {
	path = removalPath(path)
	if path == "" {
		return "", false
	}
	real, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "path:" + filepath.Clean(path), errors.Is(err, fs.ErrNotExist)
	}
	if key, ok := r.keys[real]; ok {
		return key, true
	}
	key := "path:" + real
	info, err := os.Stat(real)
	if err == nil {
		var id string
		if id, err = fileidentity.Identity(real, info); err == nil {
			key = "file:" + id
		}
	}
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return "", false
	}
	r.keys[real] = key
	return key, true
}

func (r *Remover) findTrack(ctx context.Context, identifier string) (*db.Track, error) {
	t, err := db.FindTrack(ctx, r.database, identifier)
	if err != nil {
		return nil, fmt.Errorf("finding track %q: %w", identifier, err)
	}
	if t == nil {
		return nil, fmt.Errorf("track %q not found in collection", identifier)
	}
	return t, nil
}

// Remove removes one track. Its file outcome is final once Finish returned.
func (r *Remover) Remove(ctx context.Context, identifier string) (*Removal, error) {
	t, err := r.findTrack(ctx, identifier)
	if err != nil {
		return nil, err
	}
	removal := &Removal{TrackID: t.ID, Title: t.Title.String, path: r.paths[t.ID]}
	if removal.Title == "" {
		removal.Title = t.Filename.String
	}
	if err := db.DeleteTrack(ctx, r.database, t.ID); err != nil {
		return nil, err
	}
	if !r.deleteFiles {
		return removal, nil
	}
	if r.unresolved[t.ID] {
		delete(r.unresolved, t.ID)
		removal.File, removal.Unavailable = FileUnverified, r.unavailable
		return removal, nil
	}
	m := r.media[t.ID]
	if m == nil {
		removal.File = FileMissing
		return removal, nil
	}
	delete(m.retained, t.ID)
	if _, err := os.Lstat(removal.path); os.IsNotExist(err) {
		removal.File = FileMissing
	} else {
		m.removals = append(m.removals, removal)
	}
	if r.unused(m) && r.verified() {
		r.settle(ctx, m)
	} else {
		r.removed = append(r.removed, m)
	}
	return removal, nil
}

// Finish settles the files the request's removals left undecided. Call it once
// after the last removal, also when the request failed or was cancelled.
func (r *Remover) Finish(ctx context.Context) {
	for _, m := range r.removed {
		r.settle(ctx, m)
	}
	r.removed = nil
}

// unused reports whether no known reference to the file remains.
func (r *Remover) unused(m *media) bool { return len(m.retained) == 0 && len(m.libraries) == 0 }

// verified reports whether every remaining reference could be resolved.
func (r *Remover) verified() bool {
	return len(r.unavailable) == 0 && len(r.unresolved) == 0 && !r.otherUnresolved
}

// settle decides a file once for all its removed tracks, deleting it when
// nothing left may use it.
func (r *Remover) settle(ctx context.Context, m *media) {
	removals := m.removals
	if len(removals) == 0 {
		return
	}
	m.removals = nil
	if r.unused(m) && r.verified() {
		// Once per name, so history never records one as absent because
		// another spelling of it was just deleted.
		deleted := map[string]bool{}
		for _, removal := range removals {
			removal.File = FileNotDeleted
			entry := directoryEntry(removal.path)
			if entry == "" {
				continue
			}
			if _, tried := deleted[entry]; !tried {
				deleted[entry] = r.matchesReview(entry) && deleteAudio(ctx, entry)
			}
			if deleted[entry] {
				removal.File = FileDeleted
			}
		}
		return
	}
	outcome, tracks := FileUnverified, make([]int64, 0, len(m.retained))
	if !r.unused(m) {
		outcome = FileShared
	}
	for id := range m.retained {
		tracks = append(tracks, id)
	}
	slices.Sort(tracks)
	for _, removal := range removals {
		removal.File, removal.SharedTracks, removal.SharedWith, removal.Unavailable = outcome, tracks, m.libraries, r.unavailable
	}
}

// directoryEntry resolves the folder before joining the leaf, which deleting
// the path removes. Split preserves parent segments until symlinks are resolved.
func directoryEntry(path string) string {
	folder, name := filepath.Split(removalPath(path))
	if name == "" || name == "." || name == ".." {
		return ""
	}
	folder, err := filepath.EvalSymlinks(folder)
	if err != nil {
		return ""
	}
	return filepath.Join(folder, name)
}

// Win32 normalizes ordinary paths before following links. Go's symlink
// walker resolves components in order, so give it the normalized path.
func removalPath(path string) string {
	if runtime.GOOS != "windows" || path == "" {
		return path
	}
	canonical, err := filepath.Abs(path)
	if err != nil {
		return ""
	}
	return canonical
}

// deleteAudio deletes one name of a file and reports whether it is gone. The
// track already left the collection, so a name that history cannot preserve, or
// that cannot be deleted, stays on disk.
func deleteAudio(ctx context.Context, path string) bool {
	if history.Preserve(ctx, path) != nil {
		return false
	}
	err := os.Remove(path)
	return err == nil || os.IsNotExist(err)
}
