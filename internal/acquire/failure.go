package acquire

import "strings"

// Upstream tools own their diagnostic text. Engine supplies its stable code at
// the decoding boundary, including partial failures in otherwise successful work.
func setFailureCodes(result any) {
	switch r := result.(type) {
	case *TrackResult:
		r.ErrorCode = trackFailureCode(r.Error)
	case *MixResult:
		r.ErrorCode = toolFailureCode(r.Error)
		if strings.Contains(r.Error, "could not extract any tracks from the tracklist page") ||
			strings.Contains(r.Error, "no comments found that look like a tracklist") ||
			strings.Contains(r.Error, "AI could not identify a valid tracklist") {
			r.ErrorCode = "mix_tracklist_unavailable"
		}
		for i := range r.Tracks {
			r.Tracks[i].ErrorCode = trackFailureCode(r.Tracks[i].Error)
		}
	case *TagResult:
		r.ErrorCode = toolFailureCode(r.Error)
		for i := range r.Results {
			r.Results[i].ErrorCode = toolFailureCode(r.Results[i].Error)
		}
	case *Dependencies:
		r.ErrorCode = toolFailureCode(r.Error)
		for i := range r.Dependencies {
			r.Dependencies[i].ErrorCode = toolFailureCode(r.Dependencies[i].Error)
		}
	case *Upgrade:
		r.ErrorCode = toolFailureCode(r.Error)
	}
}

func trackFailureCode(message string) string {
	if message == "" {
		return ""
	}
	lower := strings.ToLower(message)
	if strings.Contains(lower, "fingerprint") &&
		(strings.Contains(lower, "mismatch") ||
			strings.Contains(lower, "reject") ||
			strings.Contains(lower, "failed") ||
			strings.Contains(lower, "no candidate") ||
			strings.Contains(lower, "did not match") ||
			strings.Contains(lower, "not confirm")) {
		return "fetch_fingerprint_rejected"
	}
	return "tool_failed"
}

func toolFailureCode(message string) string {
	if message == "" {
		return ""
	}
	return "tool_failed"
}
