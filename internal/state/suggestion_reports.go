package state

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"time"
)

const suggestionReportsSchema = `CREATE TABLE IF NOT EXISTS suggestion_reports(
	id TEXT PRIMARY KEY,
	library_path TEXT NOT NULL,
	scope_label TEXT NOT NULL DEFAULT '',
	scope_kind TEXT NOT NULL DEFAULT 'tracks',
	harness TEXT NOT NULL DEFAULT '',
	model TEXT NOT NULL DEFAULT '',
	effort TEXT NOT NULL DEFAULT '',
	thinking TEXT NOT NULL DEFAULT '',
	rules_json TEXT NOT NULL DEFAULT '{}',
	status TEXT NOT NULL CHECK(status IN ('running','completed','partial','failed','cancelled')),
	error_code TEXT NOT NULL DEFAULT '',
	error_message TEXT NOT NULL DEFAULT '',
	requested_track_ids_json TEXT NOT NULL DEFAULT '[]',
	unfinished_track_ids_json TEXT NOT NULL DEFAULT '[]',
	processed INTEGER NOT NULL DEFAULT 0,
	total INTEGER NOT NULL DEFAULT 0,
	proposal_count INTEGER NOT NULL DEFAULT 0,
	items_json TEXT NOT NULL DEFAULT '[]',
	created_at TEXT NOT NULL,
	updated_at TEXT NOT NULL,
	dismissed INTEGER NOT NULL DEFAULT 0 CHECK(dismissed IN (0,1))
) STRICT`

const suggestionReportRetention = 30 * 24 * time.Hour
const maxSuggestionReports = 200

// SuggestionReport persists an AI metadata cleanup report outside in-memory job retention.
type SuggestionReport struct {
	ID                 string          `json:"id"`
	LibraryPath        string          `json:"library_path,omitempty"`
	ScopeLabel         string          `json:"scope_label"`
	ScopeKind          string          `json:"scope_kind"`
	Harness            string          `json:"harness"`
	Model              string          `json:"model,omitempty"`
	Effort             string          `json:"effort,omitempty"`
	Thinking           string          `json:"thinking,omitempty"`
	Rules              json.RawMessage `json:"rules,omitempty"`
	Status             string          `json:"status"`
	ErrorCode          string          `json:"error_code,omitempty"`
	Error              string          `json:"error,omitempty"`
	RequestedTrackIDs  []int64         `json:"requested_track_ids"`
	UnfinishedTrackIDs []int64         `json:"unfinished_track_ids"`
	Processed          int             `json:"processed"`
	Total              int             `json:"total"`
	ProposalCount      int             `json:"proposal_count"`
	Items              json.RawMessage `json:"items"`
	CreatedAt          string          `json:"created_at"`
	UpdatedAt          string          `json:"updated_at"`
	Dismissed          bool            `json:"dismissed,omitempty"`
}

// SuggestionReportSummary lists saved cleanup reports without transferring every track item.
type SuggestionReportSummary struct {
	ID              string `json:"id"`
	ScopeLabel      string `json:"scope_label"`
	ScopeKind       string `json:"scope_kind"`
	Harness         string `json:"harness"`
	Model           string `json:"model,omitempty"`
	Status          string `json:"status"`
	ErrorCode       string `json:"error_code,omitempty"`
	Error           string `json:"error,omitempty"`
	Processed       int    `json:"processed"`
	Total           int    `json:"total"`
	ProposalCount   int    `json:"proposal_count"`
	UnfinishedCount int    `json:"unfinished_count"`
	CreatedAt       string `json:"created_at"`
	UpdatedAt       string `json:"updated_at"`
}

func (s *Store) ensureSuggestionReportsTable(ctx context.Context) error {
	if s.suggestionReportsTable.Load() {
		return nil
	}
	if _, err := s.database.ExecContext(ctx, suggestionReportsSchema); err != nil {
		return err
	}
	s.suggestionReportsTable.Store(true)
	return nil
}

