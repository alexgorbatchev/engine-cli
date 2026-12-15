package api

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"

	"github.com/alexgorbatchev/engine-cli/internal/beatgrid"
	"github.com/alexgorbatchev/engine-cli/internal/db"
	"github.com/alexgorbatchev/engine-cli/internal/history"
	"github.com/alexgorbatchev/engine-cli/internal/performance"
	"github.com/alexgorbatchev/engine-cli/internal/staging"
	"github.com/alexgorbatchev/engine-cli/internal/systemcheck"
	"github.com/alexgorbatchev/engine-cli/internal/undocoverage"
)

// Real Engine DJ Desktop-written PerformanceData row (44.1 kHz, 8 hot cues).
const (
	desktopUpgradeBeatHex  = "0000008a789c7378dad1c000048e09810a209a910102988a1e86272ffaffe2c09fff10b0052493c0c02023fc92f14c5082e306984a244d14e863600000c9182719"
	desktopUpgradeCuesHex  = "000000a9789c636000030e56e7d254054347018d394f1dbe74fdff72d9022c62e4e8257f526a3f77f9fff78d06601163c7c0471c374f35befabf2af40858c4c431322b71a2e1ea8fffcf195982454c1d2365ed7db2fee8ff6f3be60d1631738cdcde7cf547f496ff0ac70ac022e68e512ccbc02633ac580916b1704cd0b1badfbadbeabf68e12387db4aff81e00f038c01006b7f48ba"
	desktopUpgradeLoopsHex = "080000000000000000000000000000f0bf000000000000f0bf00000000000000000000000000f0bf000000000000f0bf00000000000000000000000000f0bf000000000000f0bf00000000000000000000000000f0bf000000000000f0bf00000000000000000000000000f0bf000000000000f0bf00000000000000000000000000f0bf000000000000f0bf00000000000000000000000000f0bf000000000000f0bf00000000000000000000000000f0bf000000000000f0bf000000000000"
)

// writeBeatPulseWAV writes a deterministic 120 BPM click+harmonic WAV that
// ffmpeg, ffprobe, and Engine's BPM/key/grid analyzer can decode cleanly.
func writeBeatPulseWAV(t *testing.T, path string, seconds int) {
	t.Helper()
	const sampleRate = 44100
	totalFrames := sampleRate * seconds
	dataSize := totalFrames * 2
	var buf bytes.Buffer
	buf.WriteString("RIFF")
	_ = binary.Write(&buf, binary.LittleEndian, uint32(36+dataSize))
	buf.WriteString("WAVEfmt ")
	_ = binary.Write(&buf, binary.LittleEndian, uint32(16))
	_ = binary.Write(&buf, binary.LittleEndian, uint16(1))
	_ = binary.Write(&buf, binary.LittleEndian, uint16(1))
	_ = binary.Write(&buf, binary.LittleEndian, uint32(sampleRate))
	_ = binary.Write(&buf, binary.LittleEndian, uint32(sampleRate*2))
	_ = binary.Write(&buf, binary.LittleEndian, uint16(2))
	_ = binary.Write(&buf, binary.LittleEndian, uint16(16))
	buf.WriteString("data")
	_ = binary.Write(&buf, binary.LittleEndian, uint32(dataSize))
	// 120 BPM = 2 beats/sec = 22050 frames per beat.
	for i := 0; i < totalFrames; i++ {
		beatPos := i % (sampleRate / 2)
		env := 0.25
		if beatPos < 1800 {
			env = 0.9 * (1 - float64(beatPos)/1800)
		}
		sec := float64(i) / sampleRate
		sample := env * (0.6*math.Sin(2*math.Pi*220*sec) + 0.4*math.Sin(2*math.Pi*440*sec))
		_ = binary.Write(&buf, binary.LittleEndian, int16(sample*28000))
	}
	if err := os.WriteFile(path, buf.Bytes(), 0o640); err != nil {
		t.Fatal(err)
	}
}

