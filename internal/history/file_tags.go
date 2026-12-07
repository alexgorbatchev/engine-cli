package history

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"slices"
	"time"
)

// FileTagComparison reports the readable tag values a reviewed file replacement
// changes. Undo and Redo still restore the complete file, including its cover.
type FileTagComparison struct {
	Available bool          `json:"available"`
	Changes   []FieldChange `json:"changes,omitempty"`
}

func comparesFileTags(operation string) bool {
	switch operation {
	case "track.tags.edit", "track.tags.update", "track.artwork.embed", "track.artwork.write":
		return true
	default:
		return false
	}
}

// reviewedTagPaths follows the records an Undo reversed. Old, retained Undo
// records can also identify a tag path when the original record has expired.
func reviewedTagPaths(lib string, all []Entry, targets []*Entry) map[string]bool {
	byID := make(map[string]*Entry, len(all))
	for i := range all {
		byID[all[i].ID] = &all[i]
	}
	paths := make(map[string]bool)
	seen := make(map[string]bool)
	pending := slices.Clone(targets)
	for len(pending) > 0 {
		e := pending[len(pending)-1]
		pending = pending[:len(pending)-1]
		if e == nil || seen[e.ID] {
			continue
		}
		seen[e.ID] = true
		if comparesFileTags(e.Operation) && e.After != nil {
			for _, path := range changedKeys(e.Before.Files, e.After.Files) {
				paths[path] = true
			}
		}
		for _, audio := range e.TaggedAudio {
			paths[audio.Path] = true
		}
		// These paths only select comparisons. The plan supplies both actual
		// file locations, and no previously stored field value can be shown.
		var hints []struct {
			Path string `json:"path"`
		}
		if json.Unmarshal(e.LegacyFileChanges, &hints) == nil {
			for _, hint := range hints {
				path := filepath.FromSlash(hint.Path)
				if filepath.IsLocal(path) {
					path = filepath.Join(lib, path)
				}
				paths[path] = true
			}
		}
		pending = append(pending, byID[e.UndoOf])
		for _, id := range e.UndoOfIDs {
			pending = append(pending, byID[id])
		}
	}
	return paths
}

func compareFileTags(ctx context.Context, dir, path string, targets []*Entry) *FileTagComparison {
	// A grouped Force replays the newest change first; its last snapshot
	// for this file determines exactly which bytes it will put back.
	var before fileState
	for _, target := range targets {
		if target.Before.Files[path] != target.After.Files[path] {
			before = target.Before.Files[path]
		}
	}
	return compareFileTagBytes(ctx, dir, path, before)
}

func compareFileTagBytes(ctx context.Context, dir, path string, restoredFile fileState) *FileTagComparison {
	if restoredFile.Hash == "" || ctx.Err() != nil {
		return &FileTagComparison{}
	}
	probeContext, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	current, err := readFileTags(probeContext, path)
	if err != nil {
		return &FileTagComparison{}
	}
	restored, err := readFileTags(probeContext, filepath.Join(dir, "objects", restoredFile.Hash))
	if err != nil {
		return &FileTagComparison{}
	}

	comparison := &FileTagComparison{Available: true}
	keys := make(map[string]bool)
	for name := range current {
		keys[name] = true
	}
	for name := range restored {
		keys[name] = true
	}
	ordered := make([]string, 0, len(keys))
	for name := range keys {
		ordered = append(ordered, name)
	}
	slices.Sort(ordered)
	for _, key := range ordered {
		now, haveCurrent := current[key]
		old, haveRestored := restored[key]
		if haveCurrent == haveRestored && now == old {
			continue
		}
		change := FieldChange{Field: key}
		if haveCurrent {
			change.From = now
		}
		if haveRestored {
			change.To = old
		}
		comparison.Changes = append(comparison.Changes, change)
	}
	return comparison
}

func readFileTags(ctx context.Context, path string) (map[string]string, error) {
	cmd := exec.CommandContext(ctx, "ffprobe", "-v", "error", "-select_streams", "a",
		"-show_entries", "format_tags:stream=index:stream_tags", "-of", "json", "file:"+path)
	cmd.WaitDelay = time.Second
	out, err := cmd.Output()
	if err != nil {
		return nil, err
	}
	var probe struct {
		Format struct {
			Tags map[string]string `json:"tags"`
		} `json:"format"`
		Streams []struct {
			Tags map[string]string `json:"tags"`
		} `json:"streams"`
	}
	if err := json.Unmarshal(out, &probe); err != nil {
		return nil, err
	}
	if len(probe.Streams) == 0 {
		return nil, errors.New("no audio stream to compare")
	}
	tags := make(map[string]string)
	for key, value := range probe.Format.Tags {
		tags[key] = value
	}
	for index, stream := range probe.Streams {
		for key, value := range stream.Tags {
			tags[fmt.Sprintf("Audio stream %d · %s", index+1, key)] = value
		}
	}
	return tags, nil
}
