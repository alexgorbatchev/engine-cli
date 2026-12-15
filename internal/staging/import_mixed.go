package staging

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/alexgorbatchev/engine-cli/internal/db"
	"github.com/alexgorbatchev/engine-cli/internal/duplicate"
	"github.com/alexgorbatchev/engine-cli/internal/history"
	"github.com/alexgorbatchev/engine-cli/internal/progress"
	"github.com/alexgorbatchev/engine-cli/internal/regularfile"
	enginesync "github.com/alexgorbatchev/engine-cli/internal/sync"
	"github.com/alexgorbatchev/engine-cli/internal/track"
)

// ImportItemSpec describes one item in a mixed reviewed import batch.
type ImportItemSpec struct {
	ID          string              `json:"id"`
	IntakeID    int64               `json:"intake_id,omitempty"`
	Decision    string              `json:"decision,omitempty"` // "import" (default) or "leave"
	ToPlaylist  string              `json:"to_playlist,omitempty"`
	NewPlaylist string              `json:"new_playlist,omitempty"`
	Tags        *track.TagOverrides `json:"tags,omitempty"`
}

// MixedImportOptions holds a mixed batch of incoming and acquired staged items.
type MixedImportOptions struct {
	Items       []ImportItemSpec
	ToPlaylist  string
	NewPlaylist string
	Runner      enginesync.CommandRunner
}

// MixedImported pairs a staged (and optional intake) item with its created collection track.
type MixedImported struct {
	ID       string               `json:"id"`
	IntakeID int64                `json:"intake_id,omitempty"`
	TrackID  int64                `json:"track_id"`
	Analysis *track.AnalyzedTrack `json:"analysis,omitempty"`
}

// MixedImportResult reports both committed tracks and items intentionally left in Staging.
type MixedImportResult struct {
	HistoryID string          `json:"history_id,omitempty"`
	Imported  []MixedImported `json:"imported"`
	Left      []string        `json:"left"`
}

type mixedObservation struct {
	Spec            ImportItemSpec
	Item            Item
	EffectiveTo     string
	EffectiveNew    string
	ContentHash     string
	DestinationHash string
	Status          string // "ready", "left", "failed"
	ErrorCode       string
	Media           MediaInfo
}

// ReviewMixedImport reviews a mixed selection of incoming and acquired items,
// reporting per-item status, tags, destination, duplicate evidence, and one
// bound plan token. Failing rows stay in the review as status="failed" so
// callers can start them excluded without blocking valid rows.
func (s *Store) ReviewMixedImport(ctx context.Context, d *sql.DB, opts MixedImportOptions) (*ImportReview, error) {
	unlock, err := s.lock(ctx)
	if err != nil {
		return nil, err
	}
	defer unlock()
	review, _, err := s.reviewMixedImport(ctx, d, opts)
	return review, err
}

