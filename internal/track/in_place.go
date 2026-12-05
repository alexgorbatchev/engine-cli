package track

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// publishInPlace replaces original with output without changing its path: the
// bytes go to a temporary file beside the original, which takes the original's
// mode and ownership and then renames over it atomically. The caller has
// preserved the original bytes in history, so undo restores them at the same
// path. before is the original's observation when its bytes were preserved; a
// file that changed since then is refused and left alone.
func publishInPlace(ctx context.Context, output, original string, before os.FileInfo) error {
	_, err := replaceInPlace(ctx, output, original, before, syncAudioDirectory)
	return err
}

// replaceInPlace reports whether the original path was replaced even if its
// directory could not be synced afterwards.
func replaceInPlace(ctx context.Context, output, original string, before os.FileInfo, syncDir func(string) error) (bool, error) {
	installed, err := installUpgrade(ctx, output, original)
	if err != nil {
		return false, err
	}
	defer os.Remove(installed) // Published by rename; remove only an unpublished copy.
	if err := os.Chmod(installed, before.Mode().Perm()); err != nil {
		return false, err
	}
	if err := keepOwner(installed, before); err != nil {
		return false, fmt.Errorf("keeping the file's owner: %w", err)
	}
	after, err := os.Stat(original)
	if err != nil {
		return false, err
	}
	if !os.SameFile(before, after) || before.Size() != after.Size() || !before.ModTime().Equal(after.ModTime()) {
		return false, fmt.Errorf("audio changed while tagging; original retained")
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}
	if err := os.Rename(installed, original); err != nil {
		return false, err
	}
	return true, syncDir(filepath.Dir(original))
}

func syncAudioDirectory(path string) error {
	dir, err := os.Open(path)
	if err != nil {
		return err
	}
	return errors.Join(dir.Sync(), dir.Close())
}
