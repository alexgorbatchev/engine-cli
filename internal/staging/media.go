package staging

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"

	enginesync "github.com/alexgorbatchev/engine-cli/internal/sync"
)

// MediaInfo holds embedded tags and audio stream facts probed from a staged file.
type MediaInfo struct {
	Title      string
	Artist     string
	Album      string
	Genre      string
	Year       int
	Duration   float64
	Format     string
	Bitrate    int64
	FileSize   int64
	HasArtwork bool
}

func defaultMediaRunner(ctx context.Context, name string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	var stdout bytes.Buffer
	cmd.Stdout = &stdout
	if err := cmd.Run(); err != nil {
		return nil, err
	}
	return stdout.Bytes(), nil
}

// ProbeMedia reads file size, format, bitrate, duration, artwork presence, and
// embedded tags from a regular audio file. Probing errors degrade gracefully to
// stat + file extension so non-audio or offline files still return safe facts.
func ProbeMedia(ctx context.Context, path string, runner enginesync.CommandRunner) MediaInfo {
	info := MediaInfo{
		Format: strings.TrimPrefix(strings.ToLower(filepath.Ext(path)), "."),
	}
	if stat, err := os.Stat(path); err == nil && stat.Mode().IsRegular() {
		info.FileSize = stat.Size()
	}
	if runner == nil {
		runner = defaultMediaRunner
	}
	out, err := runner(ctx, "ffprobe", "-v", "error", "-show_format", "-show_streams", "-of", "json", path)
	if err != nil || len(out) == 0 {
		return info
	}
	var probe struct {
		Format struct {
			Duration   string            `json:"duration"`
			BitRate    string            `json:"bit_rate"`
			FormatName string            `json:"format_name"`
			Tags       map[string]string `json:"tags"`
		} `json:"format"`
		Streams []struct {
			CodecType   string            `json:"codec_type"`
			CodecName   string            `json:"codec_name"`
			BitRate     string            `json:"bit_rate"`
			Tags        map[string]string `json:"tags"`
			Disposition struct {
				AttachedPic int `json:"attached_pic"`
			} `json:"disposition"`
		} `json:"streams"`
	}
	if json.Unmarshal(out, &probe) != nil {
		return info
	}
	tags := map[string]string{}
	for _, s := range probe.Streams {
		if s.CodecType == "audio" {
			for k, v := range s.Tags {
				if v != "" {
					tags[strings.ToLower(k)] = v
				}
			}
			if info.Format == "" && s.CodecName != "" {
				info.Format = strings.ToLower(s.CodecName)
			}
		}
		if s.CodecType == "video" && s.Disposition.AttachedPic == 1 {
			info.HasArtwork = true
		}
	}
	for k, v := range probe.Format.Tags {
		if v != "" {
			tags[strings.ToLower(k)] = v
		}
	}
	info.Title = strings.TrimSpace(tags["title"])
	info.Artist = strings.TrimSpace(tags["artist"])
	info.Album = strings.TrimSpace(tags["album"])
	info.Genre = strings.TrimSpace(tags["genre"])
	dateStr := tags["date"]
	if dateStr == "" {
		dateStr = tags["year"]
	}
	if len(dateStr) >= 4 {
		if y, err := strconv.Atoi(dateStr[:4]); err == nil && y > 0 {
			info.Year = y
		}
	}
	if probe.Format.Duration != "" {
		if dur, err := strconv.ParseFloat(probe.Format.Duration, 64); err == nil && dur > 0 {
			info.Duration = dur
		}
	}
	bitRateStr := probe.Format.BitRate
	for _, s := range probe.Streams {
		if s.CodecType == "audio" && s.BitRate != "" {
			bitRateStr = s.BitRate
			break
		}
	}
	if bitRateStr != "" {
		if br, err := strconv.ParseInt(bitRateStr, 10, 64); err == nil && br > 0 {
			info.Bitrate = br / 1000
		}
	}
	return info
}

// ApplyMedia fills missing metadata and audio facts on a staged item.
func (item *Item) ApplyMedia(info MediaInfo, preferTagTitle bool) {
	if preferTagTitle && info.Title != "" {
		item.Title = info.Title
	}
	if item.Artist == "" && info.Artist != "" {
		item.Artist = info.Artist
	}
	if item.Album == "" && info.Album != "" {
		item.Album = info.Album
	}
	if item.Genre == "" && info.Genre != "" {
		item.Genre = info.Genre
	}
	if item.Year == 0 && info.Year > 0 {
		item.Year = info.Year
	}
	if item.Duration == 0 && info.Duration > 0 {
		item.Duration = info.Duration
	}
	if item.Format == "" && info.Format != "" {
		item.Format = info.Format
	}
	if item.Bitrate == 0 && info.Bitrate > 0 {
		item.Bitrate = info.Bitrate
	}
	if item.FileSize == 0 && info.FileSize > 0 {
		item.FileSize = info.FileSize
	}
	if info.HasArtwork {
		item.HasArtwork = true
	}
}
