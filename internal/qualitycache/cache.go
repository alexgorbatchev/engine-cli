// Package qualitycache stores rebuildable per-library audio quality verdicts
// keyed by file content hash so track listings can display and filter quality
// across reloads and restarts without mutating Engine library databases.
package qualitycache

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/alexgorbatchev/engine-cli/internal/acquire"
	"github.com/alexgorbatchev/engine-cli/internal/mediapath"
)

const cacheVersion = 1

// Record is the quality state reported for one track in track listings.
// Either Verification or ErrorCode is populated.
type Record struct {
	DurationSeconds   float64  `json:"duration_seconds,omitempty"`
	Codec             string   `json:"codec,omitempty"`
	BitrateBps        int      `json:"bitrate_bps,omitempty"`
	BandwidthHz       int      `json:"bandwidth_hz,omitempty"`
	MinBandwidthHz    int      `json:"min_bandwidth_hz,omitempty"`
	MinBitrateBps     int      `json:"min_bitrate_bps,omitempty"`
	MeetsMinimum      *bool    `json:"meets_minimum,omitempty"`
	LowQualityReasons []string `json:"low_quality_reasons,omitempty"`
	PeakDbFS          *float64 `json:"peak_dbfs,omitempty"`
	RMSDbFS           *float64 `json:"rms_dbfs,omitempty"`
	GainOffsetDb      *float64 `json:"gain_offset_db,omitempty"`
	ErrorCode         string   `json:"error_code,omitempty"`
	CheckedAt         int64    `json:"checked_at"`
}

type pathStamp struct {
	Size            int64  `json:"size"`
	ModTimeUnixNano int64  `json:"mod_time_ns"`
	SHA256          string `json:"sha256"`
}

type errorStamp struct {
	Missing         bool   `json:"missing,omitempty"`
	IsDir           bool   `json:"is_dir,omitempty"`
	Size            int64  `json:"size,omitempty"`
	ModTimeUnixNano int64  `json:"mod_time_ns,omitempty"`
	ErrorCode       string `json:"error_code"`
	CheckedAt       int64  `json:"checked_at"`
}

type storedCache struct {
	Version     int                   `json:"version"`
	ByHash      map[string]Record     `json:"by_hash"`
	ByPath      map[string]pathStamp  `json:"by_path"`
	ByPathError map[string]errorStamp `json:"by_path_error,omitempty"`
}

// Snapshot is an immutable read-only view of a library's rebuildable quality
// cache used during track listing enrichment.
type Snapshot struct {
	libDir string
	data   storedCache
}

var (
	muByLib sync.Mutex
	locks   = map[string]*sync.Mutex{}
)

func lockFor(libDir string) *sync.Mutex {
	key := filepath.Clean(libDir)
	muByLib.Lock()
	defer muByLib.Unlock()
	m, ok := locks[key]
	if !ok {
		m = &sync.Mutex{}
		locks[key] = m
	}
	return m
}

func cachePath(libDir string) string {
	return filepath.Join(libDir, ".engine-cli", "quality", "cache.json")
}

func emptyCache() storedCache {
	return storedCache{
		Version:     cacheVersion,
		ByHash:      map[string]Record{},
		ByPath:      map[string]pathStamp{},
		ByPathError: map[string]errorStamp{},
	}
}

func load(libDir string) storedCache {
	if libDir == "" {
		return emptyCache()
	}
	raw, err := os.ReadFile(cachePath(libDir))
	if err != nil {
		return emptyCache()
	}
	var parsed storedCache
	if err := json.Unmarshal(raw, &parsed); err != nil || parsed.Version != cacheVersion {
		return emptyCache()
	}
	if parsed.ByHash == nil {
		parsed.ByHash = map[string]Record{}
	}
	if parsed.ByPath == nil {
		parsed.ByPath = map[string]pathStamp{}
	}
	if parsed.ByPathError == nil {
		parsed.ByPathError = map[string]errorStamp{}
	}
	return parsed
}

