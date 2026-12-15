package duplicate

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"github.com/alexgorbatchev/engine-cli/internal/colors"
	"github.com/alexgorbatchev/engine-cli/internal/companion"
	"github.com/alexgorbatchev/engine-cli/internal/db"
	"github.com/alexgorbatchev/engine-cli/internal/fingerprint"
	"github.com/alexgorbatchev/engine-cli/internal/history"
	"github.com/alexgorbatchev/engine-cli/internal/identity"
	"github.com/alexgorbatchev/engine-cli/internal/progress"
	"github.com/alexgorbatchev/engine-cli/internal/tags"
	"github.com/alexgorbatchev/engine-cli/internal/undocoverage"
)

// MergeUndoCoverage reports the undo and backup guarantees for a reviewed batch merge.
// It carries the shared coverage fields (scope, single_record, effects) beside the
// merge's own fields, which existing clients read.
type MergeUndoCoverage struct {
	undocoverage.Coverage
	AutomaticBackup   bool `json:"automatic_backup"`
	SingleUndoRecord  bool `json:"single_undo_record"`
	FilesRemainOnDisk bool `json:"files_remain_on_disk"`
	GroupCount        int  `json:"group_count"`
}

// MergeGroupPlan describes the computed effect and readiness of one duplicate group.
type MergeGroupPlan struct {
	GroupKey              string   `json:"group_key"`
	Kept                  *Track   `json:"kept,omitempty"`
	Removed               []Track  `json:"removed"`
	PlaylistsGained       []string `json:"playlists_gained"`
	ResultingColor        string   `json:"resulting_color,omitempty"`
	AvailableColors       []string `json:"available_colors,omitempty"`
	PerformanceFrom       int64    `json:"performance_from,omitempty"`
	KeeperTimingReplaced  bool     `json:"keeper_timing_replaced"`
	KeeperCueCount        int      `json:"keeper_cue_count"`
	KeeperLoopCount       int      `json:"keeper_loop_count"`
	KeeperHasGrid         bool     `json:"keeper_has_grid"`
	SourceCueCount        int      `json:"source_cue_count"`
	SourceLoopCount       int      `json:"source_loop_count"`
	SourceHasGrid         bool     `json:"source_has_grid"`
	KeeperDurationSeconds float64  `json:"keeper_duration_seconds,omitempty"`
	SourceDurationSeconds float64  `json:"source_duration_seconds,omitempty"`
	SameLength            bool     `json:"same_length"`
	Excluded              bool     `json:"excluded"`
	CanApply              bool     `json:"can_apply"`
	BlockerCode           string   `json:"blocker_code,omitempty"`
	BlockerMessage        string   `json:"blocker_message,omitempty"`
	chosenColor           string
}

// BatchMergePlan is the read-only dry-run review for track.duplicate.merge.
type BatchMergePlan struct {
	PlanToken      string            `json:"plan_token"`
	Groups         []MergeGroupPlan  `json:"groups"`
	TotalGroups    int               `json:"total_groups"`
	IncludedGroups int               `json:"included_groups"`
	ExcludedGroups int               `json:"excluded_groups"`
	BlockedGroups  int               `json:"blocked_groups"`
	TracksRemoved  int               `json:"tracks_removed"`
	CanApply       bool              `json:"can_apply"`
	UndoCoverage   MergeUndoCoverage `json:"undo_coverage"`
}

// BatchMergeResult reports the outcome of applying one or more reviewed duplicate merges.
type BatchMergeResult struct {
	Groups       []MergeResult `json:"groups"`
	MergedCount  int           `json:"merged_count"`
	RemovedCount int           `json:"removed_count"`
	PlanToken    string        `json:"plan_token,omitempty"`
}

