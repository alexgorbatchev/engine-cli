package migrate

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"

	djsync "github.com/alexgorbatchev/engine-cli/internal/migrate/sync"
	"github.com/alexgorbatchev/engine-cli/internal/progress"
)

func resumeError(message string) error {
	return &progress.Error{Code: "migrate_export_resume_changed", Cause: errors.New(message)}
}

// resumeScope keeps the original playlist selection and order and restricts its
// tracks to the reviewed remainder and the audio the stopped XML already names.
func resumeScope(scope []int64, resume *Resume) ([]int64, map[int64]bool, error) {
	if resume == nil {
		return scope, nil, nil
	}
	ids := make(map[int64]bool, len(resume.Remaining)+len(resume.Retained))
	retained := make(map[int64]bool, len(resume.Retained))
	for _, id := range resume.Remaining {
		ids[id] = true
	}
	for _, id := range resume.Retained {
		if ids[id] {
			return nil, nil, resumeError("a track cannot be both remaining and previously exported")
		}
		retained[id] = true
		ids[id] = true
	}
	ordered := make([]int64, 0, len(ids))
	for _, id := range scope {
		if ids[id] {
			ordered = append(ordered, id)
		}
	}
	if len(resume.Remaining) == 0 || len(ordered) != len(ids) {
		return nil, nil, resumeError("the original export scope changed")
	}
	return ordered, retained, nil
}

func xmlFingerprint(path string) (string, error) {
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer file.Close()
	hash := sha256.New()
	if _, err := io.Copy(hash, file); err != nil {
		return "", err
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
}

func checkResumeDestination(xml string, resume *Resume) error {
	if resume == nil {
		return nil
	}
	hash, err := xmlFingerprint(xml)
	if err != nil || hash != resume.Fingerprint {
		return resumeError("the destination's Rekordbox XML changed since this export stopped")
	}
	return nil
}

func verifyRetained(ctx context.Context, retained map[int64]bool, entries []PlanEntry, mappings []djsync.FileMapping) (map[int]bool, error) {
	included := make(map[int]bool, len(retained))
	for i, mapping := range mappings {
		if !retained[entries[i].TrackID] {
			continue
		}
		status, err := djsync.InspectTrack(ctx, mapping)
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if err != nil || status != djsync.StatusSkipped {
			return nil, resumeError("a previously exported track changed at the destination")
		}
		included[mapping.SongID] = true
	}
	if len(included) != len(retained) {
		return nil, resumeError("the previously exported tracks changed in the source library")
	}
	return included, nil
}

func continuation(target, fingerprint string, entries []PlanEntry, mappings []djsync.FileMapping, included map[int]bool, next int) *Resume {
	resume := &Resume{Target: target, Fingerprint: fingerprint, Remaining: []int64{}, Retained: []int64{}}
	for i, mapping := range mappings {
		switch {
		case included[mapping.SongID]:
			resume.Retained = append(resume.Retained, entries[i].TrackID)
		case i >= next:
			resume.Remaining = append(resume.Remaining, entries[i].TrackID)
		}
	}
	if len(resume.Remaining) == 0 {
		return nil
	}
	return resume
}
