package history

import (
	"context"
	"maps"
	"os"
	"path/filepath"
	"strings"

	"github.com/alexgorbatchev/engine-cli/internal/fileidentity"
	"github.com/alexgorbatchev/engine-cli/internal/mediapath"
	"github.com/alexgorbatchev/engine-cli/internal/progress"
	"zombiezen.com/go/sqlite"
	"zombiezen.com/go/sqlite/sqlitex"
)

// taggedAudioAliases binds the collection paths that reach tag-write files.
// Paths from both live and saved rows keep the binding independent of whether
// the user elects to preserve or overwrite later changes.
type taggedAudioAliases struct {
	paths    map[string]bool
	restores map[string]bool
	matched  map[string]string
}

func (a *taggedAudioAliases) restoreFor(path string) string {
	if a == nil || a.restores[path] {
		return ""
	}
	return a.matched[path]
}

func (p *undoPlan) bindTaggedAudioAliases(ctx context.Context, engine string, targets []*Entry, tagPaths map[string]bool) error {
	binding := &taggedAudioAliases{paths: make(map[string]bool), restores: make(map[string]bool)}
	images := make(map[string]bool)
	if p.expectedDB[engine] != "" {
		images[engine] = true
	}
	for _, target := range targets {
		for path, before := range target.Before.Files {
			if tagPaths[path] && before.Hash != "" && before.Hash != target.After.Files[path].Hash {
				binding.restores[path] = true
			}
		}
		before, after := target.Before.Databases[engine], target.After.Databases[engine]
		if before.Path != "" && before.Hash != after.Hash {
			images[before.Path] = true
		}
	}
	if len(binding.restores) == 0 {
		return nil
	}
	// A file-only tag record may predate the import that added its collection row.
	if _, err := os.Stat(engine); err == nil {
		images[engine] = true
	} else if !os.IsNotExist(err) {
		return err
	}
	for image := range images {
		if err := binding.collectPaths(ctx, p.library, image); err != nil {
			return err
		}
	}
	matched, err := binding.resolve(ctx)
	if err != nil {
		return err
	}
	binding.matched = matched
	p.taggedAliases = binding
	if p.expectedDB[engine] == "" && images[engine] {
		for path := range binding.paths {
			if binding.restores[path] || binding.restoreFor(path) != "" {
				// Bind the same live database whether later file edits are kept or overwritten.
				digest, err := fingerprint(ctx, engine)
				if err != nil {
					return err
				}
				p.expectedDB[engine] = digest
				break
			}
		}
	}
	return nil
}

func (a *taggedAudioAliases) collectPaths(ctx context.Context, lib, image string) error {
	c, err := open(ctx, image, sqlite.OpenReadOnly)
	if err != nil {
		return err
	}
	defer c.Close()
	if available, err := hasAudioSizes(c); err != nil || !available {
		return err
	}
	return sqlitex.ExecuteTransient(c, `SELECT DISTINCT path FROM Track WHERE path <> '' AND fileBytes > 0`, &sqlitex.ExecOptions{
		ResultFunc: func(s *sqlite.Stmt) error {
			a.paths[filepath.Clean(mediapath.Resolve(lib, s.ColumnText(0)))] = true
			return nil
		},
	})
}

// resolve tracks aliases of the directory entry a restore replaces. A hard
// link under a different name keeps its old bytes after the replacement.
func (a *taggedAudioAliases) resolve(ctx context.Context) (map[string]string, error) {
	byName := make(map[string]string)
	byIdentity := make(map[string][]string)
	matched := make(map[string]string)
	missing := false
	for path := range a.restores {
		resolved := resolvedAudioName(path, 0)
		if resolved == "" {
			resolved = path
		}
		if other := byName[resolved]; other != "" && other != path {
			return nil, undoConflict("undo changes the same audio through %s and %s; undo these operations one at a time", other, path)
		}
		byName[resolved] = path
		if path != resolved {
			matched[path] = resolved
		}
		info, err := os.Stat(resolved)
		if os.IsNotExist(err) {
			missing = true
			continue
		}
		if err != nil {
			return nil, err
		}
		id, err := fileidentity.Identity(resolved, info)
		if err != nil {
			return nil, err
		}
		for _, other := range byIdentity[id] {
			if sameAudioEntry(resolved, other) {
				return nil, undoConflict("undo changes the same audio through %s and %s; undo these operations one at a time", other, path)
			}
		}
		byIdentity[id] = append(byIdentity[id], resolved)
	}
	for path := range a.paths {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if a.restores[path] {
			continue // This exact path is already bound by the file review.
		}
		info, err := os.Stat(path)
		if err != nil {
			if missing && os.IsNotExist(err) {
				if restore := byName[resolvedAudioName(path, 0)]; restore != "" {
					matched[path] = restore
				}
			}
			continue
		}
		if !info.Mode().IsRegular() {
			continue
		}
		id, err := fileidentity.Identity(path, info)
		if err != nil || len(byIdentity[id]) == 0 {
			continue
		}
		resolved := resolvedAudioName(path, 0)
		for _, target := range byIdentity[id] {
			if resolved != "" && sameAudioEntry(resolved, target) {
				matched[path] = byName[target]
				break
			}
		}
	}
	return matched, nil
}

func (a *taggedAudioAliases) recheck(ctx context.Context) error {
	if a == nil {
		return nil
	}
	matched, err := a.resolve(ctx)
	if err != nil {
		return err
	}
	if !maps.Equal(a.matched, matched) {
		return &progress.Error{Code: UndoPlanStaleCode, Cause: undoConflict("an audio alias changed while preparing undo; review it again")}
	}
	return nil
}

// resolvedAudioName also resolves a link whose target is currently absent.
// Undo can recreate that target, including any absent parent directories.
func resolvedAudioName(path string, depth int) string {
	if depth >= 255 {
		return ""
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err == nil {
		return resolved
	}
	parent := filepath.Dir(path)
	if !os.IsNotExist(err) || parent == path {
		return ""
	}
	dir := resolvedAudioName(parent, depth+1)
	if dir == "" {
		return ""
	}
	name := filepath.Join(dir, filepath.Base(path))
	if target, err := os.Readlink(name); err == nil {
		return resolvedAudioName(mediapath.Resolve(dir, target), depth+1)
	}
	return name
}

// sameAudioEntry compares names whose existing files already have equal
// native identities. Verify case-only spellings against the filesystem so
// distinct hard links on a case-sensitive directory remain distinct.
func sameAudioEntry(first, second string) bool {
	if first == second {
		return true
	}
	firstBase, secondBase := filepath.Base(first), filepath.Base(second)
	if !strings.EqualFold(firstBase, secondBase) {
		return false
	}
	firstDir, secondDir := filepath.Dir(first), filepath.Dir(second)
	if firstDir != secondDir {
		a, errA := os.Stat(firstDir)
		b, errB := os.Stat(secondDir)
		if errA != nil || errB != nil || !os.SameFile(a, b) {
			return false
		}
	}
	if firstBase == secondBase {
		return true
	}
	entries, err := os.ReadDir(secondDir)
	if err != nil {
		return false
	}
	spellings := 0
	for _, entry := range entries {
		if strings.EqualFold(entry.Name(), firstBase) {
			spellings++
		}
	}
	return spellings == 1
}
