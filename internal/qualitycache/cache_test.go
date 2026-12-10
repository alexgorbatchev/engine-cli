package qualitycache

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/alexgorbatchev/engine-cli/internal/acquire"
)

func boolPtr(v bool) *bool { return &v }

func TestRecordVerificationAndInvalidationOnReplace(t *testing.T) {
	lib := t.TempDir()
	audio := filepath.Join(lib, "track.mp3")
	if err := os.WriteFile(audio, []byte("original-audio-bytes"), 0o644); err != nil {
		t.Fatal(err)
	}
	now := time.Unix(1733800000, 0)
	verdict := &acquire.Verification{
		DurationSeconds:   210.5,
		Codec:             "mp3",
		BitrateBps:        320000,
		BandwidthHz:       16100,
		MinBandwidthHz:    19000,
		MeetsMinimum:      boolPtr(false),
		LowQualityReasons: []string{"bandwidth_below_minimum"},
		PeakDbFS:          0.0,
		RMSDbFS:           -8.5,
		GainOffsetDb:      1.2,
	}
	if err := RecordVerification(lib, "track.mp3", verdict, now); err != nil {
		t.Fatal(err)
	}

	snap := Open(lib)
	got := snap.Lookup("track.mp3")
	if got == nil || got.MeetsMinimum == nil || *got.MeetsMinimum || got.BandwidthHz != 16100 || got.MinBandwidthHz != 19000 || got.CheckedAt != now.Unix() {
		t.Fatalf("unexpected cached verdict: %#v", got)
	}
	if got.PeakDbFS == nil || *got.PeakDbFS != 0.0 || len(got.LowQualityReasons) != 1 || got.LowQualityReasons[0] != "bandwidth_below_minimum" {
		t.Fatalf("expected exact peak and reasons, got %#v", got)
	}

	// Touching mtime with identical content still hits the content-keyed cache.
	future := now.Add(5 * time.Minute)
	if err := os.Chtimes(audio, future, future); err != nil {
		t.Fatal(err)
	}
	if same := Open(lib).Lookup(audio); same == nil || same.BandwidthHz != 16100 {
		t.Fatalf("expected content-keyed hit after mtime touch, got %#v", same)
	}

	// Replacing the file with different audio bytes invalidates back to Unchecked.
	if err := os.WriteFile(audio, []byte("upgraded-lossless-audio-bytes-longer"), 0o644); err != nil {
		t.Fatal(err)
	}
	if replaced := Open(lib).Lookup("track.mp3"); replaced != nil {
		t.Fatalf("expected nil (Unchecked) after file replacement, got %#v", replaced)
	}
}

