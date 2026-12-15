package track

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"

	"github.com/alexgorbatchev/engine-cli/internal/analysis"
	"github.com/alexgorbatchev/engine-cli/internal/beatgrid"
	"github.com/alexgorbatchev/engine-cli/internal/db"
	"github.com/alexgorbatchev/engine-cli/internal/progress"
	"github.com/alexgorbatchev/engine-cli/internal/undocoverage"
	"github.com/nateranda/djtools/engine"
)

// BPMRanges are the tempo ranges analysis folds into, named like Engine DJ's analysis preference.
var BPMRanges = map[string]float64{"58-115": 58, "68-135": 68, "78-155": 78, "88-175": 88, "98-195": 98}

// DefaultBPMRange is the range used when none is chosen.
const DefaultBPMRange = "88-175"

// Analysis outcome statuses.
const (
	AnalysisWritten  = "written"
	AnalysisKept     = "kept"
	AnalysisLocked   = "locked"
	AnalysisFailed   = "failed"
	AnalysisPlanned  = "planned"
	AnalysisExcluded = "excluded"
)

// AnalysisSelection chooses which analysis results to write. MissingOnly keeps values a track already has; locked
// beat grids are never replaced.
type AnalysisSelection struct {
	BPM         bool   `json:"bpm"`
	Key         bool   `json:"key"`
	Grid        bool   `json:"grid"`
	MissingOnly bool   `json:"missing_only"`
	BPMRange    string `json:"bpm_range"`
}

// Validate requires at least one analysis and a known tempo range.
func (s AnalysisSelection) Validate() error {
	if !s.BPM && !s.Key && !s.Grid {
		return errors.New("choose BPM, key, or beat-grid analysis")
	}
	if _, ok := BPMRanges[s.bpmRange()]; !ok {
		return fmt.Errorf("choose a BPM range: 58-115, 68-135, 78-155, 88-175, or 98-195")
	}
	return nil
}

func (s AnalysisSelection) bpmRange() string {
	if s.BPMRange == "" {
		return DefaultBPMRange
	}
	return s.BPMRange
}

// AnalysisRequest analyzes 1–500 tracks.
type AnalysisRequest struct {
	Identifiers []string `json:"identifiers"`
	PlanToken   string   `json:"plan_token"`
	Exclude     []string `json:"exclude,omitempty"`
	Compute     bool     `json:"compute,omitempty"`
	ReviewID    string   `json:"review_id,omitempty"`
	AnalysisSelection
}

func (r AnalysisRequest) Validate() error {
	if len(r.Identifiers) == 0 || len(r.Identifiers) > MaxMetadataBatch {
		return fmt.Errorf("choose between 1 and %d tracks", MaxMetadataBatch)
	}
	for _, identifier := range r.Identifiers {
		if strings.TrimSpace(identifier) == "" {
			return fmt.Errorf("choose a track for every identifier")
		}
	}
	if _, err := parseAnalysisExclusions(r.Exclude); err != nil {
		return err
	}
	return r.AnalysisSelection.Validate()
}

// AnalysisError carries a stable failure code with a diagnostic message that clients do not display.
type AnalysisError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// AnalysisOutcome reports one analysis of one track. Written values are the ones stored.
type AnalysisOutcome struct {
	Status       string         `json:"status"`
	BPM          float64        `json:"bpm,omitempty"`
	Key          *int64         `json:"key,omitempty"`
	TempoMarkers int            `json:"tempo_markers,omitempty"`
	Error        *AnalysisError `json:"error,omitempty"`
}

// AnalysisValues are a track's saved analysis values; null means it has none: no analyzed BPM, no key, or no usable
// beat grid. GridBPM is the saved grid's whole-grid tempo.
type AnalysisValues struct {
	BPM     *float64 `json:"bpm"`
	Key     *int64   `json:"key"`
	GridBPM *float64 `json:"grid_bpm"`
}

// AnalyzedTrack reports every requested analysis of one track. Title is the display title read before analysis: the
// track's title, or its filename without one. Before holds the values read before analysis, so a written outcome
// reads as before and after.
type AnalyzedTrack struct {
	TrackID int64            `json:"track_id"`
	Title   string           `json:"title"`
	Before  AnalysisValues   `json:"before"`
	BPM     *AnalysisOutcome `json:"bpm,omitempty"`
	Key     *AnalysisOutcome `json:"key,omitempty"`
	Grid    *AnalysisOutcome `json:"grid,omitempty"`
	// ReplacesBPM is reported by a preview when the proposed grid would set an existing BPM.
	ReplacesBPM bool `json:"replaces_bpm,omitempty"`
	// TempoFolded is reported by a preview when the saved BPM lies outside the chosen BPM range
	// or the computed tempo folds it by roughly a factor of two.
	TempoFolded bool `json:"tempo_folded,omitempty"`
	// Computed is true on a preview track whose values came from audio analysis.
	Computed bool `json:"computed,omitempty"`
}