func normalizeMergeRequests(opts MergeOptions) ([]MergeGroupRequest, error) {
	if len(opts.Groups) > 0 {
		if opts.Keep != 0 || len(opts.Remove) > 0 || opts.KeepRef != "" || len(opts.RemoveRefs) > 0 {
			return nil, fmt.Errorf("provide groups or top-level keep/remove, not both")
		}
		if len(opts.Groups) > MaxMergeGroups {
			return nil, &progress.Error{
				Code:  "batch_limit_exceeded",
				Cause: fmt.Errorf("groups accepts at most %d items in one job", MaxMergeGroups),
			}
		}
		return opts.Groups, nil
	}
	return []MergeGroupRequest{{
		Keep:               opts.Keep,
		Remove:             opts.Remove,
		PerformanceFrom:    opts.PerformanceFrom,
		KeepRef:            opts.KeepRef,
		RemoveRefs:         opts.RemoveRefs,
		PerformanceFromRef: opts.PerformanceFromRef,
		Color:              opts.Color,
	}}, nil
}

// PlanMerge computes a read-only batch merge review and deterministic plan token.
func PlanMerge(ctx context.Context, d *sql.DB, opts MergeOptions) (*BatchMergePlan, error) {
	lib, err := identity.LibraryPath(ctx, d)
	if err != nil {
		return nil, err
	}
	requests, err := normalizeMergeRequests(opts)
	if err != nil {
		return nil, err
	}
	resolved, resolveErrs, err := resolveAllGroupRequests(ctx, d, requests)
	if err != nil {
		return nil, err
	}
	refsByID, err := loadTrackRefs(ctx, d, lib)
	if err != nil {
		return nil, err
	}
	return planMergeWithReader(ctx, d, lib, opts, resolved, resolveErrs, refsByID)
}

func loadTrackRefs(ctx context.Context, d *sql.DB, lib string) (map[int64]string, error) {
	reg, err := identity.Load(lib)
	if err != nil || reg == nil {
		return nil, err
	}
	entities, err := identity.List(ctx, d, lib)
	if err != nil {
		return nil, err
	}
	refs := make(map[int64]string, len(entities))
	for _, e := range entities {
		if e.Kind == "track" {
			refs[e.ID] = e.Ref
		}
	}
	return refs, nil
}

func resolveAllGroupRequests(ctx context.Context, d *sql.DB, requests []MergeGroupRequest) ([]MergeGroupRequest, []error, error) {
	resolved := make([]MergeGroupRequest, len(requests))
	errs := make([]error, len(requests))
	for i, req := range requests {
		res, err := resolveGroupRequest(ctx, d, req)
		if err != nil && progress.ErrorCode(err) == "operation_failed" && strings.Contains(err.Error(), "choose references or numeric IDs") {
			return nil, nil, err
		}
		resolved[i] = res
		errs[i] = err
	}
	return resolved, errs, nil
}

