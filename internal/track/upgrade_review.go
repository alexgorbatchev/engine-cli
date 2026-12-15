package track

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"

	"github.com/alexgorbatchev/engine-cli/internal/acquire"
	"github.com/alexgorbatchev/engine-cli/internal/db"
	"github.com/alexgorbatchev/engine-cli/internal/progress"
	"github.com/alexgorbatchev/engine-cli/internal/regularfile"
	"github.com/alexgorbatchev/engine-cli/internal/undocoverage"
)

// PreparedUpgrade owns a private verified replacement until it is applied or discarded.
type PreparedUpgrade struct {
	Comparison UpgradeComparison
	FileType   string
	TrackID    int64
	TargetName string

	job      upgradeJob
	prepared *preparedUpgrade
	revision [32]byte
	audio    os.FileInfo
	cleanup  func()
	target   string
}

// PrepareUpgrade acquires and verifies a replacement without editing the library.
func PrepareUpgrade(ctx context.Context, database *sql.DB, libDir, identifier string, opts UpgradeOptions) (*PreparedUpgrade, error) {
	progress.Stage(ctx, "resolve", 10)
	opts.prepareOnly = true
	j := upgradeJob{database: database, libDir: libDir, opts: opts}
	if err := j.resolve(ctx, identifier); err != nil {
		return nil, err
	}
	audio, err := os.Lstat(j.original)
	if err != nil {
		return nil, err
	}
	if !audio.Mode().IsRegular() {
		return nil, &progress.Error{Code: "upgrade_source_unsupported", Cause: errors.New("reviewed upgrades require a regular original audio file")}
	}
	if err := j.checkAudioReferences(ctx); err != nil {
		return nil, err
	}
	revision, err := upgradeRevision(ctx, database, j.track)
	if err != nil {
		return nil, err
	}
	work, cleanup, err := upgradeWorkspace()
	if err != nil {
		return nil, err
	}
	prepared, err := j.prepare(ctx, work)
	if err != nil {
		cleanup()
		return nil, err
	}
	target, err := upgradeDestination(j.original, filepath.Ext(prepared.path))
	if err != nil {
		cleanup()
		return nil, err
	}
	// The read connection belongs to preparation. Apply uses a fresh connection under the write guard.
	j.database = nil
	return &PreparedUpgrade{
		Comparison: prepared.comparison, FileType: filepath.Ext(prepared.path), TrackID: j.track.ID, TargetName: filepath.Base(target),
		job: j, prepared: prepared, revision: revision, audio: audio, cleanup: cleanup, target: target,
	}, nil
}

// Close releases the private replacement. Apply must stop using it before its owner calls Close.
func (p *PreparedUpgrade) Close() {
	p.cleanup()
}

// OpenAudio opens the prepared replacement audio file for read-only A/B preview and PCM decoding.
func (p *PreparedUpgrade) OpenAudio() (*os.File, error) {
	if p == nil || p.prepared == nil || p.prepared.path == "" {
		return nil, os.ErrNotExist
	}
	return regularfile.Open(p.prepared.path)
}

// Apply installs this exact verified file after rechecking the collection and the original audio.
func (p *PreparedUpgrade) Apply(ctx context.Context, database *sql.DB, keepTiming, clearTiming bool) (*UpgradeResult, error) {
	j := p.job
	j.database = database
	j.opts.KeepTiming, j.opts.ClearTiming = keepTiming, clearTiming
	j.opts.prepareOnly = false
	if keepTiming && clearTiming {
		return nil, fmt.Errorf("choose keep_timing or clear_timing, not both")
	}
	current, err := db.ReadTrackByID(ctx, database, p.TrackID)
	if err != nil {
		return nil, err
	}
	if current == nil {
		return nil, staleUpgradePlan()
	}
	revision, err := upgradeRevision(ctx, database, current)
	if err != nil {
		return nil, err
	}
	if revision != p.revision {
		return nil, staleUpgradePlan()
	}
	if err := checkOriginalAudio(j.original, p.audio); err != nil {
		return nil, err
	}
	if err := j.checkAudioReferences(ctx); err != nil {
		return nil, err
	}
	if err := checkUpgradeTiming(ctx, database, j.track.ID, j.opts); err != nil {
		return nil, err
	}
	return j.publishReviewed(ctx, p.prepared, p.audio, p.target)
}

func staleUpgradePlan() error {
	return &progress.Error{Code: "upgrade_plan_stale", Cause: errors.New("the track changed after upgrade preparation")}
}

func upgradeRevision(ctx context.Context, database *sql.DB, track *db.Track) ([32]byte, error) {
	var hasTable bool
	err := database.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='PerformanceData')").Scan(&hasTable)
	if err != nil {
		return [32]byte{}, err
	}
	var grid, cues, loops []byte
	var active sql.NullInt64
	if hasTable {
		err = database.QueryRowContext(ctx,
			"SELECT beatData, quickCues, loops, activeOnLoadLoops FROM PerformanceData WHERE trackId=?", track.ID).
			Scan(&grid, &cues, &loops, &active)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return [32]byte{}, err
		}
	}
	data, err := json.Marshal([]any{track, grid, cues, loops, active})
	if err != nil {
		return [32]byte{}, err
	}
	return sha256.Sum256(data), nil
}

func (j *upgradeJob) acquire(ctx context.Context, work string) (*acquiredUpgrade, error) {
	if j.opts.StagedAudio == nil {
		return fetchUpgrade(ctx, j.opts.Runner, j.query, work, j.opts.Acquisition)
	}
	source, err := j.opts.StagedAudio(ctx)
	if err != nil {
		return nil, err
	}
	defer source.Close()
	candidate := filepath.Join(work, "staged-source"+filepath.Ext(source.Name()))
	output, err := os.OpenFile(candidate, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return nil, err
	}
	_, copyErr := io.Copy(output, source)
	if err := errors.Join(copyErr, output.Close(), ctx.Err()); err != nil {
		return nil, err
	}
	return verifyStagedUpgrade(ctx, j, candidate)
}

func verifyStagedUpgrade(ctx context.Context, j *upgradeJob, candidate string) (*acquiredUpgrade, error) {
	minimum := acquire.MinBandwidthOrDefault(j.opts.Acquisition.MinBandwidthKHz)
	output, err := j.opts.Runner(ctx, "fetch-track", "verify", "--json", "--min-bandwidth-khz",
		strconv.FormatFloat(minimum, 'f', -1, 64), "--", candidate)
	if err != nil {
		return nil, err
	}
	var result struct {
		Status       string               `json:"status"`
		Verification *upgradeVerification `json:"verification"`
	}
	if err := json.Unmarshal(output, &result); err != nil {
		return nil, err
	}
	if result.Status != "success" || result.Verification == nil {
		return nil, errors.New("fetch-track did not verify the staged replacement")
	}
	return result.Verification.replacement(candidate, upgradeMinimumHz(minimum))
}

// UndoCoverage states what one Undo of the reviewed upgrade does. History preserves the
// original audio: a replacement with the same name is overwritten in place, so Undo
// puts the original bytes back; one with a new extension is registered as created and
// the original removed, so Undo deletes the replacement and restores the original. The
// collection snapshot restores the track's stored file details and any timing.
func (p *PreparedUpgrade) UndoCoverage() undocoverage.Coverage {
	track := undocoverage.RestoresValues(1, undocoverage.UnitTrack)
	if p.target == p.job.original {
		return undocoverage.Of(undocoverage.RestoresFileContents(1), track)
	}
	return undocoverage.Of(undocoverage.DeletesCreatedFiles(1), undocoverage.RestoresDeletedFiles(1), track)
}
