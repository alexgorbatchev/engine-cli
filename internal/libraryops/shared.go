package libraryops

import (
	"context"
	"slices"
	"sort"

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
	file = mediaPath("", file)
	media, unavailable, err := referencedMedia(ctx, self, known)
	if err != nil {
		return nil, nil, err
	}
	shared = []Library{}
	for _, lib := range media {
		if slices.Contains(lib.files, file) {
			shared = append(shared, lib.Library)
		}
	}
	return shared, unavailable, nil
}

// libraryMedia is a known library and the audio files its collection references.
type libraryMedia struct {
	Library
	files []string
}

// referencedMedia reads the files that each known library other than self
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
		tracks, _, e := scan(ctx, lib.Path)
		if e != nil {
			unavailable = append(unavailable, lib)
			continue
		}
		found := libraryMedia{Library: lib, files: make([]string, len(tracks))}
		for i, t := range tracks {
			found.files[i] = t.path
		}
		media = append(media, found)
	}
	sort.Slice(media, func(i, j int) bool { return media[i].Path < media[j].Path })
	sort.Slice(unavailable, func(i, j int) bool { return unavailable[i].Path < unavailable[j].Path })
	return media, unavailable, nil
}

// MediaByLibrary reports, by library path, the files every known library other
// than self references, and the known libraries it could not read.
func MediaByLibrary(ctx context.Context, self string, known []Library) (files map[string][]string, unavailable []string, err error) {
	media, unread, err := referencedMedia(ctx, self, known)
	if err != nil {
		return nil, nil, err
	}
	files = make(map[string][]string, len(media))
	for _, lib := range media {
		files[lib.Path] = lib.files
	}
	for _, lib := range unread {
		unavailable = append(unavailable, lib.Path)
	}
	return files, unavailable, nil
}
