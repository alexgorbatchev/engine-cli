package playhistory

import (
	"context"
	"strconv"
	"strings"

	"github.com/alexgorbatchev/engine-cli/internal/db"
)

const importExcluded = "excluded"

type playRef struct {
	session  int64
	position int
}

func parsePlaySelection(plays []string) ([]playRef, error) {
	if plays == nil {
		return nil, nil
	}
	refs := make([]playRef, 0, len(plays))
	seen := make(map[playRef]bool, len(plays))
	for _, play := range plays {
		sessionText, positionText, _ := strings.Cut(play, ":")
		id, idErr := strconv.ParseInt(sessionText, 10, 64)
		position, posErr := strconv.Atoi(positionText)
		if idErr != nil || posErr != nil || id <= 0 || position <= 0 {
			return nil, historyError("session_import_unresolved", "selected plays must be positive session:position pairs")
		}
		ref := playRef{session: id, position: position}
		if seen[ref] {
			return nil, historyError("session_import_unresolved", "select each recorded play only once")
		}
		seen[ref] = true
		refs = append(refs, ref)
	}
	return refs, nil
}

// Read all included sessions within the same history transaction. The order of
// the supplied references controls playlist order. The preview also shows the
// unselected and unresolved plays from each included session.
func selectImportPlays(ctx context.Context, history db.Querier, tracks libraryTracks, plan *ImportPlan, selected []playRef) error {
	loaded := map[int64]bool{plan.Session: true}
	for _, ref := range selected {
		if loaded[ref.session] {
			continue
		}
		session, err := inspect(ctx, history, tracks, ref.session)
		if err != nil {
			return err
		}
		for i := range session.Entries {
			session.Entries[i].SessionID = session.ID
		}
		plan.Entries = append(plan.Entries, session.Entries...)
		loaded[ref.session] = true
	}
	entries := make(map[playRef]int, len(plan.Entries))
	for i := range plan.Entries {
		entry := &plan.Entries[i]
		if entry.SessionID == 0 {
			entry.SessionID = plan.Session
		}
		entries[playRef{session: entry.SessionID, position: entry.Position}] = i
		if entry.Status == statusMissing {
			plan.MissingCount++
		} else {
			entry.Status = importExcluded
		}
	}

	seen := make(map[int64]bool, len(selected))
	plan.CanApply = len(selected) > 0
	for _, ref := range selected {
		i, ok := entries[ref]
		if !ok {
			return historyError("session_import_stale", "a selected play is no longer in the session")
		}
		entry := &plan.Entries[i]
		switch {
		case entry.Status == statusMissing:
			plan.CanApply = false
		case seen[entry.TrackID]:
			entry.Status = importDuplicate
			plan.DuplicateCount++
			plan.CanApply = false
		default:
			entry.Status = statusAvailable
			plan.TrackIDs = append(plan.TrackIDs, entry.TrackID)
			seen[entry.TrackID] = true
		}
	}
	return nil
}
