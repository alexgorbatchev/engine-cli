package track

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/alexgorbatchev/engine-cli/internal/history"
	"github.com/alexgorbatchev/engine-cli/internal/progress"
)

func (j *upgradeJob) checkAudioReferences(ctx context.Context) error {
	references, err := NewRemover(ctx, j.database, j.libDir, true, j.opts.KnownMedia)
	if err != nil {
		return err
	}
	if m := references.media[j.track.ID]; m != nil && (len(m.retained) > 1 || len(m.libraries) > 0) {
		return &progress.Error{Code: "upgrade_shared_audio", Cause: errors.New("another track or library uses the original audio")}
	}
	if !references.verified() || references.media[j.track.ID] == nil {
		return &progress.Error{Code: "upgrade_shared_unknown", Cause: errors.New("could not check whether other tracks use the original audio")}
	}
	return nil
}

func upgradeDestination(original, extension string) (string, error) {
	current := filepath.Ext(original)
	if strings.EqualFold(current, extension) {
		return original, nil
	}
	stem := strings.TrimSuffix(original, current)
	path := stem + extension
	for suffix := 2; suffix <= 10000; suffix++ {
		_, err := os.Lstat(path)
		if errors.Is(err, os.ErrNotExist) {
			return path, nil
		}
		if err != nil {
			return "", err
		}
		path = fmt.Sprintf("%s (%d)%s", stem, suffix, extension)
	}
	return "", &progress.Error{Code: "upgrade_destination_unavailable", Cause: errors.New("no free name available beside the original audio")}
}

func checkOriginalAudio(path string, before os.FileInfo) error {
	after, err := os.Lstat(path)
	if err != nil || !os.SameFile(before, after) || before.Mode() != after.Mode() ||
		before.Size() != after.Size() || !before.ModTime().Equal(after.ModTime()) {
		return staleUpgradePlan()
	}
	return nil
}

func (j *upgradeJob) publishReviewed(ctx context.Context, prepared *preparedUpgrade, original os.FileInfo, target string) (*UpgradeResult, error) {
	progress.Stage(ctx, "install", 90)
	if err := history.Preserve(ctx, j.original); err != nil {
		return nil, err
	}
	if err := checkOriginalAudio(j.original, original); err != nil {
		return nil, err
	}
	info, err := os.Stat(prepared.path)
	if err != nil {
		return nil, err
	}
	stored := target
	if rel, err := filepath.Rel(j.libDir, target); err == nil && !outsideUpgradeDir(rel) {
		stored = filepath.ToSlash(rel)
	}
	file := upgradedFile{Path: stored, Bytes: info.Size(), Duration: prepared.duration, Bitrate: prepared.bitrate}
	cleared, err := commitUpgrade(ctx, j.database, j.track, file, j.opts, func() (bool, error) {
		if target == j.original {
			return replaceInPlace(ctx, prepared.path, j.original, original, syncAudioDirectory)
		}
		return publishUpgradeWithNewExtension(ctx, prepared.path, j.original, target, original)
	})
	if err != nil {
		return nil, err
	}
	j.updateTrack(file)
	return &UpgradeResult{Track: j.track, OriginalPath: j.original, TimingCleared: cleared, Comparison: &prepared.comparison}, nil
}

func publishUpgradeWithNewExtension(ctx context.Context, prepared, original, target string, before os.FileInfo) (bool, error) {
	input, err := os.Open(prepared)
	if err != nil {
		return false, err
	}
	defer input.Close()

	// Exclusive creation also works on the removable filesystems Engine DJ uses.
	output, err := os.OpenFile(target, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if errors.Is(err, os.ErrExist) {
		return false, staleUpgradePlan()
	}
	if err != nil {
		return false, err
	}
	created, infoErr := output.Stat()
	removedOriginal := false
	defer func() {
		if !removedOriginal {
			if current, err := os.Lstat(target); err == nil && created != nil && os.SameFile(created, current) {
				_ = os.Remove(target)
			}
		}
	}()
	err = infoErr
	if err == nil {
		err = history.Created(ctx, target)
	}
	if err == nil {
		_, err = io.Copy(output, input)
	}
	if err == nil {
		err = keepOwner(target, before)
	}
	if err == nil {
		err = output.Chmod(before.Mode().Perm())
	}
	if err == nil {
		err = output.Sync()
	}
	if err := errors.Join(err, output.Close()); err != nil {
		return false, err
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}
	if err := checkOriginalAudio(original, before); err != nil {
		return false, err
	}
	if err := os.Remove(original); err != nil {
		return false, err
	}
	removedOriginal = true
	return true, syncAudioDirectory(filepath.Dir(target))
}
