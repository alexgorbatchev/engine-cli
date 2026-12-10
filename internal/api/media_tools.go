package api

import (
	"context"
	"database/sql"
	"fmt"
	"path/filepath"

	"github.com/alexgorbatchev/engine-cli/internal/acquire"
	"github.com/alexgorbatchev/engine-cli/internal/db"
	"github.com/alexgorbatchev/engine-cli/internal/history"
)

type mediaParams struct {
	Target          string   `json:"target"`
	Identifier      string   `json:"identifier"`
	StagingID       string   `json:"staging_id"`
	Paths           []string `json:"paths"`
	Identifiers     []string `json:"identifiers"`
	StagingIDs      []string `json:"staging_ids"`
	MinBandwidthKHz float64  `json:"min_bandwidth_khz"`
	AutoInstall     bool     `json:"auto_install"`
}

func (p mediaParams) validate() error {
	if err := p.selection().validate(); err != nil {
		return err
	}
	return (acquire.TrackOptions{MinBandwidthKHz: p.MinBandwidthKHz}).Validate()
}

func (p mediaParams) selection() mediaSelection {
	return mediaSelection{
		identifier: p.Identifier, stagingID: p.StagingID, path: p.Target,
		identifiers: p.Identifiers, stagingIDs: p.StagingIDs, paths: p.Paths,
	}
}

type tagInspectParams struct {
	AutoInstall bool     `json:"auto_install"`
	Identifier  string   `json:"identifier"`
	StagingID   string   `json:"staging_id"`
	Path        string   `json:"path"`
	Identifiers []string `json:"identifiers"`
	StagingIDs  []string `json:"staging_ids"`
	Paths       []string `json:"paths"`
}

func (p tagInspectParams) validate() error {
	return p.selection().validate()
}

func (p tagInspectParams) selection() mediaSelection {
	return mediaSelection{p.Identifier, p.StagingID, p.Path, p.Identifiers, p.StagingIDs, p.Paths}
}

type tagFileLookupParams struct {
	AutoInstall bool     `json:"auto_install"`
	Refresh     bool     `json:"refresh"`
	NoCache     bool     `json:"no_cache"`
	Identifier  string   `json:"identifier"`
	StagingID   string   `json:"staging_id"`
	Path        string   `json:"path"`
	Identifiers []string `json:"identifiers"`
	StagingIDs  []string `json:"staging_ids"`
	Paths       []string `json:"paths"`
}

func (p tagFileLookupParams) validate() error {
	return p.selection().validate()
}
func (p tagFileLookupParams) selection() mediaSelection {
	return mediaSelection{p.Identifier, p.StagingID, p.Path, p.Identifiers, p.StagingIDs, p.Paths}
}

type tagParams struct {
	Identifier  string   `json:"identifier"`
	StagingID   string   `json:"staging_id"`
	Path        string   `json:"path"`
	Identifiers []string `json:"identifiers"`
	StagingIDs  []string `json:"staging_ids"`
	Paths       []string `json:"paths"`
	Lookup      string   `json:"lookup"`
	Artist      *string  `json:"artist"`
	Title       *string  `json:"title"`
	Album       *string  `json:"album"`
	Date        *string  `json:"date"`
	Genre       *string  `json:"genre"`
	Comment     *string  `json:"comment"`
	Artwork     string   `json:"artwork"`
	SourceURL   string   `json:"source_url"`
	Refresh     bool     `json:"refresh"`
	DryRun      bool     `json:"dry_run"`
	NoCache     bool     `json:"no_cache"`
	AutoInstall bool     `json:"auto_install"`
}

type artworkParams struct {
	AutoInstall bool     `json:"auto_install"`
	Identifier  string   `json:"identifier"`
	StagingID   string   `json:"staging_id"`
	Path        string   `json:"path"`
	Identifiers []string `json:"identifiers"`
	StagingIDs  []string `json:"staging_ids"`
	Paths       []string `json:"paths"`
	Artwork     string   `json:"artwork"`
}

func (p artworkParams) validate() error {
	return p.selection().validate()
}

func (p artworkParams) selection() mediaSelection {
	return mediaSelection{p.Identifier, p.StagingID, p.Path, p.Identifiers, p.StagingIDs, p.Paths}
}
func (p artworkParams) operationPaths() []string { return p.selection().rawPaths() }

func (p artworkParams) operationEffect() string {
	return p.selection().effect()
}