func planMergeWithReader(ctx context.Context, r db.Querier, lib string, opts MergeOptions, requests []MergeGroupRequest, resolveErrs []error, refsByID map[int64]string) (*BatchMergePlan, error) {
	tracks, err := readTracks(ctx, r)
	if err != nil {
		return nil, err
	}
	colorState, err := colors.Read(ctx, lib)
	if err != nil {
		return nil, err
	}
	assignedColors := make(map[companion.Origin]string, len(colorState.Assignments))
	for _, a := range colorState.Assignments {
		assignedColors[companion.Origin{UUID: a.OriginUUID, ID: a.OriginTrackID}] = a.Color
	}
	for i := range tracks {
		tracks[i].Color = assignedColors[companion.Origin{UUID: tracks[i].originUUID, ID: tracks[i].originID}]
		if refsByID != nil {
			tracks[i].Ref = refsByID[tracks[i].ID]
		}
	}
	attachTrackExtras(ctx, r, lib, tracks)
	memberships, err := readPlaylistMemberships(ctx, r, tracks)
	if err != nil {
		return nil, err
	}
	byID := make(map[int64]Track, len(tracks))
	for i := range tracks {
		if names, ok := memberships[tracks[i].ID]; ok {
			tracks[i].Playlists = names
		}
		byID[tracks[i].ID] = tracks[i]
	}

	fpIndex, _ := fingerprint.Load(lib)
	if len(fpIndex) > 0 && lib != "" {
		for i := range tracks {
			p := tracks[i].Path
			if !filepath.IsAbs(p) {
				p = filepath.Join(lib, filepath.FromSlash(p))
			}
			if hash, hErr := fingerprint.FileHash(ctx, p); hErr == nil {
				if a, ok := fpIndex[hash]; ok && a.Profile == fingerprint.Profile && a.Duration > 0 {
					tracks[i].DurationSeconds = a.Duration
					byID[tracks[i].ID] = tracks[i]
				}
			}
		}
	}

	// Build allowed metadata/filename connected sets once for the library snapshot.
	allowedByTrack := make(map[int64]map[int64]bool)
	for _, g := range groupTracks(tracks, "all") {
		set := make(map[int64]bool, len(g.Tracks))
		for _, tr := range g.Tracks {
			set[tr.ID] = true
		}
		for _, tr := range g.Tracks {
			allowedByTrack[tr.ID] = set
		}
	}

	excludedSet := make(map[string]bool, len(opts.Exclude))
	for _, key := range opts.Exclude {
		if trimmed := strings.TrimSpace(key); trimmed != "" {
			excludedSet[trimmed] = true
		}
	}

	usedAcrossGroups := make(map[int64]bool)
	plan := &BatchMergePlan{
		Groups:      make([]MergeGroupPlan, 0, len(requests)),
		TotalGroups: len(requests),
	}

	type tokenGroupDigest struct {
		GroupKey       string   `json:"group_key"`
		KeepID         int64    `json:"keep_id"`
		RemoveIDs      []int64  `json:"remove_ids"`
		PerfFrom       int64    `json:"performance_from"`
		ChosenColor    string   `json:"chosen_color"`
		ResultingColor string   `json:"resulting_color"`
		Playlists      []string `json:"playlists_gained"`
		Excluded       bool     `json:"excluded"`
		CanApply       bool     `json:"can_apply"`
		BlockerCode    string   `json:"blocker_code"`
		TrackDigests   []string `json:"track_digests"`
	}
	digests := make([]tokenGroupDigest, 0, len(requests))

	for idx, req := range requests {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		gp, evalErr := evaluateGroupPlan(ctx, lib, req, resolveErrs[idx], idx, byID, allowedByTrack, colorState, excludedSet, usedAcrossGroups)
		if evalErr != nil {
			return nil, evalErr
		}
		if gp.Excluded {
			plan.ExcludedGroups++
		} else {
			plan.IncludedGroups++
			if !gp.CanApply {
				plan.BlockedGroups++
			} else {
				plan.TracksRemoved += len(gp.Removed)
				if gp.Kept != nil {
					usedAcrossGroups[gp.Kept.ID] = true
				}
				for _, rem := range gp.Removed {
					usedAcrossGroups[rem.ID] = true
				}
			}
		}
		plan.Groups = append(plan.Groups, gp)

		removeIDs := make([]int64, 0, len(gp.Removed))
		trackDigests := make([]string, 0, 1+len(gp.Removed))
		if gp.Kept != nil {
			trackDigests = append(trackDigests, trackStateDigest(*gp.Kept))
		}
		for _, rem := range gp.Removed {
			removeIDs = append(removeIDs, rem.ID)
			trackDigests = append(trackDigests, trackStateDigest(rem))
		}
		keepID := req.Keep
		if gp.Kept != nil {
			keepID = gp.Kept.ID
		}
		digests = append(digests, tokenGroupDigest{
			GroupKey:       gp.GroupKey,
			KeepID:         keepID,
			RemoveIDs:      removeIDs,
			PerfFrom:       gp.PerformanceFrom,
			ChosenColor:    req.Color,
			ResultingColor: gp.ResultingColor,
			Playlists:      gp.PlaylistsGained,
			Excluded:       gp.Excluded,
			CanApply:       gp.CanApply,
			BlockerCode:    gp.BlockerCode,
			TrackDigests:   trackDigests,
		})
	}

	plan.CanApply = plan.IncludedGroups > 0 && plan.BlockedGroups == 0
	plan.UndoCoverage = MergeUndoCoverage{
		AutomaticBackup:   true,
		SingleUndoRecord:  true,
		FilesRemainOnDisk: true,
		GroupCount:        plan.IncludedGroups - plan.BlockedGroups,
	}
	// The collection snapshot brings back every removed copy and restores each kept
	// track's playlists, timing and color; no file is touched.
	plan.UndoCoverage.Coverage = undocoverage.Of(
		undocoverage.RestoresRemoved(plan.TracksRemoved, undocoverage.UnitTrack),
		undocoverage.RestoresValues(plan.UndoCoverage.GroupCount, undocoverage.UnitTrack),
	)

	rawDigest, err := json.Marshal(digests)
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(rawDigest)
	plan.PlanToken = hex.EncodeToString(sum[:])
	return plan, nil
}

