package track

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"math"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/alexgorbatchev/engine-cli/internal/analysis"
	"github.com/alexgorbatchev/engine-cli/internal/progress"
)

const (
	analysisCacheLifetime = 30 * time.Minute
	maxAnalysisSessions   = 16
)

type cachedAudioAnalysis struct {
	fileKey       string
	hasTempo      bool
	tempo         *analysis.Tempo
	tempoErr      error
	duration      float64
	nativeRate    float64
	nativeRateErr error
	hasKey        bool
	key           *analysis.Key
	keyErr        error
	audioErr      error
}

type analysisSession struct {
	bpmRange   string
	tracks     map[int64]cachedAudioAnalysis
	expiration *time.Timer
}

// AnalysisCache retains audio-decoded preview results per review session so option tweaks, exclusion changes, stale
// re-reviews, and apply reuse them without decoding audio again for the same BPM range.
type AnalysisCache struct {
	mu       sync.Mutex
	sessions map[string]*analysisSession
	order    []string
	closed   bool
}

// NewAnalysisCache creates a bounded, expiring cache for track analysis previews.
func NewAnalysisCache() *AnalysisCache {
	return &AnalysisCache{sessions: make(map[string]*analysisSession)}
}

// Close stops all expiration timers and drops retained preview sessions.
func (c *AnalysisCache) Close() {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.closed = true
	for _, s := range c.sessions {
		if s.expiration != nil {
			s.expiration.Stop()
		}
	}
	clear(c.sessions)
	c.order = nil
}

func (c *AnalysisCache) lookup(reviewID, bpmRange string, trackID int64, fileKey string) (cachedAudioAnalysis, bool) {
	if c == nil || reviewID == "" {
		return cachedAudioAnalysis{}, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	session, ok := c.sessions[reviewID]
	if !ok || session.bpmRange != bpmRange {
		return cachedAudioAnalysis{}, false
	}
	entry, ok := session.tracks[trackID]
	if !ok || entry.fileKey != fileKey {
		return cachedAudioAnalysis{}, false
	}
	return entry, true
}

func (c *AnalysisCache) hasSession(reviewID, bpmRange string) bool {
	if c == nil || reviewID == "" {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	session, ok := c.sessions[reviewID]
	return ok && session.bpmRange == bpmRange
}

func (c *AnalysisCache) store(reviewID, bpmRange string, updates map[int64]cachedAudioAnalysis) (string, error) {
	if c == nil {
		return "", nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return "", context.Canceled
	}
	if c.sessions == nil {
		c.sessions = make(map[string]*analysisSession)
	}
	session, ok := c.sessions[reviewID]
	if !ok || session.bpmRange != bpmRange {
		reviewID = rand.Text()
		for len(c.order) >= maxAnalysisSessions {
			oldest := c.order[0]
			c.order = c.order[1:]
			if evict, exists := c.sessions[oldest]; exists {
				if evict.expiration != nil {
					evict.expiration.Stop()
				}
				delete(c.sessions, oldest)
			}
		}
		id := reviewID
		session = &analysisSession{
			bpmRange: bpmRange,
			tracks:   make(map[int64]cachedAudioAnalysis, len(updates)),
			expiration: time.AfterFunc(analysisCacheLifetime, func() {
				c.delete(id)
			}),
		}
		c.sessions[reviewID] = session
		c.order = append(c.order, reviewID)
	} else if session.expiration != nil {
		session.expiration.Reset(analysisCacheLifetime)
	}
	for id, next := range updates {
		prev, existed := session.tracks[id]
		if !existed || prev.fileKey != next.fileKey {
			session.tracks[id] = next
			continue
		}
		// Merge newly computed tempo or key into an existing entry for the same unchanged file.
		if next.audioErr != nil {
			session.tracks[id] = next
			continue
		}
		merged := prev
		merged.audioErr = nil
		if next.hasTempo {
			merged.hasTempo = true
			merged.tempo = next.tempo
			merged.tempoErr = next.tempoErr
			merged.duration = next.duration
			if next.nativeRate > 0 || next.nativeRateErr != nil {
				merged.nativeRate = next.nativeRate
				merged.nativeRateErr = next.nativeRateErr
			}
		}
		if next.hasKey {
			merged.hasKey = true
			merged.key = next.key
			merged.keyErr = next.keyErr
		}
		session.tracks[id] = merged
	}
	return reviewID, nil
}

func (c *AnalysisCache) delete(reviewID string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if session, ok := c.sessions[reviewID]; ok {
		if session.expiration != nil {
			session.expiration.Stop()
		}
		delete(c.sessions, reviewID)
	}
	c.order = slices.DeleteFunc(c.order, func(id string) bool { return id == reviewID })
}

func audioFileKey(path string) string {
	if path == "" {
		return ""
	}
	info, err := os.Stat(path)
	if err != nil {
		return path
	}
	return fmt.Sprintf("%s|%d|%d", path, info.Size(), info.ModTime().UnixNano())
}

// analysisExclusions stores validated per-track and per-analysis exclusions for a request.
type analysisExclusions struct {
	normalized []string
	all        map[int64]bool
	fields     map[int64]map[string]bool
}

func parseAnalysisExclusions(raw []string) (analysisExclusions, error) {
	out := analysisExclusions{
		all:    make(map[int64]bool),
		fields: make(map[int64]map[string]bool),
	}
	if len(raw) == 0 {
		return out, nil
	}
	seen := make(map[string]bool, len(raw))
	for _, entry := range raw {
		trimmed := strings.TrimSpace(entry)
		if trimmed == "" {
			return out, &progress.Error{Code: "invalid_parameters", Cause: errors.New("exclude entries must name a track ID or <track_id>#<bpm|key|grid>")}
		}
		idPart, field, hasField := strings.Cut(trimmed, "#")
		id, err := strconv.ParseInt(idPart, 10, 64)
		if err != nil || id <= 0 {
			return out, &progress.Error{Code: "invalid_parameters", Cause: fmt.Errorf("invalid exclude track ID %q", entry)}
		}
		if hasField {
			if field != "bpm" && field != "key" && field != "grid" {
				return out, &progress.Error{Code: "invalid_parameters", Cause: fmt.Errorf("invalid exclude analysis %q: use bpm, key, or grid", field)}
			}
			key := fmt.Sprintf("%d#%s", id, field)
			if !seen[key] {
				seen[key] = true
				out.normalized = append(out.normalized, key)
			}
			if out.fields[id] == nil {
				out.fields[id] = make(map[string]bool)
			}
			out.fields[id][field] = true
		} else {
			key := strconv.FormatInt(id, 10)
			if !seen[key] {
				seen[key] = true
				out.normalized = append(out.normalized, key)
			}
			out.all[id] = true
		}
	}
	slices.Sort(out.normalized)
	return out, nil
}

func (e analysisExclusions) excludes(trackID int64, field string) bool {
	if e.all[trackID] {
		return true
	}
	return e.fields[trackID][field]
}

// isTempoFolded reports whether the saved BPM falls outside the chosen BPM range or whether a newly detected tempo
// folds it by roughly a factor of two (half-time or double-time).
func isTempoFolded(beforeBPM *float64, minBPM float64, afterBPM *float64) bool {
	if beforeBPM == nil || *beforeBPM <= 0 {
		return false
	}
	outside := *beforeBPM < minBPM || *beforeBPM >= minBPM*2
	if afterBPM == nil || *afterBPM <= 0 {
		return outside
	}
	if outside {
		return true
	}
	ratio := *afterBPM / *beforeBPM
	return math.Abs(ratio-2) <= 0.1 || math.Abs(ratio-0.5) <= 0.05
}
