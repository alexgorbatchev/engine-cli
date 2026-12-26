package track

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alexgorbatchev/engine-cli/internal/analysis"
	"github.com/alexgorbatchev/engine-cli/internal/db"
	"github.com/alexgorbatchev/engine-cli/internal/progress"
	"github.com/nateranda/djtools/engine"
)

func TestTrackAnalysisReviewReportsCachedOutcomesPerField(t *testing.T) {
	ctx := t.Context()
	d, lib := trackAnalysisReviewLibrary(t)
	if _, err := d.Exec(`INSERT INTO Track(id,title,bpmAnalyzed,key) VALUES
		(1,'Unavailable',NULL,NULL),(2,'Same key',120,4),(3,'Exclude key',NULL,2),
		(4,'No key detected',NULL,NULL),(5,'Bad rate',NULL,NULL)`); err != nil {
		t.Fatal(err)
	}
	cache := NewAnalysisCache()
	defer cache.Close()
	r := AnalysisRequest{Identifiers: []string{"1", "2", "3", "4", "5"}, AnalysisSelection: all(), Exclude: []string{"3#key"}}
	id, err := cache.store("", r.AnalysisSelection.bpmRange(), map[int64]cachedAudioAnalysis{
		1: {audioErr: errors.New("fixture audio missing")},
		2: {hasKey: true, key: &analysis.Key{Index: 4}, hasTempo: true, tempoErr: analysis.ErrNoBeat},
		3: {hasKey: true, key: &analysis.Key{Index: 4}, hasTempo: true, tempoErr: analysis.ErrNoBeat},
		4: {hasKey: true, keyErr: analysis.ErrNoKey, hasTempo: true, tempoErr: analysis.ErrTooShort},
		5: {hasKey: true, keyErr: analysis.ErrNoKey, hasTempo: true, tempo: &analysis.Tempo{BPM: 120}, nativeRateErr: errors.New("invalid sample rate")},
	})
	if err != nil {
		t.Fatal(err)
	}
	r.ReviewID = id
	report, err := PreviewAnalysisWithCache(ctx, d, lib, r, cache)
	if err != nil || report.ReviewID != id || len(report.Tracks) != 5 {
		t.Fatalf("wrong cached review: %+v %v", report, err)
	}
	tracks := report.Tracks
	if !tracks[0].Computed || tracks[0].BPM.Error.Code != "audio_unavailable" ||
		tracks[0].Key.Error.Code != "audio_unavailable" || tracks[0].Grid.Error.Code != "audio_unavailable" ||
		tracks[1].Key.Status != AnalysisKept || tracks[1].BPM.Error.Code != "no_beat" ||
		tracks[2].Key.Status != AnalysisExcluded || tracks[3].Key.Error.Code != "no_key" ||
		tracks[3].BPM.Error.Code != "audio_too_short" || tracks[4].Grid.Error.Code != "audio_unavailable" ||
		tracks[4].BPM.Status != AnalysisPlanned {
		t.Fatalf("wrong analysis outcome: %+v", tracks)
	}

	r.PlanToken = report.PlanToken
	if _, err := d.Exec("UPDATE Track SET key=7 WHERE id=2"); err != nil {
		t.Fatal(err)
	}
	_, err = AnalyzeWithCache(ctx, d, lib, r, cache, func(context.Context) error {
		t.Fatal("stale review reached the writer")
		return nil
	})
	if progress.ErrorCode(err) != "track_analyze_plan_stale" {
		t.Fatalf("apply accepted stale analysis: %v", err)
	}
}

func TestTrackAnalysisReviewEvictsOldSessionsAndRejectsClosedCache(t *testing.T) {
	cache := NewAnalysisCache()
	defer cache.Close()
	first, err := cache.store("", "wide", map[int64]cachedAudioAnalysis{1: {hasKey: true}})
	if err != nil {
		t.Fatal(err)
	}
	for range maxAnalysisSessions {
		if _, err := cache.store("", "wide", nil); err != nil {
			t.Fatal(err)
		}
	}
	if cache.hasSession(first, "wide") {
		t.Fatal("evicted review can still be loaded")
	}
	cache.Close()
	if _, err := cache.store("", "wide", nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("closed cache accepted a review: %v", err)
	}
}

