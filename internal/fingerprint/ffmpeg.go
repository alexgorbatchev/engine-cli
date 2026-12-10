package fingerprint

import (
	"context"
	"fmt"
	"os/exec"
	"regexp"
	"strings"

	"github.com/alexgorbatchev/engine-cli/internal/progress"
	"github.com/alexgorbatchev/godeps/v2"
)

// MinFFmpegVersion is the oldest FFmpeg release accepted for decoding audio
// into Chromaprint fingerprints.
const MinFFmpegVersion = "4.0"

var ffmpegVersionPattern = regexp.MustCompile(`\b(?:n)?(\d+\.\d+(?:\.\d+)?)\b`)

// FFmpegStatus reports Engine's direct FFmpeg readiness observation.
type FFmpegStatus struct {
	Installed       bool
	DetectedVersion string
	MinimumVersion  string
	Satisfied       bool
	ErrorCode       string
	Err             error
}

// ProbeFFmpeg checks whether ffmpeg is on PATH and meets MinFFmpegVersion.
func ProbeFFmpeg(ctx context.Context) FFmpegStatus {
	status := FFmpegStatus{MinimumVersion: MinFFmpegVersion}
	path, err := exec.LookPath("ffmpeg")
	if err != nil {
		status.ErrorCode = "tool_unavailable"
		status.Err = fmt.Errorf("ffmpeg is unavailable; install FFmpeg %s or newer", MinFFmpegVersion)
		return status
	}
	out, err := exec.CommandContext(ctx, path, "-version").CombinedOutput()
	if err != nil {
		if ctx.Err() != nil {
			status.Err = ctx.Err()
			return status
		}
		status.ErrorCode = "tool_unavailable"
		status.Err = fmt.Errorf("ffmpeg could not run: %w", err)
		return status
	}
	status.Installed = true
	detected := parseFFmpegVersion(string(out))
	status.DetectedVersion = detected
	if detected == "" {
		status.ErrorCode = "tool_outdated"
		status.Err = fmt.Errorf("ffmpeg reports an unrecognized version; requires %s or newer", MinFFmpegVersion)
		return status
	}
	if err := godeps.CompareVersions(detected, MinFFmpegVersion); err != nil {
		status.ErrorCode = "tool_outdated"
		status.Err = fmt.Errorf("ffmpeg reports version %s but requires %s or newer", detected, MinFFmpegVersion)
		return status
	}
	status.Satisfied = true
	return status
}

// CheckFFmpeg verifies that FFmpeg is installed and satisfies MinFFmpegVersion,
// returning a structured tool_unavailable or tool_outdated error otherwise.
func CheckFFmpeg(ctx context.Context) error {
	status := ProbeFFmpeg(ctx)
	if status.Satisfied {
		return nil
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	code := status.ErrorCode
	if code == "" {
		code = "tool_unavailable"
	}
	cause := status.Err
	if cause == nil {
		cause = fmt.Errorf("ffmpeg is unavailable; install FFmpeg %s or newer", MinFFmpegVersion)
	}
	return &progress.Error{Code: code, Cause: cause}
}

func parseFFmpegVersion(output string) string {
	firstLine, _, _ := strings.Cut(strings.TrimSpace(output), "\n")
	lower := strings.ToLower(firstLine)
	if idx := strings.Index(lower, "version"); idx >= 0 {
		firstLine = firstLine[idx+len("version"):]
	}
	match := ffmpegVersionPattern.FindStringSubmatch(firstLine)
	if len(match) < 2 {
		return ""
	}
	return match[1]
}