// AnalysisReport lists tracks in request order.
type AnalysisReport struct {
	Tracks    []AnalyzedTrack `json:"tracks"`
	PlanToken string          `json:"plan_token,omitempty"`
	ReviewID  string          `json:"review_id,omitempty"`
	// UndoCoverage is reported by a preview only.
	UndoCoverage *undocoverage.Coverage `json:"undo_coverage,omitempty"`
}

// WriteGuard runs immediately before each track's analysis is written; Desktop protection uses it so a long batch
// stops writing when Engine DJ starts.
type WriteGuard func(context.Context) error

// Analyze resolves every selector, analyzes tracks concurrently, and writes each track's results in its own
// transaction as soon as they are ready. Cancellation stops further work; tracks already written stay written and
// remain covered by the operation's undo record. Per-track analysis failures are reported, not fatal.
func Analyze(ctx context.Context, d *sql.DB, libDir string, r AnalysisRequest, guard WriteGuard) (*AnalysisReport, error) {
	return AnalyzeWithCache(ctx, d, libDir, r, nil, guard)
}

// AnalyzeWithCache applies analysis using optional audio results cached from a preview session.
func AnalyzeWithCache(ctx context.Context, d *sql.DB, libDir string, r AnalysisRequest, cache *AnalysisCache, guard WriteGuard) (*AnalysisReport, error) {
	ids, err := analysisIDs(ctx, d, r)
	if err != nil {
		return nil, err
	}
	excl, err := parseAnalysisExclusions(r.Exclude)
	if err != nil {
		return nil, err
	}
	if r.PlanToken != "" {
		review, err := previewAnalysis(ctx, d, libDir, ids, r.AnalysisSelection, excl, r.ReviewID, false, cache)
		if err != nil {
			return nil, err
		}
		if review.PlanToken != r.PlanToken {
			return nil, &progress.Error{Code: "track_analyze_plan_stale", Cause: errors.New("analysis inputs changed after review")}
		}
	}
	return analyzeIDs(ctx, d, libDir, ids, r.AnalysisSelection, excl, r.ReviewID, cache, guard)
}

// PreviewAnalysis reviews what analysis can fill or replace from the stored values without decoding or writing.
func PreviewAnalysis(ctx context.Context, d *sql.DB, libDir string, r AnalysisRequest) (*AnalysisReport, error) {
	return PreviewAnalysisWithCache(ctx, d, libDir, r, nil)
}

// PreviewAnalysisWithCache reviews what analysis will fill or replace. When r.Compute is true, it analyzes eligible
// tracks without writing and retains the computed results in cache under the returned ReviewID.
func PreviewAnalysisWithCache(ctx context.Context, d *sql.DB, libDir string, r AnalysisRequest, cache *AnalysisCache) (*AnalysisReport, error) {
	ids, err := analysisIDs(ctx, d, r)
	if err != nil {
		return nil, err
	}
	excl, err := parseAnalysisExclusions(r.Exclude)
	if err != nil {
		return nil, err
	}
	return previewAnalysis(ctx, d, libDir, ids, r.AnalysisSelection, excl, r.ReviewID, r.Compute, cache)
}