func TestRecordFailureAndRecoveryWhenFileAppears(t *testing.T) {
	lib := t.TempDir()
	missing := filepath.Join(lib, "missing.mp3")
	now := time.Unix(1733800001, 0)

	if err := RecordFailure(lib, missing, "tool_failed", now); err != nil {
		t.Fatal(err)
	}
	if got := Open(lib).Lookup(missing); got != nil {
		t.Fatalf("non-cacheable tool_failed must not cache: %#v", got)
	}

	if err := RecordFailure(lib, missing, "file_not_found", now); err != nil {
		t.Fatal(err)
	}
	got := Open(lib).Lookup(missing)
	if got == nil || got.ErrorCode != "file_not_found" || got.CheckedAt != now.Unix() {
		t.Fatalf("expected cached file_not_found, got %#v", got)
	}

	// Once the file appears on disk, the cached missing error invalidates back to Unchecked.
	if err := os.WriteFile(missing, []byte("restored"), 0o644); err != nil {
		t.Fatal(err)
	}
	if recovered := Open(lib).Lookup(missing); recovered != nil {
		t.Fatalf("expected Unchecked once missing file exists, got %#v", recovered)
	}

	// Unsupported file caches error until replaced.
	bad := filepath.Join(lib, "notes.txt")
	if err := os.WriteFile(bad, []byte("not audio"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := RecordFailure(lib, bad, "unsupported_audio_format", now); err != nil {
		t.Fatal(err)
	}
	if got := Open(lib).Lookup(bad); got == nil || got.ErrorCode != "unsupported_audio_format" {
		t.Fatalf("expected cached unsupported_audio_format, got %#v", got)
	}
	if err := os.WriteFile(bad, []byte("different content length"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := Open(lib).Lookup(bad); got != nil {
		t.Fatalf("expected Unchecked after unsupported file changed, got %#v", got)
	}
}

func TestCorruptOrMissingCacheIsSafe(t *testing.T) {
	lib := t.TempDir()
	if got := Open(lib).Lookup("anything.mp3"); got != nil {
		t.Fatalf("expected nil on missing cache, got %#v", got)
	}
	dir := filepath.Join(lib, ".engine-cli", "quality")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "cache.json"), []byte("{not-json"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := Open(lib).Lookup("anything.mp3"); got != nil {
		t.Fatalf("expected nil on corrupt cache, got %#v", got)
	}
	// Missing verdict or unjudged verification is skipped cleanly.
	if err := RecordVerification(lib, "x.mp3", &acquire.Verification{BandwidthHz: 20000}, time.Now()); err != nil {
		t.Fatal(err)
	}
	if got := Open("").Lookup("x.mp3"); got != nil {
		t.Fatalf("expected nil on empty libDir, got %#v", got)
	}

	// Null maps in a version-1 cache file normalize safely.
	if err := os.WriteFile(filepath.Join(dir, "cache.json"), []byte(`{"version":1}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := Open(lib).Lookup("x.mp3"); got != nil {
		t.Fatalf("expected nil on empty v1 cache, got %#v", got)
	}

	// Removing a previously verified file returns nil (Unchecked).
	audio := filepath.Join(lib, "gone.mp3")
	if err := os.WriteFile(audio, []byte("audio"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := RecordVerification(lib, audio, &acquire.Verification{
		BandwidthHz: 20000, MinBandwidthHz: 19000, MeetsMinimum: boolPtr(true),
	}, time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(audio); err != nil {
		t.Fatal(err)
	}
	if got := Open(lib).Lookup(audio); got != nil {
		t.Fatalf("expected nil after verified file removal, got %#v", got)
	}

	// Non-regular target (directory) is skipped by RecordVerification and cached by RecordFailure.
	subdir := filepath.Join(lib, "folder")
	if err := os.MkdirAll(subdir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := RecordVerification(lib, subdir, &acquire.Verification{
		BandwidthHz: 20000, MinBandwidthHz: 19000, MeetsMinimum: boolPtr(true),
	}, time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := RecordFailure(lib, subdir, "path_is_directory", time.Now()); err != nil {
		t.Fatal(err)
	}
	if got := Open(lib).Lookup(subdir); got == nil || got.ErrorCode != "path_is_directory" {
		t.Fatalf("expected path_is_directory cached, got %#v", got)
	}

	// Save failure when .engine-cli is a regular file returns an error cleanly.
	blocked := t.TempDir()
	if err := os.WriteFile(filepath.Join(blocked, ".engine-cli"), []byte("file"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := RecordFailure(blocked, filepath.Join(blocked, "missing.mp3"), "file_not_found", time.Now()); err == nil {
		t.Fatal("expected save error when .engine-cli is a file")
	}
	// Save failure when cache.json is a directory covers rename cleanup cleanly.
	dirTarget := t.TempDir()
	if err := os.MkdirAll(cachePath(dirTarget), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := RecordFailure(dirTarget, filepath.Join(dirTarget, "missing.mp3"), "file_not_found", time.Now()); err == nil {
		t.Fatal("expected rename error when cache.json is a directory")
	}
	// hashFile error on missing path.
	if _, err := hashFile(filepath.Join(dirTarget, "does-not-exist.mp3")); err == nil {
		t.Fatal("expected hashFile error on missing file")
	}
}
