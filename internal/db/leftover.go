package db

import (
	"context"
	"database/sql"
	"fmt"
)

// The tables whose rows Engine removes with a track.
const (
	PerformanceDataTable = "PerformanceData"
	PreparelistTable     = "PreparelistEntity"
)

// LeftoverTrackRow is a performance data or prepare list row whose track no longer exists.
type LeftoverTrackRow struct {
	Table string
	// ID is the row's primary key: trackId for performance data, id for a prepare list entry.
	ID      int64
	TrackID int64
	// Bytes is the size of the binary values the row holds.
	Bytes int64
}

var leftoverQueries = []struct{ table, key string }{
	{PerformanceDataTable, "trackId"},
	{PreparelistTable, "id"},
}

// LeftoverTrackRows lists the rows left behind for tracks that no longer exist.
// Older libraries may lack a table.
func LeftoverTrackRows(ctx context.Context, database *sql.DB) ([]LeftoverTrackRow, error) {
	if database == nil {
		return nil, fmt.Errorf("database cannot be nil")
	}
	var leftovers []LeftoverTrackRow
	for _, q := range leftoverQueries {
		var exists bool
		if err := database.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name=?)", q.table).Scan(&exists); err != nil {
			return nil, fmt.Errorf("inspecting %s: %w", q.table, err)
		}
		if !exists {
			continue
		}
		rows, err := database.QueryContext(ctx, "SELECT "+q.key+", trackId, * FROM "+q.table+
			" WHERE trackId IS NOT NULL AND trackId NOT IN (SELECT id FROM Track) ORDER BY "+q.key)
		if err != nil {
			return nil, fmt.Errorf("reading leftover %s rows: %w", q.table, err)
		}
		found, err := scanLeftovers(rows, q.table)
		if err != nil {
			return nil, fmt.Errorf("reading leftover %s rows: %w", q.table, err)
		}
		leftovers = append(leftovers, found...)
	}
	return leftovers, nil
}

func scanLeftovers(rows *sql.Rows, table string) ([]LeftoverTrackRow, error) {
	defer rows.Close()
	columns, err := rows.Columns()
	if err != nil {
		return nil, err
	}
	var leftovers []LeftoverTrackRow
	for rows.Next() {
		row := LeftoverTrackRow{Table: table}
		values := make([]any, len(columns)-2)
		targets := []any{&row.ID, &row.TrackID}
		for i := range values {
			targets = append(targets, &values[i])
		}
		if err := rows.Scan(targets...); err != nil {
			return nil, err
		}
		for _, value := range values {
			if blob, ok := value.([]byte); ok {
				row.Bytes += int64(len(blob))
			}
		}
		leftovers = append(leftovers, row)
	}
	return leftovers, rows.Err()
}

// DeleteLeftoverTrackRow removes one leftover row, and nothing if a track with its ID now exists.
func DeleteLeftoverTrackRow(ctx context.Context, database *sql.DB, row LeftoverTrackRow) error {
	for _, q := range leftoverQueries {
		if q.table != row.Table {
			continue
		}
		if _, err := database.ExecContext(ctx, "DELETE FROM "+q.table+" WHERE "+q.key+
			" = ? AND trackId NOT IN (SELECT id FROM Track)", row.ID); err != nil {
			return fmt.Errorf("deleting leftover %s row %d: %w", q.table, row.ID, err)
		}
		return nil
	}
	return fmt.Errorf("unknown leftover table %q", row.Table)
}