func previewAnalysis(ctx context.Context, d *sql.DB, libDir string, ids []int64, selection AnalysisSelection, excl analysisExclusions, reviewID string, compute bool, cache *AnalysisCache) (*AnalysisReport, error) {
	savedByIndex := make([]savedAnalysis, len(ids))
	for i, id := range ids {
		saved, err := readSavedAnalysis(ctx, d, libDir, id)
		if err != nil {
			return nil, err
		}
		outcome := savedAnalysisOutcome(id, saved, selection)
		if err := validateTrackExclusion(id, outcome, excl); err != nil {
			return nil, err
		}
		savedByIndex[i] = saved
	}

	bpmRange := selection.bpmRange()
	minBPM := BPMRanges[bpmRange]

	if compute {
		updates, err := computePreviewAudio(ctx, ids, savedByIndex, selection, reviewID, bpmRange, cache)
		if err != nil {
			return nil, err
		}
		if cache != nil {
			reviewID, err = cache.store(reviewID, bpmRange, updates)
			if err != nil {
				return nil, err
			}
		} else if len(updates) > 0 {
			// Still surface computed values for one-shot callers without a persistent cache.
			ephemeral := NewAnalysisCache()
			defer ephemeral.Close()
			reviewID, _ = ephemeral.store("", bpmRange, updates)
			cache = ephemeral
		}
	}

	report := &AnalysisReport{Tracks: make([]AnalyzedTrack, 0, len(ids))}
	for i, id := range ids {
		saved := savedByIndex[i]
		outcome := savedAnalysisOutcome(id, saved, selection)
		fileKey := audioFileKey(saved.path)
		if cached, ok := cache.lookup(reviewID, bpmRange, id, fileKey); ok && cacheCoversOutcome(outcome, cached) {
			applyCachedPreview(ctx, &outcome, saved, cached, selection, excl, minBPM)
		} else {
			outcome.ReplacesBPM = outcome.Before.BPM != nil && isPendingAnalysis(outcome.Grid)
			markPendingPreview(&outcome, id, excl)
			if outcome.ReplacesBPM || isEligiblePreview(outcome.BPM) {
				outcome.TempoFolded = isTempoFolded(outcome.Before.BPM, minBPM, nil)
			}
		}
		report.Tracks = append(report.Tracks, outcome)
	}
	inputs, err := json.Marshal(struct {
		Selection AnalysisSelection
		Exclude   []string
		Tracks    []AnalyzedTrack
	}{selection, excl.normalized, report.Tracks})
	if err != nil {
		return nil, err
	}
	report.PlanToken = fmt.Sprintf("%x", sha256.Sum256(inputs))
	coverage := report.undoCoverage()
	report.UndoCoverage = &coverage
	if cache.hasSession(reviewID, bpmRange) {
		report.ReviewID = reviewID
	}
	return report, nil
}

func validateTrackExclusion(id int64, outcome AnalyzedTrack, excl analysisExclusions) error {
	if isPendingAnalysis(outcome.Grid) && !excl.excludes(id, "grid") && excl.excludes(id, "bpm") {
		return &progress.Error{Code: "invalid_parameters", Cause: errors.New("excluding BPM requires excluding beat grid")}
	}
	return nil
}

func isEligiblePreview(outcome *AnalysisOutcome) bool {
	return outcome != nil && (outcome.Status == AnalysisPlanned || outcome.Status == AnalysisExcluded)
}

func markPendingPreview(outcome *AnalyzedTrack, id int64, excl analysisExclusions) {
	mark := func(o *AnalysisOutcome, field string) {
		if !isPendingAnalysis(o) {
			return
		}
		if excl.excludes(id, field) {
			o.Status = AnalysisExcluded
		} else {
			o.Status = AnalysisPlanned
		}
	}
	mark(outcome.BPM, "bpm")
	mark(outcome.Key, "key")
	mark(outcome.Grid, "grid")
}

func cacheCoversOutcome(outcome AnalyzedTrack, cached cachedAudioAnalysis) bool {
	if cached.audioErr != nil {
		return true
	}
	needTempo := isPendingAnalysis(outcome.BPM) || isPendingAnalysis(outcome.Grid)
	needKey := isPendingAnalysis(outcome.Key)
	if !needTempo && !needKey {
		return false
	}
	return (!needTempo || cached.hasTempo) && (!needKey || cached.hasKey)
}