func trackStateDigest(t Track) string {
	return fmt.Sprintf("%d|%s|%s|%s|%s|%d|%d|%d|%s|%s|%s",
		t.ID, t.Title, t.Artist, t.Path, t.Color, t.Length, t.Bitrate, t.TimeLastPlayed,
		strings.Join(t.Playlists, ","), t.perfHash, t.originUUID)
}

func evaluateGroupPlan(
	ctx context.Context,
	lib string,
	resolved MergeGroupRequest,
	resolveErr error,
	index int,
	byID map[int64]Track,
	allowedByTrack map[int64]map[int64]bool,
	colorState colors.State,
	excludedSet map[string]bool,
	usedAcrossGroups map[int64]bool,
) (MergeGroupPlan, error) {
	key := strings.TrimSpace(resolved.GroupKey)
	if key == "" {
		ids := make([]int64, 0, 1+len(resolved.Remove))
		if resolved.Keep > 0 {
			ids = append(ids, resolved.Keep)
		}
		ids = append(ids, resolved.Remove...)
		if len(ids) > 0 {
			key = canonicalGroupKey(ids)
		} else {
			key = fmt.Sprintf("group-%d", index+1)
		}
	}

	gp := MergeGroupPlan{
		GroupKey:        key,
		Removed:         []Track{},
		PlaylistsGained: []string{},
		Excluded:        excludedSet[key],
		chosenColor:     strings.TrimSpace(resolved.Color),
	}

	setBlocker := func(code, msg string) (MergeGroupPlan, error) {
		gp.CanApply = false
		gp.BlockerCode = code
		gp.BlockerMessage = msg
		return gp, nil
	}

	if resolveErr != nil {
		return setBlocker(MergeTrackMissingCode, resolveErr.Error())
	}

	keep, ok := byID[resolved.Keep]
	if !ok {
		return setBlocker(MergeKeeperMissingCode, fmt.Sprintf("keeper track %d is no longer in the collection", resolved.Keep))
	}
	keepCopy := keep
	gp.Kept = &keepCopy
	gp.KeeperCueCount = keep.CueCount
	gp.KeeperLoopCount = keep.LoopCount
	gp.KeeperHasGrid = keep.HasGrid
	gp.KeeperDurationSeconds = effectiveDuration(keep)

	if len(resolved.Remove) == 0 {
		return setBlocker(MergeNothingSelectedCode, "select at least one duplicate track to remove")
	}

	if !gp.Excluded && usedAcrossGroups[keep.ID] {
		return setBlocker(MergeTrackRepeatedCode, fmt.Sprintf("track %d is included in more than one merge group", keep.ID))
	}

	allowed := allowedByTrack[keep.ID]
	seen := map[int64]bool{keep.ID: true}
	var removedTracks []Track
	var blockerCode, blockerMsg string
	for _, id := range resolved.Remove {
		if seen[id] {
			if blockerCode == "" {
				blockerCode = MergeTrackRepeatedCode
				blockerMsg = fmt.Sprintf("track %d is selected more than once or is the keeper", id)
			}
			continue
		}
		seen[id] = true
		tr, exists := byID[id]
		if !exists {
			if blockerCode == "" {
				blockerCode = MergeTrackMissingCode
				blockerMsg = fmt.Sprintf("track %d is no longer in the collection", id)
			}
			continue
		}
		removedTracks = append(removedTracks, tr)
		if !gp.Excluded && usedAcrossGroups[id] && blockerCode == "" {
			blockerCode = MergeTrackRepeatedCode
			blockerMsg = fmt.Sprintf("track %d is included in more than one merge group", id)
		}
		if !allowed[id] && blockerCode == "" {
			match, aErr := audioCandidate(ctx, lib, keep, tr)
			if aErr != nil {
				return MergeGroupPlan{}, aErr
			}
			if !match {
				blockerCode = MergeNotDuplicateCode
				blockerMsg = fmt.Sprintf("track %d is not a duplicate candidate of track %d; scan audio before merging recordings with different metadata", id, keep.ID)
			}
		}
		if (tr.originID <= 0 || tr.originUUID == "") && blockerCode == "" {
			blockerCode = MergeIdentityMissingCode
			blockerMsg = fmt.Sprintf("track %d has no persistent Engine identity", id)
		}
	}
	gp.Removed = removedTracks
	if (keep.originID <= 0 || keep.originUUID == "") && blockerCode == "" {
		blockerCode = MergeIdentityMissingCode
		blockerMsg = "keeper has no persistent Engine identity"
	}

	// Compute playlists gained by the keeper.
	keeperPlaylists := make(map[string]bool, len(keep.Playlists))
	for _, name := range keep.Playlists {
		keeperPlaylists[name] = true
	}
	gainedSeen := make(map[string]bool)
	for _, rem := range removedTracks {
		for _, name := range rem.Playlists {
			if !keeperPlaylists[name] && !gainedSeen[name] {
				gainedSeen[name] = true
				gp.PlaylistsGained = append(gp.PlaylistsGained, name)
			}
		}
	}
	slices.Sort(gp.PlaylistsGained)

	// Timing source resolution and length comparison.
	perfID := resolved.PerformanceFrom
	if perfID == 0 {
		perfID = keep.ID
	}
	gp.PerformanceFrom = perfID
	gp.KeeperTimingReplaced = perfID != keep.ID
	if !seen[perfID] {
		if blockerCode == "" {
			blockerCode = MergeTimingOutsideCode
			blockerMsg = "performance source must be one of the selected tracks"
		}
	} else {
		source := byID[perfID]
		gp.SourceCueCount = source.CueCount
		gp.SourceLoopCount = source.LoopCount
		gp.SourceHasGrid = source.HasGrid
		gp.SourceDurationSeconds = effectiveDuration(source)
		gp.SameLength = tracksSameLength(keep, source)
		if perfID != keep.ID {
			if (!keep.hasPerfRow || !source.hasPerfRow) && blockerCode == "" {
				missingID := perfID
				if !keep.hasPerfRow {
					missingID = keep.ID
				}
				blockerCode = MergeTimingMissingCode
				blockerMsg = fmt.Sprintf("track %d has no performance data to transfer; repair it before merging", missingID)
			}
		}
	}

	// Color preview & conflict check.
	if len(removedTracks) > 0 {
		removedOrigins := make([]companion.Origin, 0, len(removedTracks))
		for _, rem := range removedTracks {
			removedOrigins = append(removedOrigins, companion.Origin{UUID: rem.originUUID, ID: rem.originID})
		}
		keepOrigin := companion.Origin{UUID: keep.originUUID, ID: keep.originID}
		cPreview, cErr := colors.PreviewMerge(colorState, keepOrigin, removedOrigins, resolved.Color, true)
		gp.AvailableColors = cPreview.AvailableColors
		gp.ResultingColor = cPreview.ResultingColor
		if cErr != nil && blockerCode == "" {
			blockerCode = progress.ErrorCode(cErr)
			blockerMsg = cErr.Error()
		}
	}

	if blockerCode != "" {
		return setBlocker(blockerCode, blockerMsg)
	}
	gp.CanApply = true
	return gp, nil
}

