package track

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/alexgorbatchev/engine-cli/internal/db"
	"github.com/alexgorbatchev/engine-cli/internal/history"
	"github.com/alexgorbatchev/engine-cli/internal/progress"
	"github.com/alexgorbatchev/engine-cli/internal/sync"
)

// AddTrackResult contains the result of importing an audio file into the collection.
type AddTrackResult struct {
	Track    *db.Track    `json:"track"`
	Playlist *db.Playlist `json:"playlist,omitempty"`
	Moved    bool         `json:"moved"`
}

func defaultRunner(ctx context.Context, name string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	if err != nil {
		if stderr.Len() > 0 {
			return nil, fmt.Errorf("%w: %s", err, strings.TrimSpace(stderr.String()))
		}
		return nil, err
	}
	return stdout.Bytes(), nil
}

// RequireAudio requires a native audio stream and a decoded frame before a
// collection import. Inspect the first second relative to the input's initial
// timestamp, so delayed-start streams remain eligible without decoding a track
// in its entirety.
func RequireAudio(ctx context.Context, filePath string, runnerOpt ...sync.CommandRunner) error {
	runner := defaultRunner
	if len(runnerOpt) > 0 && runnerOpt[0] != nil {
		runner = runnerOpt[0]
	}
	out, err := runner(ctx, "ffprobe", "-v", "error", "-select_streams", "a", "-read_intervals", "%+1", "-show_frames", "-show_entries", "stream=codec_type:frame=media_type", "-of", "json", filePath)
	if contextErr := ctx.Err(); contextErr != nil {
		return contextErr
	}
	if errors.Is(err, exec.ErrNotFound) {
		return fmt.Errorf("checking audio requires ffprobe: %w", err)
	}
	var probe struct {
		Streams []struct {
			CodecType string `json:"codec_type"`
		} `json:"streams"`
		Frames []struct {
			MediaType string `json:"media_type"`
		} `json:"frames"`
	}
	if err == nil {
		err = json.Unmarshal(out, &probe)
		if err == nil {
			for _, stream := range probe.Streams {
				if stream.CodecType != "audio" {
					continue
				}
				for _, frame := range probe.Frames {
					if frame.MediaType == "audio" {
						return nil
					}
				}
			}
		}
	}
	return &progress.Error{Code: "track_not_audio", Cause: errors.Join(fmt.Errorf("%q has no readable audio", filepath.Base(filePath)), err)}
}

// AddTrack imports an audio file into the Engine DJ collection.
func AddTrack(
	ctx context.Context,
	database *sql.DB,
	libDir string,
	filePath string,
	toPlaylist string,
	moveFile bool,
	runnerOpt ...sync.CommandRunner,
) (*AddTrackResult, error) {
	if database == nil {
		return nil, fmt.Errorf("database cannot be nil")
	}
	if filePath == "" {
		return nil, fmt.Errorf("file path cannot be empty")
	}
	var targetPlaylist *db.Playlist
	if strings.TrimSpace(toPlaylist) != "" {
		var err error
		targetPlaylist, err = db.FindPlaylist(ctx, database, toPlaylist)
		if err != nil {
			return nil, err
		}
		if targetPlaylist == nil {
			return nil, &progress.Error{Code: "playlist_not_found", Cause: fmt.Errorf("playlist ID %s not found", toPlaylist)}
		}
	}

	return addTrack(ctx, database, libDir, filePath, targetPlaylist, moveFile, nil, runnerOpt...)
}

// TagOverrides supplies optional pre-import metadata overrides applied to the
// newly inserted collection track row without modifying the staged source file.
type TagOverrides struct {
	Title  *string `json:"title,omitempty"`
	Artist *string `json:"artist,omitempty"`
	Album  *string `json:"album,omitempty"`
	Genre  *string `json:"genre,omitempty"`
	Year   *int    `json:"year,omitempty"`
}

// AddInstalledTrack records a file already installed in the library in the caller's transaction.
func AddInstalledTrack(ctx context.Context, tx *sql.Tx, libDir, filePath string, targetPlaylist *db.Playlist, runner sync.CommandRunner) (*AddTrackResult, error) {
	return addTrack(ctx, tx, libDir, filePath, targetPlaylist, false, nil, runner)
}

// AddInstalledTrackWithTags records an installed file in the caller's transaction,
// applying optional metadata overrides to the created Track row.
func AddInstalledTrackWithTags(ctx context.Context, tx *sql.Tx, libDir, filePath string, targetPlaylist *db.Playlist, tags *TagOverrides, runner sync.CommandRunner) (*AddTrackResult, error) {
	return addTrack(ctx, tx, libDir, filePath, targetPlaylist, false, tags, runner)
}