func computePreviewAudio(ctx context.Context, ids []int64, savedByIndex []savedAnalysis, selection AnalysisSelection, reviewID, bpmRange string, cache *AnalysisCache) (map[int64]cachedAudioAnalysis, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	type itemResult struct {
		id    int64
		entry *cachedAudioAnalysis
		err   error
	}
	jobs := make(chan int)
	results := make(chan itemResult)
	var workers sync.WaitGroup
	for range min(len(ids), max(1, runtime.NumCPU()/2), 4) {
		workers.Go(func() {
			for i := range jobs {
				id := ids[i]
				saved := savedByIndex[i]
				outcome := savedAnalysisOutcome(id, saved, selection)
				needTempo := isPendingAnalysis(outcome.BPM) || isPendingAnalysis(outcome.Grid)
				needKey := isPendingAnalysis(outcome.Key)
				var entry *cachedAudioAnalysis
				var err error
				if needTempo || needKey {
					entry, err = computeTrackAudio(ctx, id, saved, needTempo, needKey, isPendingAnalysis(outcome.Grid), reviewID, bpmRange, cache)
				}
				select {
				case results <- itemResult{id: id, entry: entry, err: err}:
				case <-ctx.Done():
					return
				}
			}
		})
	}
	go func() {
		defer close(jobs)
		for i := range ids {
			select {
			case jobs <- i:
			case <-ctx.Done():
				return
			}
		}
	}()
	go func() {
		workers.Wait()
		close(results)
	}()
	updates := make(map[int64]cachedAudioAnalysis, len(ids))
	done := 0
	var failure error
	for r := range results {
		if failure != nil {
			continue
		}
		if r.err != nil {
			failure = r.err
			cancel()
			continue
		}
		if r.entry != nil {
			updates[r.id] = *r.entry
		}
		done++
		progress.Item(ctx, "analyze", done, len(ids))
	}
	if failure != nil {
		return nil, failure
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return updates, nil
}

func computeTrackAudio(ctx context.Context, id int64, saved savedAnalysis, needTempo, needKey, needGrid bool, reviewID, bpmRange string, cache *AnalysisCache) (*cachedAudioAnalysis, error) {
	fileKey := audioFileKey(saved.path)
	if saved.path == "" {
		return &cachedAudioAnalysis{fileKey: fileKey, audioErr: errors.New("The track has no audio file.")}, nil
	}
	existing, hasExisting := cache.lookup(reviewID, bpmRange, id, fileKey)
	if hasExisting && existing.audioErr == nil {
		runTempo := needTempo && !existing.hasTempo
		runKey := needKey && !existing.hasKey
		needRate := needGrid && saved.beatData == nil && saved.trackRate <= 0 && existing.nativeRate <= 0 && existing.nativeRateErr == nil
		if !runTempo && !runKey && !needRate {
			return &existing, nil
		}
		needTempo, needKey = runTempo, runKey
	}
	entry := cachedAudioAnalysis{fileKey: fileKey}
	if hasExisting && existing.audioErr == nil {
		entry = existing
	}
	if needTempo || needKey {
		res, err := analysis.File(ctx, saved.path, analysis.Options{Tempo: needTempo, Key: needKey, MinBPM: BPMRanges[bpmRange]})
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			entry.audioErr = err
			return &entry, nil
		}
		if needTempo {
			entry.hasTempo = true
			entry.tempo = res.Tempo
			entry.tempoErr = res.TempoErr
			entry.duration = res.Duration
		}
		if needKey {
			entry.hasKey = true
			entry.key = res.Key
			entry.keyErr = res.KeyErr
		}
	}
	if needGrid && saved.beatData == nil && saved.trackRate <= 0 && entry.tempo != nil && entry.nativeRate <= 0 && entry.nativeRateErr == nil {
		rate, err := analysis.NativeSampleRate(ctx, saved.path)
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			entry.nativeRateErr = err
		} else {
			entry.nativeRate = rate
		}
	}
	return &entry, nil
}

func applyCachedPreview(ctx context.Context, outcome *AnalyzedTrack, saved savedAnalysis, cached cachedAudioAnalysis, s AnalysisSelection, excl analysisExclusions, minBPM float64) {
	outcome.Computed = true
	wantBPM := isPendingAnalysis(outcome.BPM)
	wantKey := isPendingAnalysis(outcome.Key)
	wantGrid := isPendingAnalysis(outcome.Grid)
	if cached.audioErr != nil {
		msg := progress.PublicError(cached.audioErr)
		for _, o := range []*AnalysisOutcome{outcome.BPM, outcome.Key, outcome.Grid} {
			if isPendingAnalysis(o) {
				o.Status, o.Error = AnalysisFailed, &AnalysisError{Code: "audio_unavailable", Message: msg}
			}
		}
		return
	}
	plan := &analysisPlan{trackID: outcome.TrackID, outcome: *outcome}
	if wantBPM || wantGrid {
		res := analysis.Result{Tempo: cached.tempo, TempoErr: cached.tempoErr, Duration: cached.duration}
		plan.applyTempoWithRate(ctx, res, saved, wantBPM, wantGrid, cached.nativeRate, cached.nativeRateErr)
	}
	if wantKey {
		if cached.key == nil {
			plan.outcome.Key.Status, plan.outcome.Key.Error = AnalysisFailed, analysisError(cached.keyErr)
		} else {
			plan.outcome.Key.Status, plan.outcome.Key.Key = AnalysisWritten, &cached.key.Index
		}
	}
	*outcome = plan.outcome

	// Convert computed "written" outcomes back into preview statuses ("planned", "kept", or "excluded").
	var afterBPM *float64
	if outcome.Grid != nil && outcome.Grid.Status == AnalysisWritten {
		afterBPM = new(outcome.Grid.BPM)
		unchanged := !s.MissingOnly && saved.beatData != nil && plan.grid != nil && slices.Equal(saved.beatData.Adjusted, plan.grid.Adjusted)
		if unchanged {
			outcome.Grid.Status = AnalysisKept
		} else if excl.excludes(outcome.TrackID, "grid") {
			outcome.Grid.Status = AnalysisExcluded
		} else {
			outcome.Grid.Status = AnalysisPlanned
		}
	}
	if outcome.BPM != nil && outcome.BPM.Status == AnalysisWritten {
		if afterBPM == nil {
			afterBPM = new(outcome.BPM.BPM)
		}
		gridEligible := isEligiblePreview(outcome.Grid)
		if !wantBPM && gridEligible {
			// Fill-missing grid replacement: BPM itself was kept, but writing the grid will update it.
			outcome.BPM.Status = AnalysisKept
		} else if !s.MissingOnly && outcome.Before.BPM != nil && math.Abs(*outcome.Before.BPM-outcome.BPM.BPM) < 1e-6 && !gridEligible {
			outcome.BPM.Status = AnalysisKept
		} else if excl.excludes(outcome.TrackID, "bpm") {
			outcome.BPM.Status = AnalysisExcluded
		} else {
			outcome.BPM.Status = AnalysisPlanned
		}
	}
	if outcome.Key != nil && outcome.Key.Status == AnalysisWritten {
		if !s.MissingOnly && outcome.Before.Key != nil && outcome.Key.Key != nil && *outcome.Before.Key == *outcome.Key.Key {
			outcome.Key.Status = AnalysisKept
		} else if excl.excludes(outcome.TrackID, "key") {
			outcome.Key.Status = AnalysisExcluded
		} else {
			outcome.Key.Status = AnalysisPlanned
		}
	}
	outcome.ReplacesBPM = outcome.Before.BPM != nil && isEligiblePreview(outcome.Grid)
	if outcome.ReplacesBPM || isEligiblePreview(outcome.BPM) {
		outcome.TempoFolded = isTempoFolded(outcome.Before.BPM, minBPM, afterBPM)
	}
}

