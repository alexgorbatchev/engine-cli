package db

import (
	"context"
	"database/sql"
	"fmt"
	"path"
	"path/filepath"
	"strings"
)

// ValidateRelocatePrefixes checks that oldPrefix and newPrefix are usable for relocation.
func ValidateRelocatePrefixes(oldPrefix, newPrefix string) error {
	if oldPrefix == "" {
		return fmt.Errorf("old prefix cannot be empty")
	}
	for _, prefix := range []string{oldPrefix, newPrefix} {
		if len(prefix) == 2 && relocationDrive(prefix) {
			return fmt.Errorf("bare drive prefix %q is ambiguous; include a directory separator, such as %q", prefix, prefix+`\`)
		}
	}
	return nil
}

// RelocatePath rewrites stored when it equals oldPrefix or sits beneath oldPrefix.
// Returns the new stored path, its new filename, whether stored matched, and any error.
func RelocatePath(stored, oldPrefix, newPrefix string) (string, string, bool, error) {
	if err := ValidateRelocatePrefixes(oldPrefix, newPrefix); err != nil {
		return "", "", false, err
	}
	fromWindows := relocationWindowsPath(oldPrefix)
	toWindows := relocationWindowsPath(newPrefix)
	bareDestination := !strings.ContainsAny(newPrefix, `/\:`)
	if bareDestination {
		toWindows = fromWindows
	}
	from := relocationDirectory(relocationSlashes(oldPrefix, fromWindows))
	to := relocationDirectory(relocationSlashes(newPrefix, toWindows))
	// A bare destination names no separator, so it keeps the one the source
	// prefix uses, or else the one the stored path uses.
	style := newPrefix
	if bareDestination {
		style = oldPrefix
		if !strings.ContainsAny(style, `/\`) {
			style = stored
		}
	}
	separator := "/"
	if toWindows && !strings.Contains(style, "/") {
		separator = `\`
	}
	normalized := relocationSlashes(stored, fromWindows)
	target := to
	if normalized != from {
		suffix, ok := strings.CutPrefix(normalized, strings.TrimSuffix(from, "/")+"/")
		if !ok {
			return "", "", false, nil
		}
		if toWindows && !fromWindows && strings.Contains(suffix, `\`) {
			return "", "", false, fmt.Errorf("a literal backslash in the source filename cannot become a Windows separator")
		}
		target = strings.TrimSuffix(to, "/") + "/" + suffix
	}
	filenamePath := target
	if toWindows && relocationDrive(filenamePath) {
		filenamePath = filenamePath[2:]
	}
	return strings.ReplaceAll(target, "/", separator), path.Base(filenamePath), true, nil
}

// RelocateTracks replaces an exact stored path or its directory prefix. Relative
// paths remain relative to the library; they are never resolved against the host.
func RelocateTracks(ctx context.Context, database *sql.DB, oldPrefix string, newPrefix string) (int, error) {
	if database == nil {
		return 0, fmt.Errorf("database cannot be nil")
	}
	if err := ValidateRelocatePrefixes(oldPrefix, newPrefix); err != nil {
		return 0, err
	}
	tracks, err := GetAllTracks(ctx, database)
	if err != nil {
		return 0, fmt.Errorf("fetching tracks for relocation: %w", err)
	}

	moved := make([]Track, 0, len(tracks))
	for _, t := range tracks {
		newPath, newFilename, matched, err := RelocatePath(t.PathString(), oldPrefix, newPrefix)
		if err != nil {
			return 0, fmt.Errorf("relocating track %d: %w", t.ID, err)
		}
		if !matched {
			continue
		}
		t.Filename = sql.NullString{String: newFilename, Valid: true}
		t.Path = sql.NullString{String: newPath, Valid: true}
		moved = append(moved, t)
	}
	if err := UpdateTrackPaths(ctx, database, moved); err != nil {
		return 0, err
	}
	return len(moved), nil
}

// UpdateTrackPaths stores the relocated tracks in one transaction. A new path
// may be the old path of another moved track, so all of them are released first.
func UpdateTrackPaths(ctx context.Context, database *sql.DB, tracks []Track) error {
	tx, err := database.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("starting relocation: %w", err)
	}
	defer tx.Rollback()
	for _, t := range tracks {
		if _, err := tx.ExecContext(ctx, "UPDATE Track SET path=NULL WHERE id=?", t.ID); err != nil {
			return fmt.Errorf("releasing the path of track %d: %w", t.ID, err)
		}
	}
	for _, t := range tracks {
		if err := UpdateTrackMetadata(ctx, tx, &t); err != nil {
			return fmt.Errorf("updating relocated track %d: %w", t.ID, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("committing relocation: %w", err)
	}
	return nil
}

func relocationWindowsPath(value string) bool {
	if relocationDrive(value) || strings.HasPrefix(value, `\`) {
		return true
	}
	if strings.HasPrefix(value, "/") {
		return false
	}
	// An explicit backslash-only selector permits cross-host relative Windows
	// paths. Bare relative selectors retain the host's filename semantics.
	return filepath.Separator == '\\' || strings.Contains(value, `\`) && !strings.Contains(value, "/")
}

func relocationDrive(value string) bool {
	return len(value) >= 2 && value[1] == ':' &&
		(value[0] >= 'A' && value[0] <= 'Z' || value[0] >= 'a' && value[0] <= 'z')
}

func relocationSlashes(value string, windows bool) string {
	if windows {
		return strings.ReplaceAll(value, `\`, "/")
	}
	return value
}

func relocationDirectory(value string) string {
	trimmed := strings.TrimRight(value, "/")
	if trimmed == "" {
		return value
	}
	// D:/ is a drive root; D: is drive-relative. Never collapse that distinction.
	if len(trimmed) == 2 && relocationDrive(trimmed) && trimmed != value {
		return trimmed + "/"
	}
	return trimmed
}