func addTrack(
	ctx context.Context,
	database db.Executor,
	libDir, filePath string,
	targetPlaylist *db.Playlist,
	moveFile bool,
	tags *TagOverrides,
	runnerOpt ...sync.CommandRunner,
) (*AddTrackResult, error) {
	runner := defaultRunner
	if len(runnerOpt) > 0 && runnerOpt[0] != nil {
		runner = runnerOpt[0]
	}

	info, err := os.Stat(filePath)
	if err != nil {
		return nil, fmt.Errorf("accessing file %q: %w", filePath, err)
	}
	if info.IsDir() {
		return nil, fmt.Errorf("%q is a directory, expected an audio file", filePath)
	}
	if err := RequireAudio(ctx, filePath, runner); err != nil {
		return nil, err
	}

	// A relative argument is relative to the caller, while a relative stored path is relative to the library.
	actualPath, err := filepath.Abs(filePath)
	if err != nil {
		return nil, fmt.Errorf("resolving %q: %w", filePath, err)
	}
	if moveFile {
		targetDir := filepath.Join(libDir, "Music")
		if err := os.MkdirAll(targetDir, 0o755); err != nil {
			return nil, fmt.Errorf("creating Music folder in library: %w", err)
		}
		dest := filepath.Join(targetDir, filepath.Base(filePath))
		// The same file under another spelling is already in place; renaming onto it could destroy it.
		if existing, err := os.Stat(dest); err == nil && os.SameFile(info, existing) {
			actualPath = dest
		} else {
			if err := history.MoveFile(ctx, filePath, dest); err != nil {
				return nil, fmt.Errorf("moving file to %q: %w", dest, err)
			}
			actualPath = dest
		}
	}

	// Calculate stored path relative to libDir if within libDir
	storedPath := actualPath
	if rel, ok := libraryRelative(libDir, actualPath); ok {
		storedPath = rel
	}
	filename := filepath.Base(actualPath)
	ext := strings.TrimPrefix(strings.ToLower(filepath.Ext(actualPath)), ".")

	// Probe audio metadata using ffprobe
	probeOut, errProbe := runner(ctx, "ffprobe",
		"-v", "error",
		"-show_entries", "format=duration,bit_rate:format_tags=title,artist,album,genre,date,year,bpm,TBPM",
		"-of", "json",
		actualPath,
	)

	t := &db.Track{
		Path:        sql.NullString{String: storedPath, Valid: true},
		Filename:    sql.NullString{String: filename, Valid: true},
		FileType:    sql.NullString{String: ext, Valid: ext != ""},
		FileBytes:   sql.NullInt64{Int64: info.Size(), Valid: true},
		IsAvailable: sql.NullBool{Bool: true, Valid: true},
		IsAnalyzed:  sql.NullBool{Bool: false, Valid: true},
	}

	if errProbe == nil && len(probeOut) > 0 {
		var pData struct {
			Format struct {
				Duration string `json:"duration"`
				BitRate  string `json:"bit_rate"`
				Tags     struct {
					Title  string `json:"title"`
					Artist string `json:"artist"`
					Album  string `json:"album"`
					Genre  string `json:"genre"`
					Date   string `json:"date"`
					Year   string `json:"year"`
					BPM    string `json:"bpm"`
					TBPM   string `json:"TBPM"`
				} `json:"tags"`
			} `json:"format"`
		}
		if json.Unmarshal(probeOut, &pData) == nil {
			if pData.Format.Tags.Title != "" {
				t.Title = sql.NullString{String: pData.Format.Tags.Title, Valid: true}
			} else {
				t.Title = sql.NullString{String: strings.TrimSuffix(filename, filepath.Ext(filename)), Valid: true}
			}
			if pData.Format.Tags.Artist != "" {
				t.Artist = sql.NullString{String: pData.Format.Tags.Artist, Valid: true}
			}
			if pData.Format.Tags.Album != "" {
				t.Album = sql.NullString{String: pData.Format.Tags.Album, Valid: true}
			}
			if pData.Format.Tags.Genre != "" {
				t.Genre = sql.NullString{String: pData.Format.Tags.Genre, Valid: true}
			}

			dateStr := pData.Format.Tags.Date
			if dateStr == "" {
				dateStr = pData.Format.Tags.Year
			}
			if len(dateStr) >= 4 {
				if y, errY := strconv.Atoi(dateStr[:4]); errY == nil && y > 0 {
					t.Year = sql.NullInt64{Int64: int64(y), Valid: true}
				}
			}

			bpmStr := pData.Format.Tags.BPM
			if bpmStr == "" {
				bpmStr = pData.Format.Tags.TBPM
			}
			if bpmStr != "" {
				if bpmVal, errB := strconv.ParseFloat(bpmStr, 64); errB == nil && bpmVal > 0 {
					t.BPM = sql.NullInt64{Int64: int64(bpmVal), Valid: true}
					t.BPMAnalyzed = sql.NullFloat64{Float64: bpmVal, Valid: true}
				}
			}

			if pData.Format.Duration != "" {
				if durSecs, errD := strconv.ParseFloat(pData.Format.Duration, 64); errD == nil && durSecs > 0 {
					t.Length = sql.NullInt64{Int64: int64(durSecs), Valid: true}
				}
			}

			if pData.Format.BitRate != "" {
				if br, errBr := strconv.ParseInt(pData.Format.BitRate, 10, 64); errBr == nil && br > 0 {
					t.Bitrate = sql.NullInt64{Int64: br / 1000, Valid: true}
				}
			}
		}
	} else {
		t.Title = sql.NullString{String: strings.TrimSuffix(filename, filepath.Ext(filename)), Valid: true}
	}

	if tags != nil {
		if tags.Title != nil {
			t.Title = sql.NullString{String: *tags.Title, Valid: *tags.Title != ""}
		}
		if tags.Artist != nil {
			t.Artist = sql.NullString{String: *tags.Artist, Valid: *tags.Artist != ""}
		}
		if tags.Album != nil {
			t.Album = sql.NullString{String: *tags.Album, Valid: *tags.Album != ""}
		}
		if tags.Genre != nil {
			t.Genre = sql.NullString{String: *tags.Genre, Valid: *tags.Genre != ""}
		}
		if tags.Year != nil {
			t.Year = sql.NullInt64{Int64: int64(*tags.Year), Valid: *tags.Year > 0}
		}
	}

	// Check if track already exists in database
	existing, err := db.ReadTrackByPath(ctx, database, storedPath)
	if err != nil {
		return nil, fmt.Errorf("checking existing track: %w", err)
	}

	if existing != nil {
		t.ID = existing.ID
		if err := db.UpdateTrackMetadata(ctx, database, t); err != nil {
			return nil, fmt.Errorf("updating track: %w", err)
		}
	} else {
		id, err := db.InsertTrack(ctx, database, t)
		if err != nil {
			return nil, fmt.Errorf("inserting track: %w", err)
		}
		t.ID = id
	}

	result := &AddTrackResult{
		Track: t,
		Moved: moveFile,
	}

	// Link to playlist if specified
	if targetPlaylist != nil {
		if _, err := db.AddTrackToPlaylist(ctx, database, targetPlaylist.ID, t.ID); err != nil {
			return nil, fmt.Errorf("adding track to playlist: %w", err)
		}
		result.Playlist = targetPlaylist
	}

	return result, nil
}