func analysisIDs(ctx context.Context, d *sql.DB, r AnalysisRequest) ([]int64, error) {
	if err := r.Validate(); err != nil {
		return nil, err
	}
	ids := make([]int64, 0, len(r.Identifiers))
	seen := map[int64]bool{}
	for _, identifier := range r.Identifiers {
		t, err := db.FindTrack(ctx, d, identifier)
		if err != nil {
			return nil, fmt.Errorf("finding track to analyze: %w", err)
		}
		if t == nil {
			return nil, &progress.Error{Code: "not_found", Cause: fmt.Errorf("track %q: %w", identifier, sql.ErrNoRows)}
		}
		if !seen[t.ID] {
			ids = append(ids, t.ID)
			seen[t.ID] = true
		}
	}
	return ids, nil
}

// AnalyzeImported analyzes BPM, key, and beat grid for newly imported tracks. Tempos read from file tags are replaced
// so the stored BPM matches the analyzed grid.
func AnalyzeImported(ctx context.Context, d *sql.DB, libDir string, ids []int64, bpmRange string, guard WriteGuard) (*AnalysisReport, error) {
	s := AnalysisSelection{BPM: true, Key: true, Grid: true, BPMRange: bpmRange}
	if err := s.Validate(); err != nil {
		return nil, err
	}
	return analyzeIDs(ctx, d, libDir, ids, s, analysisExclusions{}, "", nil, guard)
}

func analyzeIDs(ctx context.Context, d *sql.DB, libDir string, ids []int64, s AnalysisSelection, excl analysisExclusions, reviewID string, cache *AnalysisCache, guard WriteGuard) (*AnalysisReport, error) {
	report := &AnalysisReport{Tracks: make([]AnalyzedTrack, len(ids))}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	type finished struct {
		index int
		plan  *analysisPlan
		err   error
	}
	jobs := make(chan int)
	results := make(chan finished)
	var workers sync.WaitGroup
	for range min(len(ids), max(1, runtime.NumCPU()/2), 4) {
		workers.Go(func() {
			for i := range jobs {
				plan, err := prepareAnalysis(ctx, d, libDir, ids[i], s, excl, reviewID, cache)
				select {
				case results <- finished{index: i, plan: plan, err: err}:
				case <-ctx.Done():
					return
				}
			}
		})
	}
	go func() {
		defer close(jobs)
		for i := range ids {
			select {
			case jobs <- i:
			case <-ctx.Done():
				return
			}
		}
	}()
	go func() {
		workers.Wait()
		close(results)
	}()
	var failure error
	done := 0
	for f := range results {
		if failure != nil {
			continue
		}
		if f.err == nil {
			f.err = f.plan.write(ctx, d, guard)
		}
		if f.err != nil {
			failure = f.err
			cancel()
			continue
		}
		report.Tracks[f.index] = f.plan.outcome
		done++
		if data, err := json.Marshal(f.plan.outcome); err == nil {
			progress.ItemResult(ctx, "analyze", done, len(ids), data)
		} else {
			progress.Item(ctx, "analyze", done, len(ids))
		}
	}
	// Tracks written before a failure or cancellation stay written under the operation's undo record; report them.
	report.Tracks = slices.DeleteFunc(report.Tracks, func(t AnalyzedTrack) bool { return t.TrackID == 0 })
	if failure != nil {
		return report, failure
	}
	if err := ctx.Err(); err != nil {
		return report, err
	}
	return report, nil
}

