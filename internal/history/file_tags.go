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

// FileTagComparison reports the available tag values before and after forcing
// the reviewed Undo. Force still restores the entire file, including its cover.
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

func compareFileTags(ctx context.Context, dir, path string, targets []*Entry) *FileTagComparison {
	// A grouped Force replays the newest change first; its last snapshot
	// for this file determines exactly which bytes it will put back.
	var before fileState
	for _, target := range targets {
		if target.Before.Files[path] != target.After.Files[path] {
			before = target.Before.Files[path]
		}
	}
	if before.Hash == "" {
		return &FileTagComparison{}
	}
	probeContext, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	current, err := readFileTags(probeContext, path)
	if err != nil {
		return &FileTagComparison{}
	}
	restored, err := readFileTags(probeContext, filepath.Join(dir, "objects", before.Hash))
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