// MoveTrackFile moves an audio file on disk and updates its path in the database.
func MoveTrackFile(ctx context.Context, database *sql.DB, libDir string, identifier string, destPath string) (*db.Track, error) {
	if database == nil {
		return nil, fmt.Errorf("database cannot be nil")
	}
	if destPath == "" {
		return nil, fmt.Errorf("destination path cannot be empty")
	}

	t, err := db.FindTrack(ctx, database, identifier)
	if err != nil {
		return nil, fmt.Errorf("finding track %q: %w", identifier, err)
	}
	if t == nil {
		return nil, fmt.Errorf("track %q not found in collection", identifier)
	}

	sourcePath := t.PathString()
	if !filepath.IsAbs(sourcePath) {
		sourcePath = filepath.Join(libDir, sourcePath)
	}

	targetPath := moveTarget(libDir, sourcePath, destPath)

	if err := os.MkdirAll(filepath.Dir(targetPath), 0o755); err != nil {
		return nil, fmt.Errorf("creating destination folder: %w", err)
	}

	if filepath.Clean(sourcePath) != filepath.Clean(targetPath) {
		if err := history.MoveFile(ctx, sourcePath, targetPath); err != nil {
			return nil, fmt.Errorf("moving audio file: %w", err)
		}
	}

	storedPath := targetPath
	if rel, ok := libraryRelative(libDir, targetPath); ok {
		storedPath = rel
	}

	t.Path = sql.NullString{String: storedPath, Valid: true}
	t.Filename = sql.NullString{String: filepath.Base(targetPath), Valid: true}

	if info, err := os.Stat(targetPath); err == nil {
		t.FileBytes = sql.NullInt64{Int64: info.Size(), Valid: true}
	}

	if err := db.UpdateTrackMetadata(ctx, database, t); err != nil {
		return nil, fmt.Errorf("updating database path: %w", err)
	}

	return t, nil
}

// RelocateTracks batch replaces directory prefixes for tracks in the database.
func RelocateTracks(ctx context.Context, database *sql.DB, oldPrefix string, newPrefix string) (int, error) {
	return db.RelocateTracks(ctx, database, oldPrefix, newPrefix)
}
