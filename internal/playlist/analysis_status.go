package playlist

import (
	"context"
	"database/sql"
	"fmt"

	"github.com/alexgorbatchev/engine-cli/internal/beatgrid"
	"github.com/alexgorbatchev/engine-cli/internal/db"
	"github.com/alexgorbatchev/engine-cli/internal/progress"
	"github.com/nateranda/djtools/engine"
)

type TrackAnalysisStatus struct {
	TrackID    int64 `json:"track_id"`
	BPM        bool  `json:"bpm"`
	Key        bool  `json:"key"`
	Grid       bool  `json:"grid"`
	GridLocked bool  `json:"grid_locked"`
}

// AnalysisStatus observes the saved values of visible playlist members in native order.
// The read transaction keeps the schema check, membership, and saved grids in one snapshot.
func AnalysisStatus(ctx context.Context, d *sql.DB, playlistID int64) ([]TrackAnalysisStatus, error) {
	if playlistID <= 0 {
		return nil, &progress.Error{Code: "invalid_parameters", Cause: fmt.Errorf("playlist_id must be positive")}
	}
	tx, err := d.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	var hasPerformance bool
	if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='PerformanceData')").Scan(&hasPerformance); err != nil {
		return nil, err
	}
	beatData, performanceJoin := "NULL", ""
	if hasPerformance {
		beatData = "pd.beatData"
		performanceJoin = "LEFT JOIN PerformanceData pd ON pd.trackId = t.id"
	}
	rows, err := tx.QueryContext(ctx, `
		SELECT pe.id, pe.nextEntityId, t.id, t.bpmAnalyzed, t.key, t.isBeatGridLocked, `+beatData+`
		FROM Playlist p
		LEFT JOIN PlaylistEntity pe ON pe.listId = p.id
		LEFT JOIN Track t ON t.originTrackId = pe.trackId AND t.originDatabaseUuid = pe.databaseUuid
		`+performanceJoin+`
		WHERE p.id = ?
	`, playlistID)
	if err != nil {
		return nil, fmt.Errorf("querying playlist %d analysis: %w", playlistID, err)
	}
	defer rows.Close()

	found := false
	links := make(map[int64]int64)
	byEntity := make(map[int64]TrackAnalysisStatus)
	for rows.Next() {
		found = true
		var entity, next, id, key sql.NullInt64
		var bpm sql.NullFloat64
		var locked sql.NullBool
		var blob []byte
		if err := rows.Scan(&entity, &next, &id, &bpm, &key, &locked, &blob); err != nil {
			return nil, fmt.Errorf("scanning playlist analysis: %w", err)
		}
		if !entity.Valid {
			continue
		}
		if _, duplicate := links[entity.Int64]; duplicate {
			return nil, &progress.Error{Code: "playlist_membership_order_invalid", Cause: fmt.Errorf("membership origin resolves ambiguously")}
		}
		links[entity.Int64] = next.Int64
		if id.Valid {
			// Malformed grid data is missing for analysis, just as it is in the analysis preview.
			data, _ := beatgrid.DecodeSaved(blob)
			byEntity[entity.Int64] = TrackAnalysisStatus{
				TrackID:    id.Int64,
				BPM:        bpm.Valid && bpm.Float64 > 0,
				Key:        key.Valid && key.Int64 >= 0,
				Grid:       data != nil && engine.ValidateBeatAnchors(data.Adjusted) == nil,
				GridLocked: locked.Bool,
			}
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if !found {
		return nil, &progress.Error{Code: "not_found", Cause: fmt.Errorf("playlist %d: %w", playlistID, sql.ErrNoRows)}
	}
	order, err := db.OrderPlaylistMemberships(links)
	if err != nil {
		return nil, err
	}
	status := make([]TrackAnalysisStatus, 0, len(byEntity))
	for _, entity := range order {
		if track, ok := byEntity[entity]; ok {
			status = append(status, track)
		}
	}
	return status, nil
}