// analysisPlan holds one track's computed results until the writer stores them.
type analysisPlan struct {
	trackID int64
	outcome AnalyzedTrack
	grid    *engine.BeatData
	bpm     *float64
	key     *int64
}

type savedAnalysis struct {
	bpm       sql.NullFloat64
	key       sql.NullInt64
	locked    sql.NullBool
	path      string
	title     string
	beatData  *engine.BeatData
	trackRate float64
}

// values reports what analysis would replace, with the same meaning missing-only analysis gives a kept value.
func (s savedAnalysis) values(hasGrid bool) AnalysisValues {
	var v AnalysisValues
	if s.bpm.Valid && s.bpm.Float64 > 0 {
		v.BPM = &s.bpm.Float64
	}
	if s.key.Valid && s.key.Int64 >= 0 {
		v.Key = &s.key.Int64
	}
	if hasGrid {
		v.GridBPM = new(engine.BeatGridBPM(s.beatData.SampleRate, s.beatData.Adjusted))
	}
	return v
}

func readSavedAnalysis(ctx context.Context, d *sql.DB, libDir string, id int64) (savedAnalysis, error) {
	var saved savedAnalysis
	var path, title, filename sql.NullString
	if err := d.QueryRowContext(ctx, "SELECT bpmAnalyzed, key, isBeatGridLocked, path, title, filename FROM Track WHERE id=?", id).Scan(&saved.bpm, &saved.key, &saved.locked, &path, &title, &filename); err != nil {
		return saved, fmt.Errorf("reading track %d: %w", id, err)
	}
	saved.path = path.String
	saved.title = title.String
	if strings.TrimSpace(saved.title) == "" {
		saved.title = strings.TrimSuffix(filename.String, filepath.Ext(filename.String))
	}
	if saved.path != "" && !filepath.IsAbs(saved.path) {
		saved.path = filepath.Join(libDir, filepath.FromSlash(saved.path))
	}
	var err error
	if saved.beatData, err = beatgrid.Load(ctx, d, id); err != nil {
		var coded *progress.Error
		if !errors.As(err, &coded) || coded.Code != "invalid_beatgrid" {
			return saved, err
		}
		// An unreadable saved grid counts as missing; analysis replaces it.
		saved.beatData = nil
	}
	data, err := readTrackData(ctx, d, id)
	if err != nil {
		return saved, err
	}
	if data != nil {
		if rate := math.Float64frombits(binary.BigEndian.Uint64(data)); rate > 0 && !math.IsInf(rate, 0) {
			saved.trackRate = rate
		}
	}
	return saved, nil
}

func savedAnalysisOutcome(id int64, saved savedAnalysis, s AnalysisSelection) AnalyzedTrack {
	hasGrid := saved.beatData != nil && engine.ValidateBeatAnchors(saved.beatData.Adjusted) == nil
	outcome := AnalyzedTrack{TrackID: id, Title: saved.title, Before: saved.values(hasGrid)}
	wantBPM := s.BPM && !(s.MissingOnly && saved.bpm.Valid && saved.bpm.Float64 > 0)
	wantKey := s.Key && !(s.MissingOnly && saved.key.Valid && saved.key.Int64 >= 0)
	wantGrid := s.Grid && !saved.locked.Bool && !(s.MissingOnly && hasGrid)
	kept := func(want, selected bool) *AnalysisOutcome {
		if !selected {
			return nil
		}
		if want {
			return &AnalysisOutcome{}
		}
		return &AnalysisOutcome{Status: AnalysisKept}
	}
	outcome.BPM, outcome.Key, outcome.Grid = kept(wantBPM, s.BPM), kept(wantKey, s.Key), kept(wantGrid, s.Grid)
	if s.Grid && saved.locked.Bool {
		outcome.Grid.Status = AnalysisLocked
	}
	return outcome
}

func isPendingAnalysis(outcome *AnalysisOutcome) bool {
	return outcome != nil && outcome.Status == ""
}

