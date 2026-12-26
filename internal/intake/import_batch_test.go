package intake

import (
	"database/sql"
	"errors"
	"strings"
	"testing"

	"github.com/alexgorbatchev/engine-cli/internal/progress"
)

func TestBatchImportRefusesInvalidOrUnavailableSelections(t *testing.T) {
	s, _ := queueFixture(t)
	ctx := t.Context()
	for _, tc := range []struct {
		name string
		opts BatchImportOptions
	}{
		{"empty", BatchImportOptions{}},
		{"too many", BatchImportOptions{IDs: make([]int64, MaxImportItems+1)}},
		{"zero ID", BatchImportOptions{IDs: []int64{0}}},
		{"duplicate", BatchImportOptions{IDs: []int64{2, 2}}},
		{"blank playlist", BatchImportOptions{IDs: []int64{1}, NewPlaylist: " "}},
		{"two destinations", BatchImportOptions{ImportOptions: ImportOptions{ToPlaylist: "existing"}, IDs: []int64{1}, NewPlaylist: "new"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if review, err := s.ReviewBatchImport(ctx, nil, tc.opts); review != nil || progress.ErrorCode(err) != "intake_selection_invalid" {
				t.Fatalf("review %v, error %v", review, err)
			}
		})
	}
	opts := BatchImportOptions{IDs: []int64{1}}
	if review, err := s.ReviewBatchImport(ctx, nil, opts); review != nil || !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("missing item: %v, %v", review, err)
	}
	if receipt, err := s.ApplyBatchImport(ctx, nil, opts); receipt != nil || err == nil || !strings.Contains(err.Error(), "requires collection history") {
		t.Fatalf("unprotected import: %v, %v", receipt, err)
	}
	if err := s.Pause(ctx); err != nil {
		t.Fatal(err)
	}
	if review, err := s.ReviewBatchImport(ctx, nil, opts); review != nil || progress.ErrorCode(err) != "intake_paused" {
		t.Fatalf("paused review: %v, %v", review, err)
	}
}
