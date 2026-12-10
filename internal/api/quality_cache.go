package api

import (
	"context"
	"strings"
	"time"

	"github.com/alexgorbatchev/engine-cli/internal/acquire"
	"github.com/alexgorbatchev/engine-cli/internal/details"
	"github.com/alexgorbatchev/engine-cli/internal/progress"
	"github.com/alexgorbatchev/engine-cli/internal/qualitycache"
	"github.com/alexgorbatchev/engine-cli/internal/track"
)

func isRemoteURL(target string) bool {
	lower := strings.ToLower(strings.TrimSpace(target))
	return strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "https://")
}

// verifyTarget validates local audio paths before running fetch-track,
// classifies per-file input and network failures into stable codes (`#2136`),
// and updates the rebuildable per-library verdict cache (decision O4).
func (s *Server) verifyTarget(ctx context.Context, client acquire.Client, field, item string, opts acquire.VerifyOptions) (any, error) {
	path, err := s.mediaPath(ctx, mediaParams{
		Identifier: mapValue(field, "identifier", item),
		StagingID:  mapValue(field, "staging_id", item),
		Target:     mapValue(field, "path", item),
	})
	if err != nil {
		return nil, err
	}
	remote := isRemoteURL(path)
	if !remote {
		if preErr := s.precheckAudioPath(path); preErr != nil {
			_ = qualitycache.RecordFailure(s.config.LibraryDir, path, progress.ErrorCode(preErr), time.Now())
			return nil, preErr
		}
	}
	res, err := client.Verify(ctx, path, opts)
	if err != nil {
		if !remote {
			if classErr := track.ClassifyAudioPath(path); classErr != nil {
				_ = qualitycache.RecordFailure(s.config.LibraryDir, path, progress.ErrorCode(classErr), time.Now())
				return nil, classErr
			}
		}
		if code := progress.ErrorCode(err); code == "tool_failed" || code == "operation_failed" {
			if classified := acquire.ClassifyVerifyFailure(err.Error()); classified != "" {
				err = &progress.Error{Code: classified, Cause: err}
			} else if remote {
				err = &progress.Error{Code: "source_unreachable", Cause: err}
			}
		}
		if !remote {
			_ = qualitycache.RecordFailure(s.config.LibraryDir, path, progress.ErrorCode(err), time.Now())
		}
		return res, err
	}
	if res != nil && res.Target == "" {
		res.Target = path
	}
	if !remote && res != nil && res.Verification != nil {
		_ = qualitycache.RecordVerification(s.config.LibraryDir, path, res.Verification, time.Now())
	}
	return res, nil
}

// attachQuality enriches serialized track records with cached quality verdicts
// from the rebuildable per-library cache (decision O4).
func (s *Server) attachQuality(tracks ...map[string]any) {
	if s.config.LibraryDir == "" || len(tracks) == 0 {
		return
	}
	snap := qualitycache.Open(s.config.LibraryDir)
	for _, record := range tracks {
		if record == nil {
			continue
		}
		path, _ := record["path"].(string)
		if verdict := snap.Lookup(path); verdict != nil {
			record["quality"] = verdict
		} else {
			record["quality"] = nil
		}
	}
}

func (s *Server) attachQualityReport(report *details.Report) {
	if report == nil || s.config.LibraryDir == "" {
		return
	}
	var tracks []map[string]any
	for _, item := range report.Items {
		if item.Data == nil {
			continue
		}
		if nested, ok := item.Data["tracks"].([]map[string]any); ok {
			tracks = append(tracks, nested...)
			continue
		}
		if _, hasPath := item.Data["path"]; hasPath {
			tracks = append(tracks, item.Data)
		}
	}
	s.attachQuality(tracks...)
}