func resolveGroupRequest(ctx context.Context, d *sql.DB, req MergeGroupRequest) (MergeGroupRequest, error) {
	if (req.KeepRef != "" && req.Keep != 0) || (len(req.RemoveRefs) > 0 && len(req.Remove) > 0) || (req.PerformanceFromRef != "" && req.PerformanceFrom != 0) {
		return req, fmt.Errorf("choose references or numeric IDs for each selection")
	}
	for _, sel := range []struct {
		ref string
		id  *int64
	}{{req.KeepRef, &req.Keep}, {req.PerformanceFromRef, &req.PerformanceFrom}} {
		if sel.ref != "" {
			id, err := identity.ResolveDatabase(ctx, d, "track", sel.ref)
			if err != nil {
				return req, err
			}
			*sel.id = id
		}
	}
	for _, ref := range req.RemoveRefs {
		id, err := identity.ResolveDatabase(ctx, d, "track", ref)
		if err != nil {
			return req, err
		}
		req.Remove = append(req.Remove, id)
	}
	return req, nil
}

// CheckBatchMerge validates a batch or token-bound merge before snapshots and history.
func CheckBatchMerge(ctx context.Context, d *sql.DB, opts MergeOptions) error {
	plan, err := PlanMerge(ctx, d, opts)
	if err != nil {
		return err
	}
	lib, err := identity.LibraryPath(ctx, d)
	if err != nil {
		return err
	}
	return verifyBatchPlanReady(lib, opts, plan)
}