func (p tagParams) validate() error {
	switch p.Lookup {
	case "", acquire.LookupNone, acquire.LookupReplace:
	default:
		return fmt.Errorf("lookup must be none or replace")
	}
	if p.SourceURL != "" && p.Lookup != acquire.LookupReplace {
		return fmt.Errorf("source_url is recorded only with lookup replace")
	}
	return p.selection().validate()
}
func (p tagParams) selection() mediaSelection {
	return mediaSelection{p.Identifier, p.StagingID, p.Path, p.Identifiers, p.StagingIDs, p.Paths}
}
func (p tagParams) operationPaths() []string { return p.selection().rawPaths() }
func (p tagParams) operationPreview() bool   { return p.DryRun }
func (p tagParams) operationEffect() string  { return p.selection().effect() }
func (p tagParams) options() acquire.TagOptions {
	return acquire.TagOptions{Lookup: p.Lookup, Artist: p.Artist, Title: p.Title, Album: p.Album, Date: p.Date, Genre: p.Genre, Comment: p.Comment, Artwork: p.Artwork, SourceURL: p.SourceURL, Refresh: p.Refresh, DryRun: p.DryRun, NoCache: p.NoCache, AutoInstall: p.AutoInstall}
}

func (s *Server) mediaPath(ctx context.Context, p mediaParams) (string, error) {
	if p.Target != "" {
		return p.Target, nil
	}
	if p.StagingID != "" {
		return s.acquisitionService().ResolveStaged(ctx, p.StagingID)
	}
	return history.ReadSmartlistSafe(ctx, s.config.LibraryDir, func(ctx context.Context) (string, error) {
		value, err := s.database(ctx, func(d *sql.DB) (any, error) {
			t, err := db.FindTrack(ctx, d, p.Identifier)
			if err != nil {
				return nil, err
			}
			if t == nil {
				return nil, fmt.Errorf("track not found")
			}
			path := t.PathString()
			if !filepath.IsAbs(path) {
				path = filepath.Join(s.config.LibraryDir, path)
			}
			return path, nil
		})
		if err != nil {
			return "", err
		}
		return value.(string), nil
	})
}

type stagedRetryParams struct {
	ID          string `json:"id"`
	AutoInstall bool   `json:"auto_install"`
	SkipInstall bool   `json:"skip_install"`
}

func (s *Server) mediaOperations() []operation {
	client := s.toolClient()
	ops := []operation{
		defineEffect("staging.retry", "staging", []string{"id"}, func(ctx context.Context, p stagedRetryParams) (any, error) {
			if p.SkipInstall {
				noInstall := false
				return s.acquisitionService().Retry(ctx, p.ID, &noInstall)
			}
			if p.AutoInstall {
				return s.acquisitionService().Retry(ctx, p.ID, &p.AutoInstall)
			}
			return s.acquisitionService().Retry(ctx, p.ID, nil)
		}),
		define("track.verify", false, nil, func(ctx context.Context, p mediaParams) (any, error) {
			opts := acquire.VerifyOptions{MinBandwidthKHz: p.MinBandwidthKHz, AutoInstall: p.AutoInstall}
			selection := p.selection()
			verify := func(ctx context.Context, field, item string) (any, error) {
				path, err := s.mediaPath(ctx, mediaParams{
					Identifier: mapValue(field, "identifier", item),
					StagingID:  mapValue(field, "staging_id", item),
					Target:     mapValue(field, "path", item),
				})
				if err != nil {
					return nil, err
				}
				return client.Verify(ctx, path, opts)
			}
			if !selection.isBatch() {
				return verify(ctx, selection.field(), selection.items()[0])
			}
			return runMediaBatch(ctx, selection, "track.verify", true, verify)
		}),
		define("track.tags.inspect", false, nil, func(ctx context.Context, p tagInspectParams) (any, error) {
			return s.tagSelection(ctx, p.selection(), "inspect", acquire.TagOptions{AutoInstall: p.AutoInstall})
		}),
		define("track.tags.lookup", false, nil, func(ctx context.Context, p tagFileLookupParams) (any, error) {
			return s.lookupTagSelection(ctx, p.selection(), acquire.TagOptions{
				Lookup:      acquire.LookupReplace,
				DryRun:      true,
				Refresh:     p.Refresh,
				NoCache:     p.NoCache,
				AutoInstall: p.AutoInstall,
			})
		}),
	}
	ops = append(ops, defineEffect("track.tags.update", "collection", nil, func(ctx context.Context, p tagParams) (any, error) {
		return s.tagSelection(ctx, p.selection(), "update", p.options())
	}), defineEffect("track.artwork.embed", "collection", []string{"artwork"}, func(ctx context.Context, p artworkParams) (any, error) {
		return s.tagSelection(ctx, p.selection(), "artwork", acquire.TagOptions{Artwork: p.Artwork, AutoInstall: p.AutoInstall})
	}))
	return ops
}
