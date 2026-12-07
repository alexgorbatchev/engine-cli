package history

import (
	"context"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"

	"github.com/alexgorbatchev/engine-cli/internal/progress"
)

// UndoSharedAudioCode identifies a size-changing tag restore that cannot
// safely leave other collections' stored file sizes alone.
const UndoSharedAudioCode = "undo_shared_audio"

// PeerMediaLookup supplies other collections' audio paths and names the
// collections that were unavailable during the lookup.
type PeerMediaLookup func(context.Context) (files map[string][]string, unavailable []string, err error)

// Undo owns just one collection. Refuse a restore that would change the
// on-disk size seen by a peer rather than leave its database out of date.
func (p *undoPlan) checkSharedTagAudio(ctx context.Context, dir string, tags map[string]bool, lookup PeerMediaLookup) error {
	if lookup == nil {
		return nil
	}
	aliases := &taggedAudioAliases{paths: make(map[string]bool), restores: make(map[string]bool)}
	for path, state := range p.files {
		if !tags[path] || state.Hash == "" {
			continue
		}
		saved, err := os.Stat(filepath.Join(dir, "objects", state.Hash))
		if err != nil {
			return err
		}
		current, err := os.Stat(path)
		if err != nil && !os.IsNotExist(err) {
			return err
		}
		if current == nil || saved.Size() != current.Size() {
			aliases.restores[path] = true
		}
	}
	if len(aliases.restores) == 0 {
		return nil
	}
	peers, unavailable, err := lookup(ctx)
	if err != nil {
		return sharedTagAudioError("could not check other collections: %w", err)
	}
	if len(unavailable) != 0 {
		return sharedTagAudioError("could not check audio in collection %s", unavailable[0])
	}
	for _, paths := range peers {
		for _, path := range paths {
			aliases.paths[path] = true
		}
	}
	matched, err := aliases.resolve(ctx)
	if err != nil {
		return err
	}
	for _, library := range slices.Sorted(maps.Keys(peers)) {
		for _, path := range peers[library] {
			if aliases.restores[path] || matched[path] != "" {
				return sharedTagAudioError("restoring %s changes the size of audio also used by %s", path, library)
			}
		}
	}
	return nil
}

func sharedTagAudioError(format string, args ...any) error {
	return &progress.Error{Code: UndoSharedAudioCode, Cause: fmt.Errorf(format, args...)}
}