func (s *Store) reviewMixedImport(ctx context.Context, d *sql.DB, opts MixedImportOptions) (*ImportReview, []mixedObservation, error) {
	if d == nil {
		return nil, nil, fmt.Errorf("collection database is required")
	}
	if len(opts.Items) == 0 {
		return nil, nil, fmt.Errorf("select at least one staged item")
	}
	library, err := filepath.Abs(s.lib)
	if err != nil {
		return nil, nil, err
	}
	collection, err := history.DatabaseFingerprint(ctx, filepath.Join(library, "Database2", "m.db"))
	if err != nil {
		return nil, nil, err
	}
	root, err := os.OpenRoot(library)
	if err != nil {
		return nil, nil, err
	}
	defer root.Close()
	matcher, _ := duplicate.NewStagedMatcher(ctx, d, s.lib)

	defaultNew := strings.TrimSpace(opts.NewPlaylist)
	if opts.NewPlaylist != "" && (defaultNew == "" || opts.ToPlaylist != "") {
		return nil, nil, fmt.Errorf("choose either an existing playlist or a name for a new playlist")
	}

	resolvedPlaylists := map[string]*db.Playlist{}
	validatedNew := map[string]bool{}
	resolveDest := func(toPlaylist, newPlaylist string) (string, string, error) {
		effTo := toPlaylist
		effNew := strings.TrimSpace(newPlaylist)
		if effTo == "" && effNew == "" {
			effTo = opts.ToPlaylist
			effNew = defaultNew
		}
		if effTo != "" && effNew != "" {
			return "", "", fmt.Errorf("choose either an existing playlist or a name for a new playlist")
		}
		if effTo != "" {
			if _, ok := resolvedPlaylists[effTo]; !ok {
				pl, err := db.FindPlaylist(ctx, d, effTo)
				if err != nil {
					return "", "", err
				}
				if pl == nil {
					return "", "", fmt.Errorf("import playlist does not exist")
				}
				resolvedPlaylists[effTo] = pl
			}
		}
		if effNew != "" && !validatedNew[effNew] {
			var occupied bool
			if err := d.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM Playlist WHERE parentListId = 0 AND title = ?)", effNew).Scan(&occupied); err != nil {
				return "", "", err
			}
			if occupied {
				return "", "", &progress.Error{Code: "intake_playlist_exists", Cause: fmt.Errorf("a top-level playlist already has that name")}
			}
			validatedNew[effNew] = true
		}
		return effTo, effNew, nil
	}

	review := &ImportReview{
		Items:       make([]ImportReviewItem, 0, len(opts.Items)),
		ToPlaylist:  opts.ToPlaylist,
		NewPlaylist: defaultNew,
	}
	observations := make([]mixedObservation, 0, len(opts.Items))

	for _, spec := range opts.Items {
		decision := spec.Decision
		if decision == "" {
			decision = "import"
		}
		if decision != "import" && decision != "leave" {
			return nil, nil, fmt.Errorf("invalid import decision %q", decision)
		}
		item, err := s.inspect(ctx, spec.ID)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				entry := ImportReviewItem{
					ID:        spec.ID,
					IntakeID:  spec.IntakeID,
					Decision:  decision,
					Status:    "failed",
					ErrorCode: "staging_item_not_ready",
				}
				review.Items = append(review.Items, entry)
				review.Skipped++
				observations = append(observations, mixedObservation{
					Spec:      spec,
					Status:    "failed",
					ErrorCode: "staging_item_not_ready",
				})
				continue
			}
			return nil, nil, err
		}
		if item.Kind == "mix" {
			return nil, nil, fmt.Errorf("select individual tracks for mixed batch import")
		}
		effTo, effNew, err := resolveDest(spec.ToPlaylist, spec.NewPlaylist)
		if err != nil {
			return nil, nil, err
		}
		obs := mixedObservation{
			Spec:         spec,
			Item:         *item,
			EffectiveTo:  effTo,
			EffectiveNew: effNew,
		}
		entry := ImportReviewItem{
			ID:          item.ID,
			IntakeID:    spec.IntakeID,
			Title:       item.Title,
			Artist:      item.Artist,
			Album:       item.Album,
			Genre:       item.Genre,
			Year:        item.Year,
			Duration:    item.Duration,
			Format:      item.Format,
			Bitrate:     item.Bitrate,
			Decision:    decision,
			ToPlaylist:  effTo,
			NewPlaylist: effNew,
			Tags:        spec.Tags,
		}
		if item.Status == "ready" && item.AudioPath != "" {
			if fullPath, resolveErr := s.Resolve(ctx, item.ID); resolveErr == nil {
				media := ProbeMedia(ctx, fullPath, opts.Runner)
				obs.Media = media
				if item.Owner == OwnerIntake && media.Title != "" {
					entry.Title = media.Title
				}
				if entry.Artist == "" {
					entry.Artist = media.Artist
				}
				if entry.Album == "" {
					entry.Album = media.Album
				}
				if entry.Genre == "" {
					entry.Genre = media.Genre
				}
				if entry.Year == 0 {
					entry.Year = media.Year
				}
				if entry.Duration == 0 {
					entry.Duration = media.Duration
				}
				if entry.Format == "" {
					entry.Format = media.Format
				}
				if entry.Bitrate == 0 {
					entry.Bitrate = media.Bitrate
				}
				if matcher != nil {
					entry.Matches = matcher.Match(ctx, fullPath, item.ContentHash, media.FileSize, entry.Artist, entry.Title, entry.Duration)
				}
			}
		}

		if decision == "leave" {
			entry.Status = "left"
			obs.Status = "left"
			review.Skipped++
		} else if item.Status != "ready" {
			entry.Status = "failed"
			entry.ErrorCode = item.ErrorCode
			if entry.ErrorCode == "" {
				entry.ErrorCode = "staging_item_not_ready"
			}
			obs.Status = "failed"
			obs.ErrorCode = entry.ErrorCode
			review.Skipped++
		} else {
			file, openErr := s.Open(ctx, item.ID, false)
			if openErr != nil {
				entry.Status = "failed"
				entry.ErrorCode = "intake_staged_changed"
				obs.Status = "failed"
				obs.ErrorCode = entry.ErrorCode
				review.Skipped++
			} else {
				hash, hashErr := hashLocalFile(ctx, file)
				if hashErr != nil {
					return nil, nil, hashErr
				}
				obs.ContentHash = hash
				entry.ContentHash = hash
				if item.ContentHash != "" && item.ContentHash != hash {
					entry.Status = "failed"
					entry.ErrorCode = "intake_staged_changed"
					obs.Status = "failed"
					obs.ErrorCode = entry.ErrorCode
					review.Skipped++
				} else {
					fullPath, resolveErr := s.Resolve(ctx, item.ID)
					if resolveErr != nil {
						entry.Status = "failed"
						entry.ErrorCode = "intake_staged_changed"
						obs.Status = "failed"
						obs.ErrorCode = entry.ErrorCode
						review.Skipped++
					} else if audioErr := track.RequireAudio(ctx, fullPath, opts.Runner); audioErr != nil {
						entry.Status = "failed"
						entry.ErrorCode = progress.ErrorCode(audioErr)
						obs.Status = "failed"
						obs.ErrorCode = entry.ErrorCode
						review.Skipped++
					} else {
						entry.Destination = importDestination(*item)
						destFile, destErr := regularfile.OpenRoot(root, filepath.FromSlash(entry.Destination))
						if destErr == nil {
							obs.DestinationHash, destErr = hashLocalFile(ctx, destFile)
						}
						if destErr != nil && !errors.Is(destErr, os.ErrNotExist) {
							return nil, nil, destErr
						}
						if item.Owner == OwnerIntake && obs.DestinationHash != "" {
							entry.Status = "failed"
							entry.ErrorCode = "intake_destination_exists"
							obs.Status = "failed"
							obs.ErrorCode = entry.ErrorCode
							review.Skipped++
						} else {
							entry.Status = "ready"
							obs.Status = "ready"
							review.Ready++
						}
					}
				}
			}
		}

		review.Items = append(review.Items, entry)
		observations = append(observations, obs)
	}

	tokenPayload, err := json.Marshal(struct {
		Library      string
		Collection   string
		ToPlaylist   string
		NewPlaylist  string
		Playlists    map[string]*db.Playlist
		Observations []mixedObservation
	}{library, collection, opts.ToPlaylist, defaultNew, resolvedPlaylists, observations})
	if err != nil {
		return nil, nil, err
	}
	sum := sha256.Sum256(tokenPayload)
	review.PlanToken = hex.EncodeToString(sum[:])
	review.UndoCoverage = review.undoCoverage()
	return review, observations, nil
}