// SaveSuggestionReport upserts one saved suggestion report and prunes expired reports.
func (s *Store) SaveSuggestionReport(ctx context.Context, report SuggestionReport) error {
	if err := s.ensureSuggestionReportsTable(ctx); err != nil {
		return err
	}
	if strings.TrimSpace(report.ID) == "" {
		return fmt.Errorf("suggestion report id is required")
	}
	if strings.TrimSpace(report.LibraryPath) == "" {
		return fmt.Errorf("suggestion report library path is required")
	}
	report.LibraryPath = filepath.Clean(report.LibraryPath)
	now := time.Now().UTC()
	nowText := now.Format(time.RFC3339Nano)
	if report.CreatedAt == "" {
		report.CreatedAt = nowText
	}
	report.UpdatedAt = nowText
	if report.ScopeKind == "" {
		report.ScopeKind = "tracks"
	}
	if report.Status == "" {
		report.Status = "running"
	}
	reqJSON, err := json.Marshal(nonNilInt64s(report.RequestedTrackIDs))
	if err != nil {
		return err
	}
	unfinJSON, err := json.Marshal(nonNilInt64s(report.UnfinishedTrackIDs))
	if err != nil {
		return err
	}
	rules := "{}"
	if len(report.Rules) > 0 && json.Valid(report.Rules) {
		rules = string(report.Rules)
	}
	items := "[]"
	if len(report.Items) > 0 && json.Valid(report.Items) {
		items = string(report.Items)
	}
	dismissedInt := 0
	if report.Dismissed {
		dismissedInt = 1
	}
	_, err = s.database.ExecContext(ctx,
		`INSERT INTO suggestion_reports(
			id, library_path, scope_label, scope_kind, harness, model, effort, thinking,
			rules_json, status, error_code, error_message,
			requested_track_ids_json, unfinished_track_ids_json,
			processed, total, proposal_count, items_json, created_at, updated_at, dismissed
		) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
		ON CONFLICT(id) DO UPDATE SET
			scope_label=excluded.scope_label,
			scope_kind=excluded.scope_kind,
			harness=excluded.harness,
			model=excluded.model,
			effort=excluded.effort,
			thinking=excluded.thinking,
			rules_json=excluded.rules_json,
			status=excluded.status,
			error_code=excluded.error_code,
			error_message=excluded.error_message,
			requested_track_ids_json=excluded.requested_track_ids_json,
			unfinished_track_ids_json=excluded.unfinished_track_ids_json,
			processed=excluded.processed,
			total=excluded.total,
			proposal_count=excluded.proposal_count,
			items_json=excluded.items_json,
			updated_at=excluded.updated_at,
			dismissed=excluded.dismissed`,
		report.ID, report.LibraryPath, report.ScopeLabel, report.ScopeKind,
		report.Harness, report.Model, report.Effort, report.Thinking,
		rules, report.Status, report.ErrorCode, report.Error,
		string(reqJSON), string(unfinJSON),
		report.Processed, report.Total, report.ProposalCount, items,
		report.CreatedAt, report.UpdatedAt, dismissedInt,
	)
	if err != nil {
		return err
	}
	cutoff := now.Add(-suggestionReportRetention).Format(time.RFC3339Nano)
	_, err = s.database.ExecContext(ctx,
		`DELETE FROM suggestion_reports WHERE updated_at < ? OR id NOT IN (SELECT id FROM suggestion_reports ORDER BY updated_at DESC, rowid DESC LIMIT ?)`,
		cutoff, maxSuggestionReports,
	)
	return err
}

