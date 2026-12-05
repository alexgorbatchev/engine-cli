package track

import (
	"context"
	"database/sql"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/alexgorbatchev/engine-cli/internal/db"
)

// MaxGenreMergeValues bounds the number of exact values in a merge request.
const MaxGenreMergeValues = 128

// GenreMergeOptions replaces complete, case-sensitive genre values across one library.
type GenreMergeOptions struct {
	Values    []string `json:"values"`
	Canonical string   `json:"canonical"`
	DryRun    bool     `json:"dry_run"`
	PlanToken string   `json:"plan_token"`
}

func (o GenreMergeOptions) Validate() error {
	if len(o.Values) == 0 || len(o.Values) > MaxGenreMergeValues {
		return fmt.Errorf("choose between 1 and %d genres to merge", MaxGenreMergeValues)
	}
	if !validGenreText(o.Canonical) {
		return fmt.Errorf("supply a nonempty canonical genre")
	}
	seen := map[string]bool{o.Canonical: true}
	for _, value := range o.Values {
		if !validGenreText(value) || seen[value] {
			return fmt.Errorf("choose distinct, nonempty source genres that differ from the canonical value")
		}
		seen[value] = true
	}
	return nil
}

func validGenreText(value string) bool {
	return len(value) <= 65536 && utf8.ValidString(value) && strings.TrimSpace(value) != ""
}

func (o GenreMergeOptions) transformation() (metadataTransform, error) {
	if err := o.Validate(); err != nil {
		return metadataTransform{}, err
	}
	o.Values = slices.Clone(o.Values)
	slices.Sort(o.Values)
	o.DryRun, o.PlanToken = false, ""
	return metadataTransform{
		Fields: []string{"genre"}, Options: o, Select: o.selectTracks,
		Replace: func(_ context.Context, _ string, remaining int) (string, error) {
			if len(o.Canonical) > remaining {
				return "", transformTooLarge()
			}
			return o.Canonical, nil
		},
	}, nil
}

func (o GenreMergeOptions) selectTracks(ctx context.Context, q db.Querier) ([]int64, error) {
	marks := make([]string, len(o.Values))
	args := make([]any, len(o.Values))
	for i, value := range o.Values {
		marks[i], args[i] = "?", value
	}
	rows, err := q.QueryContext(ctx, "SELECT id FROM Track WHERE genre COLLATE BINARY IN ("+strings.Join(marks, ",")+") ORDER BY id", args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		// Charge per-row review and snapshot overhead even if most metadata is empty.
		if len(ids) >= transformBatchBytes/256 {
			return nil, transformTooLarge()
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

func PreviewGenreMerge(ctx context.Context, d *sql.DB, opts GenreMergeOptions) (*MetadataTransformPlan, error) {
	t, err := opts.transformation()
	if err != nil {
		return nil, err
	}
	return t.preview(ctx, d)
}

func CheckGenreMerge(ctx context.Context, d *sql.DB, opts GenreMergeOptions) (*MetadataTransformPlan, error) {
	plan, err := PreviewGenreMerge(ctx, d, opts)
	if err != nil {
		return nil, err
	}
	return plan, checkTransformPlan(plan, opts.PlanToken)
}

func ApplyGenreMerge(ctx context.Context, d *sql.DB, opts GenreMergeOptions) (*MetadataTransformResult, error) {
	t, err := opts.transformation()
	if err != nil {
		return nil, err
	}
	return t.apply(ctx, d, opts.PlanToken)
}
