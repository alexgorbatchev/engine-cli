package smartlist

import (
	"context"
	"database/sql"
	"strings"

	"github.com/alexgorbatchev/engine-cli/internal/db"
)

type PreviewOptions struct {
	UUID     string `json:"uuid"`
	Revision string `json:"revision"`
	Document
}

type PreviewTrack struct {
	ID     int64    `json:"id"`
	Title  string   `json:"title"`
	Artist string   `json:"artist"`
	BPM    *float64 `json:"bpm"`
	Key    *int64   `json:"key"`
}

type RulePreview struct {
	TrackCount   int64          `json:"track_count"`
	TotalSeconds int64          `json:"total_seconds"`
	LibraryCount int64          `json:"library_count"`
	RuleCounts   []int64        `json:"rule_counts"`
	Sample       []PreviewTrack `json:"sample"`
}

// Preview evaluates the rules a save would keep. Counts and sample share one
// read-only database snapshot. Rule counts accumulate in editor order.
func Preview(ctx context.Context, d *sql.DB, libraryFolder string, opts PreviewOptions) (*RulePreview, error) {
	tx, err := d.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	doc, err := previewDocument(ctx, tx, opts)
	if err != nil {
		return nil, err
	}
	result := &RulePreview{RuleCounts: make([]int64, len(doc.Rules)), Sample: []PreviewTrack{}}
	columns := []string{"COUNT(*)"}
	targets := []any{&result.LibraryCount}
	var parameters []any
	var where string
	var matchParameters []any
	stems := stemObservation(libraryFolder)
	for i := range doc.Rules {
		prefix := doc
		prefix.Rules = doc.Rules[:i+1]
		where, matchParameters, err = compileRules(prefix, stems)
		if err != nil {
			return nil, err
		}
		columns = append(columns, "COUNT(*) FILTER (WHERE "+where+")")
		parameters = append(parameters, matchParameters...)
		targets = append(targets, &result.RuleCounts[i])
	}
	columns = append(columns, "COALESCE(SUM(MAX(length, 0)) FILTER (WHERE "+where+"), 0)")
	parameters = append(parameters, matchParameters...)
	targets = append(targets, &result.TotalSeconds)
	if err := tx.QueryRowContext(ctx, "SELECT "+strings.Join(columns, ", ")+" FROM Track", parameters...).Scan(targets...); err != nil {
		return nil, err
	}
	result.TrackCount = result.RuleCounts[len(result.RuleCounts)-1]
	rows, err := tx.QueryContext(ctx, `SELECT id, COALESCE(NULLIF(title, ''), filename, ''),
		COALESCE(artist, ''), COALESCE(bpmAnalyzed, bpm), key FROM Track WHERE `+where+" ORDER BY id LIMIT 20", matchParameters...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var track PreviewTrack
		if err := rows.Scan(&track.ID, &track.Title, &track.Artist, &track.BPM, &track.Key); err != nil {
			return nil, err
		}
		result.Sample = append(result.Sample, track)
	}
	return result, rows.Err()
}

func previewDocument(ctx context.Context, d db.Reader, opts PreviewOptions) (storedDocument, error) {
	if opts.UUID == "" {
		return encode(opts.Document)
	}
	name, raw, err := read(ctx, d, opts.UUID)
	if err != nil {
		return storedDocument{}, err
	}
	hasDraft := opts.Match != "" || opts.Rules != nil
	if (hasDraft || opts.Revision != "") && opts.Revision != revision(name, raw) {
		return storedDocument{}, failure("smartlist_changed")
	}
	if hasDraft {
		raw, err = updatedRules(raw, opts.Document)
		if err != nil {
			return storedDocument{}, err
		}
	}
	_, doc, err := parse(raw, "UTC")
	if err != nil {
		return doc, failure("smartlist_rules_unsupported")
	}
	return doc, nil
}