func TestTrackAnalysisReviewMergesResultsAndDropsInvalidatedSession(t *testing.T) {
	cache := NewAnalysisCache()
	defer cache.Close()
	const trackID = 3
	id, err := cache.store("", "wide", map[int64]cachedAudioAnalysis{
		trackID: {fileKey: "original", hasTempo: true, tempo: &analysis.Tempo{BPM: 120}},
	})
	if err != nil {
		t.Fatal(err)
	}
	update := map[int64]cachedAudioAnalysis{trackID: {fileKey: "original", hasKey: true, key: &analysis.Key{Index: 4}}}
	if reused, err := cache.store(id, "wide", update); err != nil || reused != id {
		t.Fatalf("unchanged file should reuse the session: %q %v", reused, err)
	}
	if got, ok := cache.lookup(id, "wide", trackID, "original"); !ok || got.key == nil || got.tempo == nil ||
		got.key.Index != 4 || got.tempo.BPM != 120 {
		t.Fatalf("second pass lost previously computed results: %+v", got)
	}
	broken := map[int64]cachedAudioAnalysis{trackID: {fileKey: "original", audioErr: errors.New("unreadable audio")}}
	if _, err := cache.store(id, "wide", broken); err != nil {
		t.Fatal(err)
	}
	if got, ok := cache.lookup(id, "wide", trackID, "original"); !ok || got.audioErr == nil || got.hasKey || got.hasTempo {
		t.Fatalf("read failure retained old results: %+v", got)
	}
	cache.delete(id)
	if cache.hasSession(id, "wide") {
		t.Fatal("invalidated session is still available")
	}
}

func TestTrackAnalysisReviewRollsBackTempoWhenKeyCannotBeSaved(t *testing.T) {
	ctx := t.Context()
	d, lib := trackAnalysisReviewLibrary(t)
	path := filepath.Join(lib, "reviewed.wav")
	if err := os.WriteFile(path, []byte("cached fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	physical, err := filepath.EvalSymlinks(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec("INSERT INTO Track(id,title,path,bpmAnalyzed,key) VALUES(1,'Reviewed',?,100,2)", physical); err != nil {
		t.Fatal(err)
	}
	blob, err := engine.QCompress(make([]byte, 68))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`INSERT INTO PerformanceData(trackId,trackData) VALUES(1,?)
		ON CONFLICT(trackId) DO UPDATE SET trackData=excluded.trackData`, blob); err != nil {
		t.Fatal(err)
	}
	cache := NewAnalysisCache()
	defer cache.Close()
	request := AnalysisRequest{Identifiers: []string{"1"}, AnalysisSelection: AnalysisSelection{BPM: true, Key: true}}
	request.ReviewID, err = cache.store("", request.bpmRange(), map[int64]cachedAudioAnalysis{
		1: {fileKey: audioFileKey(physical), hasTempo: true, tempo: &analysis.Tempo{BPM: 124}, hasKey: true, key: &analysis.Key{Index: 6}},
	})
	if err != nil {
		t.Fatal(err)
	}
	preview, err := PreviewAnalysisWithCache(ctx, d, lib, request, cache)
	if err != nil || preview == nil || len(preview.Tracks) != 1 || preview.Tracks[0].BPM.Status != AnalysisPlanned || preview.Tracks[0].Key.Status != AnalysisPlanned {
		t.Fatalf("cached results missing from preview: %+v %v", preview, err)
	}
	request.PlanToken = preview.PlanToken

	guardErr := errors.New("collection became read-only")
	if report, err := AnalyzeWithCache(ctx, d, lib, request, cache, func(context.Context) error {
		return guardErr
	}); !errors.Is(err, guardErr) || report == nil || len(report.Tracks) != 0 {
		t.Fatalf("analysis wrote through a rejected guard: %+v %v", report, err)
	}
	if _, err := d.Exec(`CREATE TRIGGER reject_analysis_key BEFORE UPDATE OF trackData ON PerformanceData
		BEGIN SELECT RAISE(FAIL, 'saved analysis is read-only'); END`); err != nil {
		t.Fatal(err)
	}
	report, err := AnalyzeWithCache(ctx, d, lib, request, cache, nil)
	if err == nil || !strings.Contains(err.Error(), "saved analysis is read-only") || report == nil || len(report.Tracks) != 0 {
		t.Fatalf("analysis reported writes after a transaction failure: %+v %v", report, err)
	}
	var bpm float64
	var key int
	var stored []byte
	if err := d.QueryRow(`SELECT t.bpmAnalyzed, t.key, p.trackData FROM Track t
		JOIN PerformanceData p ON p.trackId=t.id WHERE t.id=1`).Scan(&bpm, &key, &stored); err != nil {
		t.Fatal(err)
	}
	if bpm != 100 || key != 2 || !bytes.Equal(stored, blob) {
		t.Fatalf("analysis partially changed tempo, key, or track data: BPM %v, key %d, data %x", bpm, key, stored)
	}
}

