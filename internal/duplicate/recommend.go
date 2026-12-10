package duplicate

import (
	"fmt"
	"math"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

// AlignmentOffset records the acoustic time offset (in seconds) between two
// copies whose cached Chromaprint fingerprints align.
type AlignmentOffset struct {
	IDs           [2]int64 `json:"ids"`
	OffsetSeconds float64  `json:"offset_seconds"`
}

var losslessFormats = map[string]bool{
	"flac": true,
	"alac": true,
	"wav":  true,
	"aiff": true,
	"aif":  true,
	"pcm":  true,
	"dsf":  true,
	"dff":  true,
	"ape":  true,
	"wv":   true,
}

func isLossless(fileType string) bool {
	return losslessFormats[strings.ToLower(strings.TrimSpace(fileType))]
}

func formatLabel(t Track) string {
	fmtName := strings.ToUpper(strings.TrimSpace(t.FileType))
	if fmtName == "" {
		fmtName = strings.ToUpper(strings.TrimPrefix(filepath.Ext(t.Filename), "."))
	}
	if fmtName == "" {
		fmtName = "Audio"
	}
	if !isLossless(t.FileType) && t.Bitrate > 0 {
		return fmt.Sprintf("%s %d", fmtName, t.Bitrate)
	}
	return fmtName
}

func effectiveDuration(t Track) float64 {
	if t.DurationSeconds > 0 {
		return t.DurationSeconds
	}
	return float64(t.Length)
}

func tracksSameLength(a, b Track) bool {
	da, db := effectiveDuration(a), effectiveDuration(b)
	if da <= 0 || db <= 0 {
		return a.Length == b.Length
	}
	return math.Abs(da-db) <= SameLengthTolerance
}

func groupSameLength(tracks []Track) bool {
	if len(tracks) < 2 {
		return true
	}
	minD, maxD := effectiveDuration(tracks[0]), effectiveDuration(tracks[0])
	for _, t := range tracks[1:] {
		d := effectiveDuration(t)
		if d < minD {
			minD = d
		}
		if d > maxD {
			maxD = d
		}
	}
	if minD <= 0 && maxD <= 0 {
		return true
	}
	if minD <= 0 {
		return false
	}
	return maxD-minD <= SameLengthTolerance
}

func timingScore(t Track) int {
	score := 0
	if t.HasGrid {
		score += 2
	}
	if t.CueCount > 0 {
		score += t.CueCount
	} else if t.HasCues {
		score++
	}
	if t.LoopCount > 0 {
		score += t.LoopCount
	} else if t.HasLoops {
		score++
	}
	return score
}

func playScore(t Track) int64 {
	if t.PlayCount != nil {
		return int64(*t.PlayCount)
	}
	if t.IsPlayed || t.TimeLastPlayed > 0 {
		return 1
	}
	return 0
}

func formatDurationShort(seconds float64) string {
	total := int(math.Round(seconds))
	if total < 0 {
		total = 0
	}
	return fmt.Sprintf("%d:%02d", total/60, total%60)
}

func canonicalGroupKey(ids []int64) string {
	sorted := append([]int64(nil), ids...)
	slices.Sort(sorted)
	parts := make([]string, len(sorted))
	for i, id := range sorted {
		parts[i] = strconv.FormatInt(id, 10)
	}
	return strings.Join(parts, ",")
}

func relativeFolder(lib, trackPath string) string {
	clean := strings.TrimSpace(trackPath)
	if clean == "" {
		return ""
	}
	if lib != "" && filepath.IsAbs(clean) {
		if rel, err := filepath.Rel(lib, clean); err == nil && !strings.HasPrefix(rel, "..") {
			clean = rel
		}
	}
	dir := filepath.ToSlash(filepath.Dir(filepath.FromSlash(clean)))
	if dir == "." || dir == "/" {
		return ""
	}
	return strings.TrimPrefix(dir, "./")
}

// recommendBestCopy applies the visible best-copy rule chain:
// lossless > higher bitrate > longer duration > saved timing > rating > playlists > plays.
// When the top candidates tie across every rule, it returns nil so the user chooses.
func recommendBestCopy(tracks []Track) (keepID *int64, reason, code string) {
	if len(tracks) < 2 {
		return nil, "", ""
	}
	type rule struct {
		code   string
		score  func(Track) float64
		reason func(win, runnerUp Track) string
	}
	rules := []rule{
		{
			code: "lossless",
			score: func(t Track) float64 {
				if isLossless(t.FileType) {
					return 1
				}
				return 0
			},
			reason: func(win, runnerUp Track) string {
				return fmt.Sprintf("%s beats %s", formatLabel(win), formatLabel(runnerUp))
			},
		},
		{
			code: "bitrate",
			score: func(t Track) float64 {
				return float64(t.Bitrate)
			},
			reason: func(win, runnerUp Track) string {
				return fmt.Sprintf("%s beats %s", formatLabel(win), formatLabel(runnerUp))
			},
		},
		{
			code: "length",
			score: func(t Track) float64 {
				return effectiveDuration(t)
			},
			reason: func(win, runnerUp Track) string {
				return fmt.Sprintf("Longer copy (%s vs %s)", formatDurationShort(effectiveDuration(win)), formatDurationShort(effectiveDuration(runnerUp)))
			},
		},
		{
			code: "timing",
			score: func(t Track) float64 {
				return float64(timingScore(t))
			},
			reason: func(win, _ Track) string {
				return fmt.Sprintf("%s has saved cues, loops or grid", formatLabel(win))
			},
		},
		{
			code: "rating",
			score: func(t Track) float64 {
				return float64(t.RatingStars)
			},
			reason: func(win, _ Track) string {
				return fmt.Sprintf("Higher rating (%d★)", win.RatingStars)
			},
		},
		{
			code: "playlists",
			score: func(t Track) float64 {
				return float64(len(t.Playlists))
			},
			reason: func(win, _ Track) string {
				if len(win.Playlists) == 1 {
					return "In 1 playlist"
				}
				return fmt.Sprintf("In %d playlists", len(win.Playlists))
			},
		},
		{
			code: "plays",
			score: func(t Track) float64 {
				return float64(playScore(t))
			},
			reason: func(_, _ Track) string {
				return "Played more often"
			},
		},
	}

	candidates := append([]Track(nil), tracks...)
	decidedCode := ""
	decidedReason := ""
	for _, r := range rules {
		best := r.score(candidates[0])
		for _, c := range candidates[1:] {
			if s := r.score(c); s > best {
				best = s
			}
		}
		var winners, losers []Track
		for _, c := range candidates {
			s := r.score(c)
			if r.code == "length" {
				if best-s <= SameLengthTolerance {
					winners = append(winners, c)
				} else {
					losers = append(losers, c)
				}
			} else if s == best {
				winners = append(winners, c)
			} else {
				losers = append(losers, c)
			}
		}
		if len(winners) < len(candidates) {
			if decidedCode == "" && len(losers) > 0 {
				decidedCode = r.code
				decidedReason = r.reason(winners[0], losers[0])
			}
			candidates = winners
			if len(candidates) == 1 {
				id := candidates[0].ID
				return &id, decidedReason, decidedCode
			}
		}
	}
	return nil, "", "tie"
}

func defaultPerformanceFrom(tracks []Track, keepID int64) int64 {
	var keeper Track
	found := false
	for _, t := range tracks {
		if t.ID == keepID {
			keeper = t
			found = true
			break
		}
	}
	if !found {
		return keepID
	}
	bestID := keepID
	bestScore := timingScore(keeper)
	for _, t := range tracks {
		if t.ID == keepID || !tracksSameLength(keeper, t) {
			continue
		}
		if s := timingScore(t); s > bestScore {
			bestScore = s
			bestID = t.ID
		}
	}
	return bestID
}
