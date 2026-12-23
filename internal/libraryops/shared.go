package libraryops

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"sort"

	"github.com/alexgorbatchev/engine-cli/internal/mediapath"
	"github.com/alexgorbatchev/engine-cli/internal/state"
)

// Known lists the libraries that shared-media checks read: every one this
// machine knows, hidden ones included, except deleted and moved ones.
func Known(entries []state.Library) []Library {
	known := make([]Library, 0, len(entries))
	for _, lib := range entries {
		if !lib.Retired {
			known = append(known, Library{Path: lib.Path, Name: lib.Name})
		}
	}
	return known
}

// SharedWith reports the known libraries, other than self, whose collections
// reference file, and the known libraries it could not read. Moving or removing
// a shared file breaks those libraries, and an unreadable library might share it.
func SharedWith(ctx context.Context, file, self string, known []Library) (shared, unavailable []Library, err error) {
	entries := mediaEntries{}
	file = entries.canonical(mediaPath("", file))
	media, unavailable, err := referencedMedia(ctx, self, known)
	if err != nil {
		return nil, nil, err
	}
	shared = []Library{}
	for _, lib := range media {
		if slices.ContainsFunc(lib.tracks, func(t trackPath) bool { return entries.canonical(t.path) == file }) {
			shared = append(shared, lib.Library)
		}
	}
	return shared, unavailable, nil
}

// libraryMedia is a known library and the tracks with audio in its collection.
type libraryMedia struct {
	Library
	tracks []trackPath
}

// referencedMedia reads the tracks that each known library other than self
// references, and reports the known libraries it could not read. Both follow
// library path order.
func referencedMedia(ctx context.Context, self string, known []Library) (media []libraryMedia, unavailable []Library, err error) {
	seen := map[string]bool{mediaPath("", self): true}
	media, unavailable = []libraryMedia{}, []Library{}
	for _, lib := range known {
		if err := ctx.Err(); err != nil {
			return nil, nil, err
		}
		lib.Path = mediaPath("", lib.Path)
		if seen[lib.Path] {
			continue
		}
		seen[lib.Path] = true
		tracks, e := readPeerPaths(ctx, lib.Path)
		if e != nil {
			unavailable = append(unavailable, lib)
			continue
		}
		media = append(media, libraryMedia{Library: lib, tracks: tracks})
	}
	sort.Slice(media, func(i, j int) bool { return media[i].Path < media[j].Path })
	sort.Slice(unavailable, func(i, j int) bool { return unavailable[i].Path < unavailable[j].Path })
	return media, unavailable, nil
}

// MediaByLibrary reports, by library path, the audio paths every known library
// other than self references, with their symbolic links, and the known libraries
// it could not read. Another root of self's own database is self.
func MediaByLibrary(ctx context.Context, self string, known []Library) (files map[string][]string, unavailable []string, err error) {
	if own, err := os.Stat(databasePath(self)); err == nil {
		known = slices.DeleteFunc(slices.Clone(known), func(lib Library) bool {
			other, err := os.Stat(databasePath(lib.Path))
			return err == nil && os.SameFile(own, other)
		})
	}
	media, unread, err := referencedMedia(ctx, self, known)
	if err != nil {
		return nil, nil, err
	}
	files = make(map[string][]string, len(media))
	for _, lib := range media {
		for _, t := range lib.tracks {
			files[lib.Path] = append(files[lib.Path], mediapath.Resolve(lib.Path, t.stored))
		}
	}
	for _, lib := range unread {
		unavailable = append(unavailable, lib.Path)
	}
	return files, unavailable, nil
}

func databasePath(lib string) string { return filepath.Join(lib, "Database2", "m.db") }
