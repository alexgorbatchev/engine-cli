package track

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"

	"github.com/alexgorbatchev/engine-cli/internal/fileidentity"
	"github.com/alexgorbatchev/engine-cli/internal/undocoverage"
)

// RemovalPreview describes the distinct existing audio files eligible for
// deletion. File sizes are read from disk rather than the collection.
type RemovalPreview struct {
	FileCount    int                   `json:"file_count"`
	TotalBytes   int64                 `json:"total_bytes"`
	PlanToken    string                `json:"plan_token"`
	UndoCoverage undocoverage.Coverage `json:"undo_coverage"`
}

type removalFile struct {
	Identity string
	Size     int64
	Modified int64
}

// Preview reads what would be deleted if every requested track were removed.
// A reviewed write uses the same observations to keep any file that changes
// between the check and removal.
func (r *Remover) Preview(ctx context.Context, identifiers []string, expectedToken string) (*RemovalPreview, error) {
	selected := make(map[int64]bool, len(identifiers))
	selectedByFile := make(map[*media]int)
	unresolved := len(r.unresolved)
	for _, identifier := range identifiers {
		t, err := r.findTrack(ctx, identifier)
		if err != nil {
			return nil, err
		}
		if selected[t.ID] {
			continue
		}
		selected[t.ID] = true
		if m := r.media[t.ID]; m != nil {
			selectedByFile[m]++
		}
		if r.unresolved[t.ID] {
			unresolved--
		}
	}

	preview := &RemovalPreview{}
	files := make(map[string]removalFile)
	ids := make([]int64, 0, len(selected))
	for id := range selected {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	counted := make(map[*media]bool)
	for _, id := range ids {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		m := r.media[id]
		if m == nil || selectedByFile[m] != len(m.retained) || len(m.libraries) != 0 ||
			unresolved != 0 || r.otherUnresolved || len(r.unavailable) != 0 {
			continue
		}
		entry, file, ok := m.observeEntry(r.paths[id])
		if !ok {
			continue
		}
		files[entry] = file
		if !counted[m] {
			counted[m] = true
			preview.FileCount++
			preview.TotalBytes += file.Size
		}
	}
	data, err := json.Marshal(struct {
		Tracks []int64
		Files  map[string]removalFile
	}{ids, files})
	if err != nil {
		return nil, err
	}
	preview.PlanToken = fmt.Sprintf("%x", sha256.Sum256(data))
	// Only a removal that deletes files is reviewed. The collection snapshot brings the
	// tracks and their playlist entries back, and history preserves each deleted file
	// before it goes.
	preview.UndoCoverage = undocoverage.Of(undocoverage.RestoresRemoved(len(ids), undocoverage.UnitTrack), undocoverage.RestoresDeletedFiles(preview.FileCount))
	if expectedToken != "" && preview.PlanToken == expectedToken {
		r.reviewed = files
	}
	return preview, nil
}

// Resolve both the folder and the leaf. The regular audio file is covered by
// history, while a track's symbolic link stays in place through remove and Undo.
func (m *media) observeEntry(path string) (string, removalFile, bool) {
	entry, err := filepath.EvalSymlinks(removalPath(path))
	if err != nil {
		return "", removalFile{}, false
	}
	file, ok := observeRemovalFile(entry)
	return entry, file, ok && m.matches(file)
}

func (m *media) matches(file removalFile) bool {
	return m.key == "file:"+file.Identity
}

// Check the resolved entry itself. A link substituted after resolution must
// stay untouched, as must a different regular file at that name.
func observeRemovalFile(path string) (removalFile, bool) {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() {
		return removalFile{}, false
	}
	identity, err := fileidentity.Identity(path, info)
	if err != nil {
		return removalFile{}, false
	}
	return removalFile{identity, info.Size(), info.ModTime().UnixNano()}, true
}

func (r *Remover) matchesReview(entry string, current removalFile) bool {
	if r.reviewed == nil {
		return true
	}
	expected, planned := r.reviewed[entry]
	return planned && current == expected
}
