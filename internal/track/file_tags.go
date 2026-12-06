package track

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/alexgorbatchev/engine-cli/internal/acquire"
	"github.com/alexgorbatchev/engine-cli/internal/artwork"
	"github.com/alexgorbatchev/engine-cli/internal/db"
	"github.com/alexgorbatchev/engine-cli/internal/history"
	"github.com/alexgorbatchev/engine-cli/internal/progress"
	enginesync "github.com/alexgorbatchev/engine-cli/internal/sync"
)

type FileTagOptions struct {
	Options     acquire.TagOptions
	ArtworkOnly bool
	Runner      enginesync.CommandRunner
	syncDir     func(string) error
	cover       *fileCoverWrite
}
type FileTagResult struct {
	TrackID int64 `json:"track_id"`
	// Path is the stored path the collection points to once the write commits.
	// Writes happen in place, so it names the same file as before.
	Path         string             `json:"path,omitempty"`
	OriginalPath string             `json:"original_path"`
	Result       *acquire.TagResult `json:"result"`
}

// UpdateFileTags publishes a verified stream-copy output over the original file in
// place, keeping its path, name, mode and owner; history keeps the original bytes.
// The caller owns the Desktop guard, snapshot, and history transaction.
func UpdateFileTags(ctx context.Context, d *sql.DB, lib, identifier string, opts FileTagOptions) (*FileTagResult, error) {
	t, err := db.FindTrack(ctx, d, identifier)
	if err != nil {
		return nil, err
	}
	if t == nil {
		return nil, fmt.Errorf("track not found")
	}
	original, err := originalUpgradePath(t, lib)
	if err != nil {
		return nil, err
	}
	before, err := os.Stat(original)
	if err != nil {
		return nil, err
	}
	if opts.cover != nil {
		if err := opts.cover.target.check(t, original); err != nil {
			return nil, err
		}
	}
	work, cleanup, err := upgradeWorkspace()
	if err != nil {
		return nil, err
	}
	defer cleanup()
	runner := opts.Runner
	if runner == nil {
		runner = defaultUpgradeRunner
	}
	action := "update"
	if opts.ArtworkOnly {
		action = "artwork"
	}
	if opts.cover != nil {
		image := filepath.Join(work, "prepared-cover.jpg")
		if err := os.WriteFile(image, opts.cover.embedded, 0600); err != nil {
			return nil, err
		}
		opts.Options.Artwork = image
		opts.Options.PreparedArtwork = true
	}
	if !opts.Options.DryRun {
		if err := history.Preserve(ctx, original); err != nil {
			return nil, err
		}
	}
	// The client runs tag-track itself unless a runner was injected, so the
	// tag-track requirement and auto_install apply as for staged and
	// unmanaged files.
	result, err := (acquire.Client{Runner: opts.Runner}).Tags(ctx, action, original, work, opts.Options)
	report := &FileTagResult{TrackID: t.ID, OriginalPath: original, Result: result}
	if err != nil {
		return report, err
	}
	if opts.Options.DryRun {
		return report, nil
	}
	path, err := filepath.EvalSymlinks(result.Results[0].OutputFile)
	if err != nil {
		return report, err
	}
	rel, err := filepath.Rel(work, path)
	if err != nil || outsideUpgradeDir(rel) {
		return report, fmt.Errorf("tag-track returned audio outside its workspace")
	}
	if err := VerifyAudioPreserved(ctx, runner, original, path); err != nil {
		return report, err
	}
	probe, err := probeUpgrade(ctx, runner, path)
	if err != nil {
		return report, err
	}
	if err := probe.engineCompatible(path); err != nil {
		return report, err
	}
	isLookup := !opts.ArtworkOnly && opts.Options.Lookup == acquire.LookupReplace
	var prepared *artwork.Prepared
	if opts.cover != nil {
		prepared = opts.cover.library
	} else if opts.ArtworkOnly || isLookup || opts.Options.Artwork != "" {
		if prepared, err = taggedArtwork(ctx, runner, path, probe); err != nil {
			return report, err
		}
	}
	info, err := os.Stat(path)
	if err != nil {
		return report, err
	}
	tx, err := d.BeginTx(ctx, nil)
	if err != nil {
		return report, err
	}
	defer tx.Rollback()
	columns := []string{"fileBytes=?", "lastEditTime=?"}
	values := []any{info.Size(), time.Now().UTC().Format(time.RFC3339Nano)}
	if !opts.ArtworkOnly {
		tags := map[string]string{}
		for _, stream := range probe.Streams {
			if stream.CodecType == "audio" {
				mergeUpgradeTags(tags, stream.Tags)
			}
		}
		mergeUpgradeTags(tags, probe.Format.Tags)
		// A lookup rewrites every field, so the row follows the file. Otherwise only
		// the edited fields changed; curated values the file does not carry stay.
		edited := map[string]bool{"title": opts.Options.Title != nil, "artist": opts.Options.Artist != nil, "album": opts.Options.Album != nil, "genre": opts.Options.Genre != nil, "comment": opts.Options.Comment != nil}
		for _, field := range []string{"title", "artist", "album", "genre", "comment", "label", "composer", "remixer"} {
			if isLookup || edited[field] {
				columns = append(columns, field+"=?")
				values = append(values, tags[field])
			}
		}
		if isLookup || opts.Options.Date != nil {
			year := 0
			if date := tags["date"]; len(date) >= 4 {
				if parsed, err := strconv.Atoi(date[:4]); err == nil && parsed >= 0 && parsed <= 9999 {
					year = parsed
				}
			}
			columns = append(columns, "year=?")
			values = append(values, year)
		}
	}
	if prepared != nil {
		id, err := prepared.Store(ctx, tx, lib)
		if err != nil {
			return report, err
		}
		columns = append(columns, "albumArtId=?", "albumArt=?", "albumArtSourceHash=?")
		values = append(values, id, fmt.Sprintf("image://planck/%d", id), prepared.Hash)
	}
	values = append(values, t.ID, t.Path, t.LastEditTime)
	res, err := tx.ExecContext(ctx, "UPDATE Track SET "+strings.Join(columns, ",")+" WHERE id=? AND path IS ? AND lastEditTime IS ?", values...)
	if err != nil {
		return report, err
	}
	count, err := res.RowsAffected()
	if err != nil {
		return report, err
	}
	if count != 1 {
		return report, fmt.Errorf("track changed while tagging; retry")
	}
	if err := history.RecordTaggedAudio(ctx, tx, t.ID, original); err != nil {
		return report, err
	}
	// Replace the file only once the row is ready to commit. Once replaced,
	// retain the original file and database snapshot for reviewed recovery if
	// either durable publication step fails.
	syncDir := opts.syncDir
	if syncDir == nil {
		syncDir = syncAudioDirectory
	}
	replaced, err := replaceInPlace(ctx, path, original, before, syncDir)
	if replaced && err != nil {
		return report, incompleteAudioPublication(ctx, fmt.Errorf("syncing the tagged file's directory: %w", err))
	}
	if err != nil {
		return report, err
	}
	if err := tx.Commit(); err != nil {
		return report, incompleteAudioPublication(ctx, fmt.Errorf("committing track info for the tagged file: %w", err))
	}
	report.Path = t.PathString()
	return report, nil
}

