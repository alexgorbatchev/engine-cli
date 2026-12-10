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
	if code := ClassifyVerifyFailure(message); code != "" {
		return code
	}
	return "tool_failed"
}

// ClassifyVerifyFailure maps known upstream verification input/network failure
// diagnostics to stable per-file error codes (`FAIL-8`, `#2136`).
func ClassifyVerifyFailure(message string) string {
	lower := strings.ToLower(message)
	switch {
	case containsAny(lower,
		"failed to resolve",
		"no such host",
		"could not resolve",
		"name or service not known",
		"temporary failure in name resolution",
		"connection refused",
		"network is unreachable",
		"host is unreachable",
		"dial tcp",
		"unable to download",
		"failed to download",
		"could not reach",
		"unreachable",
		"timed out",
		"http error 4",
		"http error 5",
		"status code 404",
		"status code 502",
		"status code 503",
	):
		return "source_unreachable"
	case containsAny(lower, "is a directory", "is a folder"):
		return "path_is_directory"
	case containsAny(lower, "permission denied", "access is denied"):
		return "permission_denied"
	case containsAny(lower,
		"no such file or directory",
		"audio file not found",
		"file not found",
		"does not exist",
		"cannot find the file",
	):
		return "file_not_found"
	case containsAny(lower,
		"unsupported audio format",
		"unsupported format",
		"invalid data found when processing input",
		"could not find codec",
		"no audio stream",
		"not a valid audio",
	):
		return "unsupported_audio_format"
	default:
		return ""
	}
}

func containsAny(text string, needles ...string) bool {
	for _, needle := range needles {
		if strings.Contains(text, needle) {
			return true
		}
	}
	return false
}

func toolFailureCode(message string) string {
	if message == "" {
		return ""
	}
	return "tool_failed"
}
