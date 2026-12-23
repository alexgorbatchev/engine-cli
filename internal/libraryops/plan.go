package libraryops

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sort"

	"github.com/alexgorbatchev/engine-cli/internal/diskspace"
	"github.com/alexgorbatchev/engine-cli/internal/progress"
)

func validate(opts Options) error {
	if opts.Path == "" {
		return fmt.Errorf("library path is required")
	}
	switch opts.Action {
	case "delete":
	case "move":
		if opts.Destination == "" {
			return fmt.Errorf("destination is required")
		}
	case "aggregate":
		if opts.Mode != "copy" && opts.Mode != "move" {
			return fmt.Errorf("mode must be copy or move")
		}
		if opts.SharedMode != "copy" && opts.SharedMode != "move" {
			return fmt.Errorf("shared_mode must be copy or move")
		}
	default:
		return fmt.Errorf("unknown library action")
	}
	return nil
}

func Preview(ctx context.Context, opts Options, known []Library) (*Plan, error) {
	if opts.Mode == "" {
		opts.Mode = "copy"
	}
	if opts.SharedMode == "" {
		opts.SharedMode = "copy"
	}
	if err := validate(opts); err != nil {
		return nil, err
	}
	path, err := Path(ctx, opts.Path)
	if err != nil {
		return nil, err
	}
	directory, err := os.Lstat(filepath.Join(path, "Database2"))
	if err != nil {
		return nil, err
	}
	if directory.Mode()&os.ModeSymlink != 0 {
		return nil, fmt.Errorf("managed database directory must not be a symbolic link")
	}
	dbInfo, err := os.Lstat(filepath.Join(path, "Database2", "m.db"))
	if err != nil {
		return nil, err
	}
	if dbInfo.Mode()&os.ModeSymlink != 0 {
		return nil, fmt.Errorf("managed library database must not be a symbolic link")
	}
	tracks, hash, err := scan(ctx, path)
	if err != nil {
		return nil, err
	}
	p := &Plan{Path: path, Action: opts.Action, Applicable: true, Files: []File{}, AffectedLibraries: []Library{}, UnavailableLibraries: []Library{}, Warnings: []string{}, databases: map[string]string{}}
	p.databases[path] = hash
	if opts.Action == "move" {
		p.Destination, err = MoveDestination(path, opts.Destination)
		if err != nil {
			return nil, err
		}
	}
	entries := mediaEntries{}
	resolved := map[string]bool{}
	for i := range tracks {
		// A move stores each file's resolved path, which Engine DJ allows only once.
		if resolved[tracks[i].path] && opts.Action == "move" && p.Applicable {
			p.Applicable = false
			p.Warnings = append(p.Warnings, "duplicate_track_files")
		}
		resolved[tracks[i].path] = true
		tracks[i].path = entries.canonical(tracks[i].path)
	}
	shared := map[string][]Library{}
	seen := map[string]bool{path: true}
	for _, lib := range known {
		lib.Path = mediaPath("", lib.Path)
		if seen[lib.Path] {
			continue
		}
		seen[lib.Path] = true
		if info, e := os.Stat(filepath.Join(lib.Path, "Database2", "m.db")); e == nil && os.SameFile(dbInfo, info) && opts.Action != "delete" {
			p.Applicable = false
			p.Warnings = append(p.Warnings, "shared_database")
		}
		if inside(path, lib.Path) || inside(lib.Path, path) {
			p.Applicable = false
			p.Warnings = append(p.Warnings, "overlapping_library")
		}
		other, hash, e := scan(ctx, lib.Path)
		if e != nil {
			p.UnavailableLibraries = append(p.UnavailableLibraries, lib)
			continue
		}
		p.databases[lib.Path] = hash
		references := map[string]bool{}
		for _, t := range other {
			media := entries.canonical(t.path)
			if !references[media] {
				shared[media] = append(shared[media], lib)
				references[media] = true
			}
		}
	}
	byPath := map[string]*File{}
	// Engine DJ stores a path only once per collection, so tracks that spell one
	// file differently cannot all take its single new path.
	respelled := map[string][]*File{}
	for _, t := range tracks {
		if f := byPath[t.path]; f != nil {
			if t.stored == f.stored || opts.Action != "aggregate" || f.Action == "keep" {
				f.IDs = append(f.IDs, t.id)
				continue
			}
			extra := respelled[t.path]
			if i := slices.IndexFunc(extra, func(e *File) bool { return e.stored == t.stored }); i >= 0 {
				extra[i].IDs = append(extra[i].IDs, t.id)
				continue
			}
			// Gathering gives each of these tracks its own copy of the file.
			own := *f
			own.IDs, own.Title, own.Artist, own.stored, own.Action = []int64{t.id}, t.title, t.artist, t.stored, "copy"
			own.Destination = gatheredPath(path, t.path, t.path+"\x00"+t.stored)
			if own.present, err = checkGathered(ctx, path, own); err != nil {
				return nil, err
			}
			respelled[t.path] = append(extra, &own)
			continue
		}
		f := &File{Path: t.path, IDs: []int64{t.id}, Title: t.title, Artist: t.artist, Libraries: shared[t.path], Action: "keep", stored: t.stored}
		if f.Libraries == nil {
			f.Libraries = []Library{}
		}
		switch opts.Action {
		case "delete":
			if opts.DeleteMedia && !(opts.KeepShared && (len(f.Libraries) > 0 || len(p.UnavailableLibraries) > 0)) {
				f.Action = "delete"
			}
		case "aggregate":
			if !inside(path, t.path) {
				f.Destination = gatheredPath(path, t.path, t.path)
				f.Action = opts.Mode
				if opts.Mode == "move" && opts.SharedMode == "copy" && (len(f.Libraries) > 0 || len(p.UnavailableLibraries) > 0) {
					f.Action = "copy"
				}
			}
		case "move":
			if inside(path, t.path) {
				f.Action = "move"
				rel, _ := filepath.Rel(path, t.path)
				f.Destination = filepath.Join(p.Destination, rel)
			}
		}
		f.Hash, f.Size, err = digestWithSize(ctx, t.path)
		if os.IsNotExist(err) {
			f.Missing = true
			f.Action = "keep"
			if opts.Action == "aggregate" {
				p.Applicable = false
				p.Warnings = append(p.Warnings, "missing_media")
			}
		} else if err != nil {
			return nil, err
		}
		if f.Destination != "" && opts.Action == "aggregate" {
			if f.present, err = checkGathered(ctx, path, *f); err != nil {
				return nil, err
			}
		}
		byPath[t.path] = f
	}
	files := slices.Collect(maps.Values(byPath))
	for _, extra := range respelled {
		files = append(files, extra...)
	}
	affected := map[string]Library{}
	for _, f := range files {
		p.Files = append(p.Files, *f)
		if f.Action == "copy" || f.Action == "move" {
			p.RequiredBytes += f.Size
		}
		if (opts.Action == "delete" && opts.DeleteMedia) || (opts.Action == "aggregate" && !inside(path, f.Path)) || (opts.Action == "move" && inside(path, f.Path)) {
			for _, lib := range f.Libraries {
				affected[lib.Path] = lib
			}
		}
	}
	for _, lib := range affected {
		p.AffectedLibraries = append(p.AffectedLibraries, lib)
	}
	if len(p.UnavailableLibraries) > 0 {
		p.Warnings = append(p.Warnings, "unavailable_libraries")
		if (opts.Action == "delete" && opts.DeleteMedia && !opts.KeepShared) || (opts.Action == "aggregate" && opts.Mode == "move" && opts.SharedMode == "move") || opts.Action == "move" {
			p.Applicable = false
		}
	}
	if opts.Action == "delete" {
		if err = planDelete(ctx, p); err != nil {
			return nil, err
		}
	}
	sort.Slice(p.Files, func(i, j int) bool {
		if p.Files[i].Path != p.Files[j].Path {
			return p.Files[i].Path < p.Files[j].Path
		}
		return p.Files[i].Destination < p.Files[j].Destination
	})
	sort.Slice(p.AffectedLibraries, func(i, j int) bool { return p.AffectedLibraries[i].Path < p.AffectedLibraries[j].Path })
	sort.Slice(p.UnavailableLibraries, func(i, j int) bool { return p.UnavailableLibraries[i].Path < p.UnavailableLibraries[j].Path })
	opts.Path = path
	opts.Destination = p.Destination
	opts.DryRun = false
	opts.PlanToken = ""
	opts.ConfirmPath = ""
	input, err := json.Marshal(struct {
		Options   Options
		Plan      *Plan
		Databases map[string]string
	}{opts, p, p.databases})
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(input)
	p.PlanToken = hex.EncodeToString(sum[:])
	p.UndoCoverage = p.undoCoverage()
	// Query destination free space after hashing the plan token so background OS
	// free-space drift never invalidates a reviewed plan.
	freeTarget := path
	if opts.Action == "move" && p.Destination != "" {
		freeTarget = filepath.Dir(p.Destination)
	}
	if opts.Action == "aggregate" || opts.Action == "move" {
		if avail, availErr := diskspace.Available(freeTarget); availErr == nil {
			p.DestinationFreeBytes = &avail
		}
	}
	return p, nil
}

