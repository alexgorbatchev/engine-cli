package state

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"time"
)

const syncRunsSchema = `CREATE TABLE IF NOT EXISTS sync_runs(
	id TEXT PRIMARY KEY,
	source_path TEXT NOT NULL,
	source_instance TEXT NOT NULL DEFAULT '',
	destination_path TEXT NOT NULL,
	destination_instance TEXT NOT NULL DEFAULT '',
	created_at TEXT NOT NULL,
	completed_at TEXT NOT NULL,
	outcome TEXT NOT NULL CHECK(outcome IN ('succeeded','failed','cancelled')),
	error_code TEXT NOT NULL DEFAULT '',
	operation_id TEXT NOT NULL DEFAULT '',
	mirror INTEGER NOT NULL DEFAULT 0 CHECK(mirror IN (0,1)),
	scope_root INTEGER NOT NULL DEFAULT 1 CHECK(scope_root IN (0,1)),
	summary_json TEXT NOT NULL DEFAULT '{}'
) STRICT`

const maxSyncRuns = 200

// SyncRun records one non-dry-run library.sync outcome for Saved syncs and Recent syncs.
type SyncRun struct {
	ID                  string          `json:"id"`
	SourcePath          string          `json:"source_path"`
	SourceInstance      string          `json:"source_instance,omitempty"`
	DestinationPath     string          `json:"destination_path"`
	DestinationInstance string          `json:"destination_instance,omitempty"`
	CreatedAt           string          `json:"created_at"`
	CompletedAt         string          `json:"completed_at"`
	Outcome             string          `json:"outcome"`
	ErrorCode           string          `json:"error_code,omitempty"`
	OperationID         string          `json:"operation_id,omitempty"`
	Mirror              bool            `json:"mirror"`
	ScopeRoot           bool            `json:"scope_root"`
	Summary             json.RawMessage `json:"summary,omitempty"`
}

// SyncRunFilter narrows recent syncs by source/destination path or instance identity.
type SyncRunFilter struct {
	Source      string
	Destination string
	Limit       int
}

func (s *Store) ensureSyncRunsTable(ctx context.Context) error {
	if s.syncRunsTable.Load() {
		return nil
	}
	if _, err := s.database.ExecContext(ctx, syncRunsSchema); err != nil {
		return err
	}
	s.syncRunsTable.Store(true)
	return nil
}

// RecordSyncRun persists one applied, failed, or cancelled sync run.
func (s *Store) RecordSyncRun(ctx context.Context, run SyncRun) error {
	if err := s.ensureSyncRunsTable(ctx); err != nil {
		return err
	}
	if strings.TrimSpace(run.ID) == "" {
		return fmt.Errorf("sync run id is required")
	}
	if run.SourcePath != "" {
		run.SourcePath = filepath.Clean(run.SourcePath)
	}
	if run.DestinationPath != "" {
		run.DestinationPath = filepath.Clean(run.DestinationPath)
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if run.CreatedAt == "" {
		run.CreatedAt = now
	}
	if run.CompletedAt == "" {
		run.CompletedAt = now
	}
	summary := "{}"
	if len(run.Summary) > 0 && json.Valid(run.Summary) {
		summary = string(run.Summary)
	}
	mirrorInt := 0
	if run.Mirror {
		mirrorInt = 1
	}
	scopeRootInt := 0
	if run.ScopeRoot {
		scopeRootInt = 1
	}
	_, err := s.database.ExecContext(ctx,
		`INSERT OR REPLACE INTO sync_runs(
			id, source_path, source_instance, destination_path, destination_instance,
			created_at, completed_at, outcome, error_code, operation_id,
			mirror, scope_root, summary_json
		) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		run.ID, run.SourcePath, run.SourceInstance, run.DestinationPath, run.DestinationInstance,
		run.CreatedAt, run.CompletedAt, run.Outcome, run.ErrorCode, run.OperationID,
		mirrorInt, scopeRootInt, summary,
	)
	if err != nil {
		return err
	}
	_, err = s.database.ExecContext(ctx,
		`DELETE FROM sync_runs WHERE id NOT IN (SELECT id FROM sync_runs ORDER BY completed_at DESC, rowid DESC LIMIT ?)`,
		maxSyncRuns,
	)
	return err
}

// ListSyncRuns returns recent non-dry-run syncs newest first.
func (s *Store) ListSyncRuns(ctx context.Context, filter SyncRunFilter) ([]SyncRun, error) {
	if err := s.ensureSyncRunsTable(ctx); err != nil {
		return nil, err
	}
	limit := filter.Limit
	if limit <= 0 || limit > maxSyncRuns {
		limit = 50
	}
	var clauses []string
	var args []any
	if src := strings.TrimSpace(filter.Source); src != "" {
		clean := filepath.Clean(src)
		clauses = append(clauses, "(source_path = ? OR source_instance = ?)")
		args = append(args, clean, src)
	}
	if dst := strings.TrimSpace(filter.Destination); dst != "" {
		clean := filepath.Clean(dst)
		clauses = append(clauses, "(destination_path = ? OR destination_instance = ?)")
		args = append(args, clean, dst)
	}
	query := `SELECT id, source_path, source_instance, destination_path, destination_instance,
		created_at, completed_at, outcome, error_code, operation_id,
		mirror, scope_root, summary_json FROM sync_runs`
	if len(clauses) > 0 {
		query += " WHERE " + strings.Join(clauses, " AND ")
	}
	query += " ORDER BY completed_at DESC, rowid DESC LIMIT ?"
	args = append(args, limit)
	rows, err := s.database.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	runs := []SyncRun{}
	for rows.Next() {
		var run SyncRun
		var mirrorInt, scopeRootInt int
		var summaryStr string
		if err := rows.Scan(
			&run.ID, &run.SourcePath, &run.SourceInstance, &run.DestinationPath, &run.DestinationInstance,
			&run.CreatedAt, &run.CompletedAt, &run.Outcome, &run.ErrorCode, &run.OperationID,
			&mirrorInt, &scopeRootInt, &summaryStr,
		); err != nil {
			return nil, err
		}
		run.Mirror = mirrorInt == 1
		run.ScopeRoot = scopeRootInt == 1
		if summaryStr != "" && summaryStr != "{}" {
			run.Summary = json.RawMessage(summaryStr)
		}
		runs = append(runs, run)
	}
	return runs, rows.Err()
}