func incompleteAudioPublication(ctx context.Context, err error) error {
	return &progress.Error{Code: history.RecoveryRequiredCode, Cause: errors.Join(err, history.RequireRecovery(ctx))}
}

// VerifyAudioPreserved hashes compressed audio packets with stream copying,
// avoiding both lossy re-encoding and false matches from metadata-only files.
func VerifyAudioPreserved(ctx context.Context, runner enginesync.CommandRunner, original, tagged string) error {
	if runner == nil {
		runner = defaultUpgradeRunner
	}
	var hashes [][]byte
	for _, path := range []string{original, tagged} {
		hash, err := runner(ctx, "ffmpeg", "-v", "error", "-nostdin", "-i", path, "-map", "0:a:0", "-c:a", "copy", "-f", "hash", "-hash", "sha256", "-")
		if err != nil {
			return fmt.Errorf("checking preserved audio: %w", err)
		}
		hash = bytes.TrimSpace(hash)
		if !bytes.HasPrefix(hash, []byte("SHA256=")) || len(hash) <= len("SHA256=") {
			return fmt.Errorf("audio hash is missing")
		}
		hashes = append(hashes, hash)
	}
	if !bytes.Equal(hashes[0], hashes[1]) {
		return fmt.Errorf("tagged audio changed its compressed bitstream; original retained")
	}
	return nil
}

func taggedArtwork(ctx context.Context, runner enginesync.CommandRunner, path string, probe *upgradeProbe) (*artwork.Prepared, error) {
	index, ok := probe.coverIndex()
	if !ok {
		return nil, nil
	}
	data, err := runner(ctx, "ffmpeg", "-v", "error", "-nostdin", "-i", path, "-map", "0:"+strconv.Itoa(index), "-frames:v", "1", "-f", "image2pipe", "-c:v", "mjpeg", "pipe:1")
	if err != nil {
		return nil, fmt.Errorf("reading tagged artwork: %w", err)
	}
	return artwork.Prepare(ctx, data, artwork.CommandRunner(runner))
}