// gatheredPath is the deterministic path under Media that key's audio gathers to.
func gatheredPath(library, media, key string) string {
	hash := sha256.Sum256([]byte(key))
	return filepath.Join(library, "Media", hex.EncodeToString(hash[:]), filepath.Base(media))
}

// checkGathered refuses a gathered file's unsafe destination and reports whether
// it already holds the same media.
func checkGathered(ctx context.Context, library string, f File) (present bool, err error) {
	for target := f.Destination; target != library; target = filepath.Dir(target) {
		info, err := os.Lstat(target)
		if err != nil && !os.IsNotExist(err) {
			return false, err
		}
		if err == nil && info.Mode()&os.ModeSymlink != 0 {
			return false, fmt.Errorf("media destination must not contain symbolic links")
		}
	}
	hash, err := digest(ctx, f.Destination)
	if os.IsNotExist(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if hash != f.Hash {
		return false, fmt.Errorf("destination contains different media")
	}
	return true, nil
}

// MoveDestination validates a vacant canonical move target before acquiring
// replacement ownership, and is repeated by the current collection preview.
func MoveDestination(source, destination string) (string, error) {
	if destination == "" {
		return "", fmt.Errorf("destination is required")
	}
	path, err := filepath.Abs(destination)
	if err != nil {
		return "", err
	}
	parent, err := filepath.EvalSymlinks(filepath.Dir(path))
	if err != nil {
		return "", fmt.Errorf("destination parent must exist: %w", err)
	}
	path = filepath.Join(parent, filepath.Base(path))
	if inside(source, path) || inside(path, source) {
		return "", fmt.Errorf("library locations must not overlap")
	}
	if _, err := os.Lstat(path); !os.IsNotExist(err) {
		return "", fmt.Errorf("destination must not exist")
	}
	return path, nil
}

func Check(ctx context.Context, opts Options, known []Library) (*Plan, error) {
	p, err := Preview(ctx, opts, known)
	if err != nil {
		return nil, err
	}
	if !p.Applicable {
		return nil, &progress.Error{Code: "library_plan_blocked", Cause: fmt.Errorf("library changes require resolving the preview warnings")}
	}
	if opts.PlanToken == "" || opts.PlanToken != p.PlanToken {
		return nil, &progress.Error{Code: "stale_library_plan", Cause: fmt.Errorf("preview the current library and confirm its plan token")}
	}
	if opts.Action == "delete" && opts.ConfirmPath != p.Path {
		return nil, &progress.Error{Code: "library_confirmation_mismatch", Cause: fmt.Errorf("type the complete library path exactly")}
	}
	return p, nil
}