func prepareAnalysis(ctx context.Context, d *sql.DB, libDir string, id int64, s AnalysisSelection, excl analysisExclusions, reviewID string, cache *AnalysisCache) (*analysisPlan, error) {
	saved, err := readSavedAnalysis(ctx, d, libDir, id)
	if err != nil {
		return nil, err
	}
	outcome := savedAnalysisOutcome(id, saved, s)
	if err := validateTrackExclusion(id, outcome, excl); err != nil {
		return nil, err
	}
	if isPendingAnalysis(outcome.BPM) && excl.excludes(id, "bpm") {
		outcome.BPM.Status = AnalysisKept
	}
	if isPendingAnalysis(outcome.Key) && excl.excludes(id, "key") {
		outcome.Key.Status = AnalysisKept
	}
	if isPendingAnalysis(outcome.Grid) && excl.excludes(id, "grid") {
		outcome.Grid.Status = AnalysisKept
	}
	plan := &analysisPlan{trackID: id, outcome: outcome}
	wantBPM := isPendingAnalysis(outcome.BPM)
	wantKey := isPendingAnalysis(outcome.Key)
	wantGrid := isPendingAnalysis(outcome.Grid)
	if !wantBPM && !wantKey && !wantGrid {
		return plan, nil
	}
	fail := func(code, message string) (*analysisPlan, error) {
		for _, o := range []*AnalysisOutcome{plan.outcome.BPM, plan.outcome.Key, plan.outcome.Grid} {
			if isPendingAnalysis(o) {
				o.Status, o.Error = AnalysisFailed, &AnalysisError{Code: code, Message: message}
			}
		}
		return plan, nil
	}
	if saved.path == "" {
		return fail("audio_unavailable", "The track has no audio file.")
	}
	needTempo := wantBPM || wantGrid
	var result analysis.Result
	var cachedRate float64
	var cachedRateErr error
	fileKey := audioFileKey(saved.path)
	if cached, ok := cache.lookup(reviewID, s.bpmRange(), id, fileKey); ok && cacheCoversOutcome(outcome, cached) {
		if cached.audioErr != nil {
			return fail("audio_unavailable", progress.PublicError(cached.audioErr))
		}
		result = analysis.Result{
			Tempo:    cached.tempo,
			TempoErr: cached.tempoErr,
			Key:      cached.key,
			KeyErr:   cached.keyErr,
			Duration: cached.duration,
		}
		cachedRate = cached.nativeRate
		cachedRateErr = cached.nativeRateErr
	} else {
		result, err = analysis.File(ctx, saved.path, analysis.Options{Tempo: needTempo, Key: wantKey, MinBPM: BPMRanges[s.bpmRange()]})
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			return fail("audio_unavailable", progress.PublicError(err))
		}
	}
	if needTempo {
		plan.applyTempoWithRate(ctx, result, saved, wantBPM, wantGrid, cachedRate, cachedRateErr)
	}
	if wantKey {
		if result.Key == nil {
			plan.outcome.Key.Status, plan.outcome.Key.Error = AnalysisFailed, analysisError(result.KeyErr)
		} else {
			plan.key = &result.Key.Index
			plan.outcome.Key.Status, plan.outcome.Key.Key = AnalysisWritten, &result.Key.Index
		}
	}
	return plan, nil
}

func (p *analysisPlan) applyTempoWithRate(ctx context.Context, result analysis.Result, saved savedAnalysis, wantBPM, wantGrid bool, cachedRate float64, cachedRateErr error) {
	outcomes := []*AnalysisOutcome{}
	if wantBPM {
		outcomes = append(outcomes, p.outcome.BPM)
	}
	if wantGrid {
		outcomes = append(outcomes, p.outcome.Grid)
	}
	failAll := func(e *AnalysisError) {
		for _, o := range outcomes {
			o.Status, o.Error = AnalysisFailed, e
		}
	}
	if result.Tempo == nil {
		failAll(analysisError(result.TempoErr))
		return
	}
	bpm := result.Tempo.BPM
	if wantBPM {
		p.bpm = &bpm
		p.outcome.BPM.Status, p.outcome.BPM.BPM = AnalysisWritten, bpm
	}
	if !wantGrid {
		return
	}
	// Saved cues and loops are positioned with the saved grid's sample rate, so keep it; otherwise use the rate
	// Engine recorded for the track, or the file's own.
	rate := saved.trackRate
	if saved.beatData != nil {
		rate = saved.beatData.SampleRate
	}
	if rate <= 0 {
		if cachedRate > 0 {
			rate = cachedRate
		} else if cachedRateErr != nil {
			p.outcome.Grid.Status, p.outcome.Grid.Error = AnalysisFailed, &AnalysisError{Code: "audio_unavailable", Message: progress.PublicError(cachedRateErr)}
			return
		} else {
			var err error
			if rate, err = analysis.NativeSampleRate(ctx, saved.path); err != nil {
				p.outcome.Grid.Status, p.outcome.Grid.Error = AnalysisFailed, &AnalysisError{Code: "audio_unavailable", Message: progress.PublicError(err)}
				return
			}
		}
	}
	anchors := beatgrid.FromAnalysis(*result.Tempo, rate)
	data, err := engine.NewBeatData(rate, (result.Duration+1)*rate, anchors)
	if err == nil {
		err = beatgrid.Validate(rate, anchors)
	}
	if err != nil {
		p.outcome.Grid.Status, p.outcome.Grid.Error = AnalysisFailed, &AnalysisError{Code: "analysis_failed", Message: progress.PublicError(err)}
		return
	}
	p.grid = &data
	// A written grid defines the track's tempo, as Engine's analyzer does, so its BPM is stored with it, replacing
	// a BPM that missing-only analysis would otherwise keep.
	p.bpm = &bpm
	if p.outcome.BPM != nil && p.outcome.BPM.Status == AnalysisKept {
		p.outcome.BPM.Status, p.outcome.BPM.BPM = AnalysisWritten, bpm
	}
	p.outcome.Grid.Status, p.outcome.Grid.BPM, p.outcome.Grid.TempoMarkers = AnalysisWritten, bpm, len(anchors)-2
}