// ApplyMixedImport applies a reviewed mixed batch of incoming and acquired items
// as one atomic database transaction and one History entry. If any track fails,
// every DB change and installed file is rolled back.
func (s *Store) ApplyMixedImport(
	ctx context.Context,
	d *sql.DB,
	opts MixedImportOptions,
	token string,
	beginIntake func(context.Context, []int64) error,
	abortIntake func(context.Context) error,
) (res *MixedImportResult, err error) {
	unlock, err := s.lock(ctx)
	if err != nil {
		return nil, err
	}
	defer unlock()
	review, observations, err := s.reviewMixedImport(ctx, d, opts)
	if err != nil {
		return nil, err
	}
	if token == "" || token != review.PlanToken {
		return nil, staleImport()
	}

	readyObs := make([]mixedObservation, 0, len(observations))
	leftIDs := make([]string, 0)
	intakeIDs := make([]int64, 0)
	for _, obs := range observations {
		switch obs.Status {
		case "ready":
			readyObs = append(readyObs, obs)
			if obs.Item.Owner == OwnerIntake && obs.Spec.IntakeID > 0 {
				intakeIDs = append(intakeIDs, obs.Spec.IntakeID)
			}
		case "left":
			leftIDs = append(leftIDs, obs.Item.ID)
		case "failed":
			return nil, &progress.Error{Code: obs.ErrorCode, Cause: fmt.Errorf("staged item %s cannot be imported (%s)", obs.Item.ID, obs.ErrorCode)}
		}
	}
	if len(readyObs) == 0 {
		return &MixedImportResult{Imported: []MixedImported{}, Left: leftIDs}, nil
	}

	root, err := os.OpenRoot(s.lib)
	if err != nil {
		return nil, err
	}
	defer root.Close()

	tx, err := d.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()

	// Resolve or create all referenced playlists inside the single transaction.
	playlistsByRef := map[string]*db.Playlist{}
	createdByName := map[string]*db.Playlist{}
	for _, obs := range readyObs {
		if obs.EffectiveTo != "" {
			if _, ok := playlistsByRef[obs.EffectiveTo]; !ok {
				pl, findErr := db.FindPlaylist(ctx, d, obs.EffectiveTo)
				if findErr != nil {
					return nil, findErr
				}
				if pl == nil {
					return nil, staleImport()
				}
				playlistsByRef[obs.EffectiveTo] = pl
			}
		} else if obs.EffectiveNew != "" {
			if _, ok := createdByName[obs.EffectiveNew]; !ok {
				id, createErr := db.CreatePlaylist(ctx, tx, obs.EffectiveNew, 0, false)
				if createErr != nil {
					return nil, createErr
				}
				createdByName[obs.EffectiveNew] = &db.Playlist{ID: id, Title: obs.EffectiveNew}
			}
		}
	}

	if len(intakeIDs) > 0 && beginIntake != nil {
		if err := beginIntake(ctx, intakeIDs); err != nil {
			return nil, err
		}
	}

	var installedPaths []string
	commitAttempted := false
	defer func() {
		if err == nil || commitAttempted {
			return
		}
		finish, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
		defer cancel()
		var cleanup error
		if rollbackErr := tx.Rollback(); !errors.Is(rollbackErr, sql.ErrTxDone) {
			cleanup = rollbackErr
		}
		for _, p := range installedPaths {
			if removeErr := root.Remove(p); !errors.Is(removeErr, fs.ErrNotExist) {
				cleanup = errors.Join(cleanup, removeErr)
			}
		}
		if cleanup == nil && len(intakeIDs) > 0 && abortIntake != nil {
			cleanup = abortIntake(finish)
		}
		if cleanup != nil {
			err = errors.Join(err, cleanup, history.RequireRecovery(ctx))
		}
	}()

	imported := make([]MixedImported, 0, len(readyObs))
	acquiredToRemove := make([]Item, 0)
	for i, obs := range readyObs {
		var reviewed *importObservation
		if obs.Item.Owner == OwnerIntake {
			reviewed = &importObservation{Item: obs.Item, ContentHash: obs.ContentHash, DestinationHash: obs.DestinationHash}
		}
		destPath, installErr := s.installTrack(ctx, obs.Item, opts.Runner, reviewed)
		if destPath != "" {
			installedPaths = append(installedPaths, filepath.FromSlash(importDestination(obs.Item)))
		}
		if installErr != nil {
			return nil, installErr
		}
		var target *db.Playlist
		if obs.EffectiveTo != "" {
			target = playlistsByRef[obs.EffectiveTo]
		} else if obs.EffectiveNew != "" {
			target = createdByName[obs.EffectiveNew]
		}
		trackRes, addErr := track.AddInstalledTrackWithTags(ctx, tx, s.lib, destPath, target, obs.Spec.Tags, opts.Runner)
		if addErr != nil {
			return nil, addErr
		}
		imported = append(imported, MixedImported{
			ID:       obs.Item.ID,
			IntakeID: obs.Spec.IntakeID,
			TrackID:  trackRes.Track.ID,
		})
		if obs.Item.Owner != OwnerIntake {
			acquiredToRemove = append(acquiredToRemove, obs.Item)
		}
		progress.Item(ctx, "intake.import", i+1, len(readyObs))
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	commitAttempted = true
	if err := tx.Commit(); err != nil {
		return nil, errors.Join(err, history.RequireRecovery(ctx))
	}

	// Clean up acquired (non-intake) staged directories under History preservation so Undo restores them.
	for _, acq := range acquiredToRemove {
		_ = s.remove(ctx, acq)
	}

	return &MixedImportResult{Imported: imported, Left: leftIDs}, nil
}