func verifyBatchPlanReady(lib string, opts MergeOptions, plan *BatchMergePlan) error {
	if opts.PlanToken != "" && plan.PlanToken != opts.PlanToken {
		if status, err := history.UndoStatus(lib, opts.PlanToken); err == nil && status != nil && status.State == "applied" {
			return refused(MergePlanAppliedCode, "this merge review was already applied")
		}
		return refused(MergePlanStaleCode, "tracks changed since this merge was reviewed")
	}
	if plan.IncludedGroups == 0 {
		return refused(MergeNothingSelectedCode, "select at least one duplicate group to merge")
	}
	for _, g := range plan.Groups {
		if g.Excluded {
			continue
		}
		if !g.CanApply {
			code := g.BlockerCode
			if code == "" {
				code = "operation_failed"
			}
			return refused(code, "%s", g.BlockerMessage)
		}
	}
	return nil
}

// ApplyBatchMerge verifies the reviewed plan inside one SQLite transaction and
// applies all included groups atomically, followed by companion tags and colors.
func ApplyBatchMerge(ctx context.Context, d *sql.DB, opts MergeOptions) (*BatchMergeResult, error) {
	lib, err := identity.LibraryPath(ctx, d)
	if err != nil {
		return nil, err
	}
	requests, err := normalizeMergeRequests(opts)
	if err != nil {
		return nil, err
	}
	resolved, resolveErrs, err := resolveAllGroupRequests(ctx, d, requests)
	if err != nil {
		return nil, err
	}
	refsByID, err := loadTrackRefs(ctx, d, lib)
	if err != nil {
		return nil, err
	}
	tx, err := d.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()

	plan, err := planMergeWithReader(ctx, tx, lib, opts, resolved, resolveErrs, refsByID)
	if err != nil {
		return nil, err
	}
	if err := verifyBatchPlanReady(lib, opts, plan); err != nil {
		return nil, err
	}

	type companionOp struct {
		keep        companion.Origin
		removed     []companion.Origin
		chosenColor string
	}
	var companionOps []companionOp
	results := make([]MergeResult, 0, plan.IncludedGroups)
	removedCount := 0

	for _, gp := range plan.Groups {
		if gp.Excluded {
			continue
		}
		keep := *gp.Kept
		if gp.KeeperTimingReplaced && gp.PerformanceFrom != 0 {
			for _, id := range []int64{keep.ID, gp.PerformanceFrom} {
				var exists bool
				if err = tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM PerformanceData WHERE trackId=?)", id).Scan(&exists); err != nil {
					return nil, err
				}
				if !exists {
					return nil, refused(MergeTimingMissingCode, "track %d has no performance data to transfer; repair it before merging", id)
				}
			}
			_, err = tx.ExecContext(ctx, `UPDATE PerformanceData SET (trackData,overviewWaveFormData,beatData,quickCues,loops,thirdPartySourceId,activeOnLoadLoops)=
			(SELECT trackData,overviewWaveFormData,beatData,quickCues,loops,thirdPartySourceId,activeOnLoadLoops FROM PerformanceData WHERE trackId=?) WHERE trackId=?`, gp.PerformanceFrom, keep.ID)
			if err != nil {
				return nil, fmt.Errorf("transferring selected performance data: %w", err)
			}
			if _, err = tx.ExecContext(ctx, `UPDATE Track SET isAnalyzed=(SELECT isAnalyzed FROM Track WHERE id=?),isBeatGridLocked=(SELECT isBeatGridLocked FROM Track WHERE id=?) WHERE id=?`, gp.PerformanceFrom, gp.PerformanceFrom, keep.ID); err != nil {
				return nil, err
			}
		}
		for _, source := range gp.Removed {
			if err = mergeMemberships(ctx, tx, keep, source); err != nil {
				return nil, err
			}
			if _, err = tx.ExecContext(ctx, `UPDATE Track SET timeLastPlayed=max(COALESCE(timeLastPlayed,0),?),isPlayed=COALESCE(isPlayed,0) OR ? WHERE id=?`, source.TimeLastPlayed, source.IsPlayed, keep.ID); err != nil {
				return nil, err
			}
			if _, err = tx.ExecContext(ctx, "DELETE FROM PerformanceData WHERE trackId=?", source.ID); err != nil {
				return nil, err
			}
			if _, err = tx.ExecContext(ctx, "DELETE FROM Track WHERE id=?", source.ID); err != nil {
				return nil, err
			}
		}
		keepOrigin := companion.Origin{UUID: keep.originUUID, ID: keep.originID}
		remOrigins := make([]companion.Origin, 0, len(gp.Removed))
		for _, rem := range gp.Removed {
			remOrigins = append(remOrigins, companion.Origin{UUID: rem.originUUID, ID: rem.originID})
		}
		companionOps = append(companionOps, companionOp{
			keep:        keepOrigin,
			removed:     remOrigins,
			chosenColor: gp.chosenColor,
		})
		removedCount += len(gp.Removed)
		results = append(results, MergeResult{
			GroupKey:        gp.GroupKey,
			Kept:            keep,
			Removed:         gp.Removed,
			PlaylistsGained: gp.PlaylistsGained,
			ResultingColor:  gp.ResultingColor,
			PerformanceFrom: gp.PerformanceFrom,
		})
	}

	if err = tx.Commit(); err != nil {
		return nil, err
	}

	for _, op := range companionOps {
		if err := tags.MergeOrigins(ctx, lib, op.keep, op.removed); err != nil {
			return nil, errors.Join(err, history.RequireRecovery(ctx))
		}
	}
	colorSpecs := make([]colors.MergeSpec, len(companionOps))
	for i, op := range companionOps {
		colorSpecs[i] = colors.MergeSpec{
			Keep:        op.keep,
			Removed:     op.removed,
			ChosenColor: op.chosenColor,
		}
	}
	if err := colors.MergeBatchOrigins(ctx, lib, colorSpecs); err != nil {
		return nil, errors.Join(err, history.RequireRecovery(ctx))
	}

	if opts.PlanToken != "" {
		history.RecordPlanToken(ctx, opts.PlanToken)
	}
	history.RecordMergedGroups(ctx, len(results))
	return &BatchMergeResult{
		Groups:       results,
		MergedCount:  len(results),
		RemovedCount: removedCount,
		PlanToken:    plan.PlanToken,
	}, nil
}