// ListSuggestionReports returns non-dismissed saved reports for a library, newest first.
func (s *Store) ListSuggestionReports(ctx context.Context, libraryPath string, limit int) ([]SuggestionReportSummary, error) {
	if err := s.ensureSuggestionReportsTable(ctx); err != nil {
		return nil, err
	}
	if limit <= 0 || limit > maxSuggestionReports {
		limit = 50
	}
	rows, err := s.database.QueryContext(ctx,
		`SELECT id, scope_label, scope_kind, harness, model, status, error_code, error_message,
			processed, total, proposal_count, unfinished_track_ids_json, created_at, updated_at
		FROM suggestion_reports
		WHERE library_path = ? AND dismissed = 0
		ORDER BY updated_at DESC, rowid DESC
		LIMIT ?`,
		filepath.Clean(libraryPath), limit,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []SuggestionReportSummary{}
	for rows.Next() {
		var item SuggestionReportSummary
		var unfinStr string
		if err := rows.Scan(
			&item.ID, &item.ScopeLabel, &item.ScopeKind, &item.Harness, &item.Model,
			&item.Status, &item.ErrorCode, &item.Error,
			&item.Processed, &item.Total, &item.ProposalCount, &unfinStr,
			&item.CreatedAt, &item.UpdatedAt,
		); err != nil {
			return nil, err
		}
		var unfin []int64
		if json.Unmarshal([]byte(unfinStr), &unfin) == nil {
			item.UnfinishedCount = len(unfin)
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

// GetSuggestionReport reads one saved report for a library by ID.
func (s *Store) GetSuggestionReport(ctx context.Context, libraryPath, id string) (*SuggestionReport, error) {
	if err := s.ensureSuggestionReportsTable(ctx); err != nil {
		return nil, err
	}
	var report SuggestionReport
	var rulesStr, reqStr, unfinStr, itemsStr string
	var dismissedInt int
	err := s.database.QueryRowContext(ctx,
		`SELECT id, library_path, scope_label, scope_kind, harness, model, effort, thinking,
			rules_json, status, error_code, error_message,
			requested_track_ids_json, unfinished_track_ids_json,
			processed, total, proposal_count, items_json, created_at, updated_at, dismissed
		FROM suggestion_reports
		WHERE library_path = ? AND id = ?`,
		filepath.Clean(libraryPath), id,
	).Scan(
		&report.ID, &report.LibraryPath, &report.ScopeLabel, &report.ScopeKind,
		&report.Harness, &report.Model, &report.Effort, &report.Thinking,
		&rulesStr, &report.Status, &report.ErrorCode, &report.Error,
		&reqStr, &unfinStr,
		&report.Processed, &report.Total, &report.ProposalCount, &itemsStr,
		&report.CreatedAt, &report.UpdatedAt, &dismissedInt,
	)
	if err != nil {
		return nil, err
	}
	report.Dismissed = dismissedInt == 1
	if rulesStr != "" && rulesStr != "{}" {
		report.Rules = json.RawMessage(rulesStr)
	}
	report.Items = json.RawMessage(itemsStr)
	if err := json.Unmarshal([]byte(reqStr), &report.RequestedTrackIDs); err != nil {
		report.RequestedTrackIDs = []int64{}
	}
	if err := json.Unmarshal([]byte(unfinStr), &report.UnfinishedTrackIDs); err != nil {
		report.UnfinishedTrackIDs = []int64{}
	}
	return &report, nil
}

// DismissSuggestionReport hides a saved report from active report listings.
func (s *Store) DismissSuggestionReport(ctx context.Context, libraryPath, id string) error {
	if err := s.ensureSuggestionReportsTable(ctx); err != nil {
		return err
	}
	res, err := s.database.ExecContext(ctx,
		`UPDATE suggestion_reports SET dismissed = 1, updated_at = ? WHERE library_path = ? AND id = ?`,
		time.Now().UTC().Format(time.RFC3339Nano), filepath.Clean(libraryPath), id,
	)
	if err != nil {
		return err
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if affected == 0 {
		return sql.ErrNoRows
	}
	return nil
}

func nonNilInt64s(ids []int64) []int64 {
	if ids == nil {
		return []int64{}
	}
	return ids
}