func TestTrackAnalysisReviewApplyReportsCachedAudioAndRateFailures(t *testing.T) {
	d, lib := trackAnalysisReviewLibrary(t)
	path := filepath.Join(lib, "audio.wav")
	if err := os.WriteFile(path, []byte("cached fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec("INSERT INTO Track(id,title,path,bpmAnalyzed) VALUES(1,'Unavailable','missing.wav',100),(2,'No rate','audio.wav',100)"); err != nil {
		t.Fatal(err)
	}
	cache := NewAnalysisCache()
	defer cache.Close()
	request := AnalysisRequest{Identifiers: []string{"1", "2"}, AnalysisSelection: AnalysisSelection{BPM: true, Key: true, Grid: true}}
	var err error
	request.ReviewID, err = cache.store("", request.bpmRange(), map[int64]cachedAudioAnalysis{
		1: {fileKey: audioFileKey(filepath.Join(lib, "missing.wav")), audioErr: errors.New("audio unreadable")},
		2: {fileKey: audioFileKey(path), hasTempo: true, tempo: &analysis.Tempo{BPM: 124},
			hasKey: true, keyErr: analysis.ErrNoKey, nativeRateErr: errors.New("sample rate unavailable")},
	})
	if err != nil {
		t.Fatal(err)
	}
	report, err := AnalyzeWithCache(t.Context(), d, lib, request, cache, nil)
	if err != nil || len(report.Tracks) != 2 {
		t.Fatalf("analysis did not report both tracks: %+v %v", report, err)
	}
	for _, field := range []*AnalysisOutcome{report.Tracks[0].BPM, report.Tracks[0].Key, report.Tracks[0].Grid, report.Tracks[1].Grid} {
		if field == nil || field.Error == nil || field.Status != AnalysisFailed || field.Error.Code != "audio_unavailable" {
			t.Errorf("missing audio failure: %+v", field)
		}
	}
	if outcome := report.Tracks[1].BPM; outcome == nil || outcome.Status != AnalysisWritten || outcome.BPM != 124 {
		t.Fatalf("grid failure discarded independent BPM analysis: %+v", outcome)
	}
	rows, err := d.Query("SELECT bpmAnalyzed FROM Track ORDER BY id")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for _, want := range []float64{100, 124} {
		var bpm float64
		if !rows.Next() {
			t.Fatalf("missing saved BPM %v: %v", want, rows.Err())
		}
		if err := rows.Scan(&bpm); err != nil || bpm != want {
			t.Fatalf("saved BPM = %v, want %v: %v", bpm, want, err)
		}
	}
}

func TestTrackAnalysisReviewFailsToRetainComputedResultsAfterCacheCloses(t *testing.T) {
	d, lib := trackAnalysisReviewLibrary(t)
	if _, err := d.Exec("INSERT INTO Track(id,title) VALUES(1,'No audio')"); err != nil {
		t.Fatal(err)
	}
	cache := NewAnalysisCache()
	cache.Close()
	request := AnalysisRequest{Identifiers: []string{"1"}, AnalysisSelection: AnalysisSelection{BPM: true}, Compute: true}
	if report, err := PreviewAnalysisWithCache(t.Context(), d, lib, request, cache); report != nil || !errors.Is(err, context.Canceled) {
		t.Fatalf("preview claimed to retain results in a closed cache: %+v %v", report, err)
	}
}

func trackAnalysisReviewLibrary(t *testing.T) (*sql.DB, string) {
	t.Helper()
	lib := t.TempDir()
	if _, err := db.CreateLibrary(t.Context(), lib); err != nil {
		t.Fatal(err)
	}
	d, err := db.Open(filepath.Join(lib, "Database2", "m.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Close() })
	return d, lib
}