func TestUpgradePreviewAudioPCMAndTimingChoiceCode(t *testing.T) {
	s, lib := testAPI(t)
	ctx := context.Background()
	originalPath := filepath.Join(lib, "song.mp3")
	writeBeatPulseWAV(t, originalPath, 2)
	database, err := db.Open(filepath.Join(lib, "Database2", "m.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	if _, err := database.Exec(`CREATE TABLE PerformanceData (trackId INTEGER, beatData BLOB, quickCues BLOB, loops BLOB, activeOnLoadLoops INTEGER);
		INSERT INTO PerformanceData (trackId, quickCues) VALUES (1, x'0102')`); err != nil {
		t.Fatal(err)
	}
	s.config.CheckSystem = desktopClosed

	store := staging.New(lib)
	item, err := store.Create(ctx, staging.Item{Kind: "track", Title: "Preview candidate", Status: "ready"})
	if err != nil {
		t.Fatal(err)
	}
	dir, err := store.Directory(ctx, item.ID)
	if err != nil {
		t.Fatal(err)
	}
	item.AudioPath = item.ID + "/audio.wav"
	stagedPath := filepath.Join(dir, "audio.wav")
	writeBeatPulseWAV(t, stagedPath, 4)
	if err := store.Update(ctx, *item); err != nil {
		t.Fatal(err)
	}
	stagedBytes, err := os.ReadFile(stagedPath)
	if err != nil {
		t.Fatal(err)
	}

	s.config.ToolRunner = func(_ context.Context, name string, args ...string) ([]byte, error) {
		path := args[len(args)-1]
		switch name {
		case "fetch-track":
			if path == originalPath {
				return json.Marshal(map[string]any{"status": "success", "verification": (upgradeFile{16700, false, "2"}).verdict(-1)})
			}
			return json.Marshal(map[string]any{"status": "success", "verification": (upgradeFile{20200, false, "4"}).verdict(-1)})
		case "ffprobe":
			if path == originalPath {
				return []byte(`{"format":{"duration":"2.0","bit_rate":"128000"},"streams":[{"codec_type":"audio","codec_name":"mp3"}]}`), nil
			}
			return []byte(`{"format":{"duration":"4.0","bit_rate":"705600"},"streams":[{"codec_type":"audio","codec_name":"pcm_s16le"}]}`), nil
		case "ffmpeg":
			return nil, os.WriteFile(path, stagedBytes, 0o600)
		}
		return nil, fmt.Errorf("unexpected command %s %v", name, args)
	}

	// Missing token returns 404 upgrade_preview_unavailable on audio and PCM endpoints.
	for _, tc := range []struct {
		method, path, body, ctype string
	}{
		{http.MethodGet, "http://127.0.0.1/v1/upgrades/missing-token/audio", "", ""},
		{http.MethodPost, "http://127.0.0.1/v1/upgrades/missing-token/pcm", `{"sample_rate":44100}`, "application/json"},
	} {
		req := httptest.NewRequest(tc.method, tc.path, bytes.NewBufferString(tc.body))
		if tc.ctype != "" {
			req.Header.Set("Content-Type", tc.ctype)
		}
		rec := httptest.NewRecorder()
		s.ServeHTTP(rec, req)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("%s %s status=%d, want 404 (body=%s)", tc.method, tc.path, rec.Code, rec.Body.String())
		}
		var payload map[string]map[string]string
		if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil || payload["error"]["code"] != "upgrade_preview_unavailable" {
			t.Fatalf("%s %s body=%s, want upgrade_preview_unavailable", tc.method, tc.path, rec.Body.String())
		}
	}

	// Prepare a reviewed replacement.
	prepJob := runAPIJob(t, s, "track.upgrade", fmt.Sprintf(`{"identifier":"1","dry_run":true,"staging_id":%q}`, item.ID))
	plan := prepJob["result"].(map[string]any)
	// The replacement has another extension, so Undo deletes it and restores the original file.
	assertUndoCoverage(t, plan, undocoverage.Of(undocoverage.DeletesCreatedFiles(1), undocoverage.RestoresDeletedFiles(1), undocoverage.RestoresValues(1, undocoverage.UnitTrack)))
	token := plan["plan_token"].(string)

	// Cross-origin no-cors audio load is rejected with origin_required.
	corsReq := httptest.NewRequest(http.MethodGet, "http://127.0.0.1/v1/upgrades/"+token+"/audio", nil)
	corsReq.Header.Set("Sec-Fetch-Dest", "audio")
	corsReq.Header.Set("Sec-Fetch-Site", "cross-site")
	corsRec := httptest.NewRecorder()
	s.ServeHTTP(corsRec, corsReq)
	if corsRec.Code != http.StatusForbidden {
		t.Fatalf("cross-site no-cors audio status=%d, want 403", corsRec.Code)
	}

	// Preview audio streams the prepared file bytes with audio/* Content-Type.
	audioReq := httptest.NewRequest(http.MethodGet, "http://127.0.0.1/v1/upgrades/"+token+"/audio", nil)
	audioRec := httptest.NewRecorder()
	s.ServeHTTP(audioRec, audioReq)
	if audioRec.Code != http.StatusOK || !bytes.Equal(audioRec.Body.Bytes(), stagedBytes) {
		t.Fatalf("GET preview audio status=%d len=%d, want 200 len=%d", audioRec.Code, audioRec.Body.Len(), len(stagedBytes))
	}

	// Preview PCM generation creates a readable PCM generation when native decoder is available.
	pcmReq := httptest.NewRequest(http.MethodPost, "http://127.0.0.1/v1/upgrades/"+token+"/pcm", bytes.NewBufferString(`{"sample_rate":44100}`))
	pcmReq.Header.Set("Content-Type", "application/json")
	pcmRec := httptest.NewRecorder()
	s.ServeHTTP(pcmRec, pcmReq)
	if pcmRec.Code == http.StatusCreated {
		var meta map[string]any
		if err := json.Unmarshal(pcmRec.Body.Bytes(), &meta); err != nil || meta["id"] == "" {
			t.Fatalf("unexpected PCM metadata %s", pcmRec.Body.String())
		}
		delReq := httptest.NewRequest(http.MethodDelete, "http://127.0.0.1/v1/pcm/"+meta["id"].(string), nil)
		delRec := httptest.NewRecorder()
		s.ServeHTTP(delRec, delReq)
		if delRec.Code != http.StatusNoContent {
			t.Fatalf("DELETE PCM status=%d, want 204", delRec.Code)
		}
	} else if pcmRec.Code != http.StatusServiceUnavailable {
		t.Fatalf("POST preview PCM status=%d body=%s", pcmRec.Code, pcmRec.Body.String())
	}

	// Applying without keep_timing or clear_timing refuses with stable upgrade_timing_choice_required.
	refused := awaitAPIJob(t, s, submitAPIJob(t, s, "track.upgrade", fmt.Sprintf(`{"identifier":"1","plan_token":%q}`, token)))
	failure, _ := refused["error"].(map[string]any)
	if refused["state"] != "failed" || failure["code"] != "upgrade_timing_choice_required" {
		t.Fatalf("expected upgrade_timing_choice_required, got %v", refused)
	}
}

func TestUpgradeClearTimingAnalyzesAndUndoesToDesktopState(t *testing.T) {
	for _, tool := range []string{"ffmpeg", "ffprobe"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s unavailable", tool)
		}
	}
	ctx := context.Background()
	lib := t.TempDir()
	if _, err := db.CreateLibrary(ctx, lib); err != nil {
		t.Fatal(err)
	}
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	s, err := New(Config{LibraryDir: lib, NoBackup: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	originalPath := filepath.Join(lib, "song.wav")
	writeBeatPulseWAV(t, originalPath, 6)

	database, err := db.Open(filepath.Join(lib, "Database2", "m.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	if _, err := database.Exec(`INSERT INTO Track (id, title, artist, path, filename, fileType, length, isBeatGridLocked, originDatabaseUuid, originTrackId) VALUES (1, 'Curated title', 'Artist', 'song.wav', 'song.wav', 'wav', 6, 0, 'origin-db', 1)`); err != nil {
		t.Fatal(err)
	}
	// Write real Engine DJ Desktop-written cues, loops, and beat grid to the track before upgrading.
	origGrid, err := hex.DecodeString(desktopUpgradeBeatHex)
	if err != nil {
		t.Fatal(err)
	}
	origCues, err := hex.DecodeString(desktopUpgradeCuesHex)
	if err != nil {
		t.Fatal(err)
	}
	origLoops, err := hex.DecodeString(desktopUpgradeLoopsHex)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.Exec(
		`INSERT OR REPLACE INTO PerformanceData (trackId, beatData, quickCues, loops, activeOnLoadLoops) VALUES (1, ?, ?, ?, 0)`,
		origGrid, origCues, origLoops,
	); err != nil {
		t.Fatal(err)
	}
	beforePerf, err := performance.Inspect(ctx, database, lib, "1")
	if err != nil || len(beforePerf.Cues) == 0 {
		t.Fatalf("failed to inspect initial Desktop performance fixture: %+v %v", beforePerf, err)
	}
	beforeGrid, err := beatgrid.Load(ctx, database, 1)
	if err != nil || beforeGrid == nil || len(beforeGrid.Adjusted) == 0 {
		t.Fatalf("failed to inspect initial Desktop beat grid fixture: %+v %v", beforeGrid, err)
	}

	s.config.CheckSystem = func(context.Context, []string) (*systemcheck.Report, error) {
		return desktopClosed(ctx, nil)
	}
	store := staging.New(lib)
	item, err := store.Create(ctx, staging.Item{Kind: "track", Title: "Extended WAV", Status: "ready"})
	if err != nil {
		t.Fatal(err)
	}
	dir, err := store.Directory(ctx, item.ID)
	if err != nil {
		t.Fatal(err)
	}
	item.AudioPath = item.ID + "/audio.wav"
	stagedPath := filepath.Join(dir, "audio.wav")
	writeBeatPulseWAV(t, stagedPath, 10)
	if err := store.Update(ctx, *item); err != nil {
		t.Fatal(err)
	}
	stagedBytes, err := os.ReadFile(stagedPath)
	if err != nil {
		t.Fatal(err)
	}
	origBytes, err := os.ReadFile(originalPath)
	if err != nil {
		t.Fatal(err)
	}

	s.config.ToolRunner = func(_ context.Context, name string, args ...string) ([]byte, error) {
		path := args[len(args)-1]
		switch name {
		case "fetch-track":
			if path == originalPath {
				return json.Marshal(map[string]any{"status": "success", "verification": (upgradeFile{16700, false, "6"}).verdict(-1)})
			}
			return json.Marshal(map[string]any{"status": "success", "verification": (upgradeFile{21000, false, "10"}).verdict(-1)})
		case "ffprobe":
			if path == originalPath {
				return []byte(`{"format":{"duration":"6.0","bit_rate":"705600"},"streams":[{"codec_type":"audio","codec_name":"pcm_s16le"}]}`), nil
			}
			return []byte(`{"format":{"duration":"10.0","bit_rate":"705600"},"streams":[{"codec_type":"audio","codec_name":"pcm_s16le"}]}`), nil
		case "ffmpeg":
			return nil, os.WriteFile(path, stagedBytes, 0o600)
		}
		return nil, fmt.Errorf("unexpected command %s %v", name, args)
	}

	// First test KeepTiming preserves exact cues, loops, and grid via read endpoints, then undo.
	prepKeep := runAPIJob(t, s, "track.upgrade", fmt.Sprintf(`{"identifier":"1","dry_run":true,"staging_id":%q}`, item.ID))
	keepToken := prepKeep["result"].(map[string]any)["plan_token"].(string)
	keepJob := runAPIJob(t, s, "track.upgrade", fmt.Sprintf(`{"identifier":"1","plan_token":%q,"keep_timing":true}`, keepToken))
	savedPerf, err := performance.Inspect(ctx, database, lib, "1")
	if err != nil {
		t.Fatal(err)
	}
	if len(savedPerf.Cues) != len(beforePerf.Cues) || savedPerf.Cues[0].Position != beforePerf.Cues[0].Position {
		t.Fatalf("keep_timing did not preserve cues: got %+v, want %+v", savedPerf.Cues, beforePerf.Cues)
	}
	keptGrid, err := beatgrid.Load(ctx, database, 1)
	if err != nil || keptGrid == nil || len(keptGrid.Adjusted) != len(beforeGrid.Adjusted) || keptGrid.Adjusted[0] != beforeGrid.Adjusted[0] {
		t.Fatalf("keep_timing did not preserve beat grid: %+v %v", keptGrid, err)
	}
	if _, err := history.Undo(ctx, lib, keepJob["history_id"].(string), history.UndoOptions{}); err != nil {
		t.Fatal(err)
	}

	// Now test ClearTiming clears saved markers, analyzes the new file in the same job, and undoes in one step.
	prepClear := runAPIJob(t, s, "track.upgrade", fmt.Sprintf(`{"identifier":"1","dry_run":true,"staging_id":%q}`, item.ID))
	clearToken := prepClear["result"].(map[string]any)["plan_token"].(string)
	clearJob := runAPIJob(t, s, "track.upgrade", fmt.Sprintf(`{"identifier":"1","plan_token":%q,"clear_timing":true}`, clearToken))
	clearResult := clearJob["result"].(map[string]any)
	if clearResult["timing_cleared"] != true {
		t.Fatalf("expected timing_cleared=true, got %v", clearResult)
	}
	if clearResult["reanalysis_required"] != false {
		t.Fatalf("expected reanalysis_required=false after clear_timing analysis, got %v", clearResult)
	}
	if clearResult["analysis"] == nil {
		t.Fatalf("expected analysis outcome in clear_timing result, got %v", clearResult)
	}
	clearedPerf, err := performance.Inspect(ctx, database, lib, "1")
	if err != nil {
		t.Fatal(err)
	}
	if len(clearedPerf.Cues) != 0 || len(clearedPerf.Loops) != 0 {
		t.Fatalf("clear_timing left saved cues/loops: %+v", clearedPerf)
	}
	newGrid, err := beatgrid.Load(ctx, database, 1)
	if err != nil || newGrid == nil || len(newGrid.Adjusted) == 0 {
		t.Fatalf("clear_timing did not write an analyzed beat grid: %+v %v", newGrid, err)
	}

	// One Undo restores original audio file AND exact Desktop PerformanceData bytes!
	historyID := clearJob["history_id"].(string)
	if _, err := history.Undo(ctx, lib, historyID, history.UndoOptions{}); err != nil {
		t.Fatal(err)
	}
	restoredAudio, err := os.ReadFile(originalPath)
	if err != nil || !bytes.Equal(restoredAudio, origBytes) {
		t.Fatalf("undo did not restore original audio bytes (%v)", err)
	}
	var gotGrid, gotCues, gotLoops []byte
	if err := database.QueryRow(`SELECT beatData, quickCues, loops FROM PerformanceData WHERE trackId=1`).Scan(&gotGrid, &gotCues, &gotLoops); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(gotGrid, origGrid) || !slices.Equal(gotCues, origCues) || !slices.Equal(gotLoops, origLoops) {
		t.Fatalf("undo did not restore exact Engine DJ Desktop PerformanceData bytes")
	}
}