func analysisError(err error) *AnalysisError {
	switch {
	case errors.Is(err, analysis.ErrNoBeat):
		return &AnalysisError{Code: "no_beat", Message: "No steady beat was detected."}
	case errors.Is(err, analysis.ErrNoKey):
		return &AnalysisError{Code: "no_key", Message: "No musical key was detected."}
	case errors.Is(err, analysis.ErrTooShort):
		return &AnalysisError{Code: "audio_too_short", Message: "The audio is too short to analyze."}
	}
	return &AnalysisError{Code: "analysis_failed", Message: "The audio could not be analyzed."}
}

// write stores the plan's results in one transaction after the guard confirms writing is still allowed.
func (p *analysisPlan) write(ctx context.Context, d *sql.DB, guard WriteGuard) error {
	if p.grid == nil && p.bpm == nil && p.key == nil {
		return nil
	}
	if guard != nil {
		if err := guard(ctx); err != nil {
			return err
		}
	}
	tx, err := d.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if p.grid != nil {
		if err := beatgrid.Save(ctx, tx, p.trackID, *p.grid); err != nil {
			return err
		}
	}
	if p.bpm != nil {
		if err := beatgrid.SaveBPM(ctx, tx, p.trackID, *p.bpm); err != nil {
			return err
		}
	}
	if p.key != nil {
		if err := saveKey(ctx, tx, p.trackID, *p.key); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// trackDataKeyOffset locates the key in Engine's trackData record: a sample rate, a sample count, then the key.
const trackDataKeyOffset = 16

func readTrackData(ctx context.Context, q interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, id int64) ([]byte, error) {
	var exists bool
	if err := q.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM pragma_table_info('PerformanceData') WHERE name='trackData')").Scan(&exists); err != nil || !exists {
		return nil, err
	}
	var blob []byte
	if err := q.QueryRowContext(ctx, "SELECT trackData FROM PerformanceData WHERE trackId=?", id).Scan(&blob); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	if len(blob) < 5 {
		return nil, nil
	}
	data, err := engine.QUncompress(blob)
	if err != nil || len(data) < trackDataKeyOffset+4 {
		// Engine rebuilds unreadable track data; analysis leaves it alone.
		return nil, nil
	}
	return data, nil
}

// saveKey stores the key in Track.key and, when Engine has written track data, in its key field too, because
// Engine reads the key from track data when it loads a track.
func saveKey(ctx context.Context, tx *sql.Tx, id, key int64) error {
	if _, err := tx.ExecContext(ctx, "UPDATE Track SET key=? WHERE id=?", key, id); err != nil {
		return fmt.Errorf("saving track key: %w", err)
	}
	data, err := readTrackData(ctx, tx, id)
	if err != nil || data == nil {
		return err
	}
	data = slices.Clone(data)
	binary.BigEndian.PutUint32(data[trackDataKeyOffset:], uint32(int32(key)))
	blob, err := engine.QCompress(data)
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "UPDATE PerformanceData SET trackData=? WHERE trackId=?", blob, id); err != nil {
		return fmt.Errorf("saving track key: %w", err)
	}
	return nil
}

// undoCoverage states what one Undo of the reviewed analysis does: every track whose
// BPM, key or grid the analysis would write gets its saved values back from the
// collection snapshot.
func (r *AnalysisReport) undoCoverage() undocoverage.Coverage {
	writes := func(o *AnalysisOutcome) bool {
		return o != nil && (o.Status == AnalysisPlanned || o.Status == AnalysisWritten)
	}
	tracks := 0
	for _, t := range r.Tracks {
		if writes(t.BPM) || writes(t.Key) || writes(t.Grid) {
			tracks++
		}
	}
	return undocoverage.Of(undocoverage.RestoresValues(tracks, undocoverage.UnitTrack))
}