func save(libDir string, data storedCache) error {
	target := cachePath(libDir)
	dir := filepath.Dir(target)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	raw, _ := json.Marshal(data)
	tmp, err := os.CreateTemp(dir, "cache-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	_, writeErr := tmp.Write(raw)
	closeErr := tmp.Close()
	if writeErr != nil {
		os.Remove(tmpName)
		return writeErr
	}
	if closeErr != nil {
		os.Remove(tmpName)
		return closeErr
	}
	if err := os.Rename(tmpName, target); err != nil {
		os.Remove(tmpName)
		return err
	}
	return nil
}

func hashFile(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func recordFromVerification(v *acquire.Verification, checkedAt int64) Record {
	peak := v.PeakDbFS
	rms := v.RMSDbFS
	gain := v.GainOffsetDb
	var meets *bool
	if v.MeetsMinimum != nil {
		val := *v.MeetsMinimum
		meets = &val
	}
	var reasons []string
	if len(v.LowQualityReasons) > 0 {
		reasons = append([]string(nil), v.LowQualityReasons...)
	}
	return Record{
		DurationSeconds:   v.DurationSeconds,
		Codec:             v.Codec,
		BitrateBps:        v.BitrateBps,
		BandwidthHz:       v.BandwidthHz,
		MinBandwidthHz:    v.MinBandwidthHz,
		MinBitrateBps:     v.MinBitrateBps,
		MeetsMinimum:      meets,
		LowQualityReasons: reasons,
		PeakDbFS:          &peak,
		RMSDbFS:           &rms,
		GainOffsetDb:      &gain,
		CheckedAt:         checkedAt,
	}
}

// IsCacheableFailure reports whether a per-file failure code belongs in the
// rebuildable cache. Tool or infrastructure failures are never cached.
func IsCacheableFailure(code string) bool {
	switch code {
	case "file_not_found", "path_is_directory", "unsupported_audio_format", "permission_denied":
		return true
	default:
		return false
	}
}

// RecordVerification stores a file's latest quality verdict keyed by its SHA-256
// content hash and current file stamp. Non-regular or missing files are skipped.
func RecordVerification(libDir, filePath string, v *acquire.Verification, now time.Time) error {
	if libDir == "" || filePath == "" || v == nil || v.MeetsMinimum == nil || v.MinBandwidthHz <= 0 {
		return nil
	}
	absPath := filepath.Clean(mediapath.Resolve(libDir, filePath))
	info, err := os.Stat(absPath)
	if err != nil || !info.Mode().IsRegular() {
		return nil
	}
	digest, err := hashFile(absPath)
	if err != nil {
		return nil
	}
	mu := lockFor(libDir)
	mu.Lock()
	defer mu.Unlock()
	data := load(libDir)
	data.ByHash[digest] = recordFromVerification(v, now.Unix())
	data.ByPath[absPath] = pathStamp{
		Size:            info.Size(),
		ModTimeUnixNano: info.ModTime().UnixNano(),
		SHA256:          digest,
	}
	delete(data.ByPathError, absPath)
	return save(libDir, data)
}

// RecordFailure stores a per-file failure code so track listings can filter
// Couldn't check until the file changes or appears on disk.
func RecordFailure(libDir, filePath, code string, now time.Time) error {
	if libDir == "" || filePath == "" || !IsCacheableFailure(code) {
		return nil
	}
	absPath := filepath.Clean(mediapath.Resolve(libDir, filePath))
	info, statErr := os.Stat(absPath)
	var stamp errorStamp
	switch {
	case errors.Is(statErr, os.ErrNotExist):
		stamp = errorStamp{Missing: true, ErrorCode: code, CheckedAt: now.Unix()}
	case statErr == nil:
		stamp = errorStamp{
			IsDir:           info.IsDir(),
			Size:            info.Size(),
			ModTimeUnixNano: info.ModTime().UnixNano(),
			ErrorCode:       code,
			CheckedAt:       now.Unix(),
		}
	default:
		// E.g. permission denied on stat itself.
		stamp = errorStamp{ErrorCode: code, CheckedAt: now.Unix()}
	}
	mu := lockFor(libDir)
	mu.Lock()
	defer mu.Unlock()
	data := load(libDir)
	delete(data.ByPath, absPath)
	data.ByPathError[absPath] = stamp
	return save(libDir, data)
}

// Open loads a read-only snapshot of the library's rebuildable quality cache.
// Missing or unreadable cache files return an empty snapshot without error.
func Open(libDir string) *Snapshot {
	if libDir == "" {
		return &Snapshot{data: emptyCache()}
	}
	mu := lockFor(libDir)
	mu.Lock()
	defer mu.Unlock()
	return &Snapshot{libDir: libDir, data: load(libDir)}
}

// Lookup returns the cached verdict for a track path, or nil when unchecked or
// when the file on disk has changed since the last check.
func (s *Snapshot) Lookup(trackPath string) *Record {
	if s == nil || trackPath == "" || (len(s.data.ByPath) == 0 && len(s.data.ByPathError) == 0) {
		return nil
	}
	absPath := filepath.Clean(mediapath.Resolve(s.libDir, trackPath))
	if stamp, ok := s.data.ByPath[absPath]; ok {
		info, err := os.Stat(absPath)
		if err != nil || !info.Mode().IsRegular() {
			return nil
		}
		if info.Size() == stamp.Size && info.ModTime().UnixNano() == stamp.ModTimeUnixNano {
			if rec, exists := s.data.ByHash[stamp.SHA256]; exists {
				copyRec := rec
				return &copyRec
			}
			return nil
		}
		// File stamp changed: confirm by content hash so identical content still
		// hits while replaced audio invalidates back to Unchecked.
		digest, err := hashFile(absPath)
		if err != nil {
			return nil
		}
		if rec, exists := s.data.ByHash[digest]; exists {
			copyRec := rec
			return &copyRec
		}
		return nil
	}
	if errStamp, ok := s.data.ByPathError[absPath]; ok {
		info, statErr := os.Stat(absPath)
		if errStamp.Missing {
			if errors.Is(statErr, os.ErrNotExist) {
				return &Record{ErrorCode: errStamp.ErrorCode, CheckedAt: errStamp.CheckedAt}
			}
			return nil
		}
		if statErr == nil &&
			info.IsDir() == errStamp.IsDir &&
			info.Size() == errStamp.Size &&
			info.ModTime().UnixNano() == errStamp.ModTimeUnixNano {
			return &Record{ErrorCode: errStamp.ErrorCode, CheckedAt: errStamp.CheckedAt}
		}
		if statErr != nil && !errors.Is(statErr, os.ErrNotExist) && errStamp.ErrorCode == "permission_denied" {
			return &Record{ErrorCode: errStamp.ErrorCode, CheckedAt: errStamp.CheckedAt}
		}
	}
	return nil
}
