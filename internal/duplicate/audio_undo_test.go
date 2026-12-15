package duplicate

import (
	"context"
	"reflect"
	"slices"
	"testing"

	"github.com/alexgorbatchev/engine-cli/internal/fingerprint"
	"github.com/alexgorbatchev/engine-cli/internal/history"
	"github.com/alexgorbatchev/engine-cli/internal/undocoverage"
)

// A fingerprint scan stores fingerprints by audio content and keeps the ones it
// already had, so its stated coverage, and its Undo, cover only what it added.
func TestFingerprintScanUndoRemovesOnlyAddedFingerprints(t *testing.T) {
	d := library(t)
	seed(t, d)
	lib := t.TempDir()
	fakeFingerprintTools(t, lib)
	ctx := context.Background()
	scan := func(ids ...int64) (*AudioReport, string) {
		t.Helper()
		var report *AudioReport
		entry, err := history.Run(ctx, lib, "track.duplicate.scan", history.ScopeFiles, nil, func(ctx context.Context) error {
			var err error
			report, err = AudioGroups(ctx, d, lib, AudioOptions{IDs: ids, Generate: true})
			return err
		})
		if err != nil || entry == nil {
			t.Fatalf("scan %v: entry %+v error %v", ids, entry, err)
		}
		return report, entry.ID
	}
	stored := func() []string {
		t.Helper()
		index, err := fingerprint.Load(lib)
		if err != nil {
			t.Fatal(err)
		}
		hashes := make([]string, 0, len(index))
		for hash := range index {
			hashes = append(hashes, hash)
		}
		slices.Sort(hashes)
		return hashes
	}

	first, _ := scan(1)
	if want := undocoverage.Of(undocoverage.RemovesAdded(1, undocoverage.UnitFingerprint)); !reflect.DeepEqual(*first.UndoCoverage, want) {
		t.Fatalf("first scan coverage = %+v, want %+v", *first.UndoCoverage, want)
	}
	kept := stored()

	second, id := scan(1, 2)
	if !second.Items[0].Cached || second.Items[1].Cached {
		t.Fatalf("second scan items = %+v", second.Items)
	}
	if want := undocoverage.Of(undocoverage.RemovesAdded(1, undocoverage.UnitFingerprint)); !reflect.DeepEqual(*second.UndoCoverage, want) {
		t.Fatalf("second scan coverage = %+v, want %+v", *second.UndoCoverage, want)
	}
	if len(stored()) != 2 {
		t.Fatalf("second scan stored %v", stored())
	}

	if _, err := history.Undo(ctx, lib, id, history.UndoOptions{}); err != nil {
		t.Fatal(err)
	}
	if got := stored(); !slices.Equal(got, kept) {
		t.Fatalf("undo kept %v, want only the first scan's %v", got, kept)
	}

	// A scan that finds every fingerprint already stored changes nothing.
	cached, err := AudioGroups(ctx, d, lib, AudioOptions{IDs: []int64{1}, Generate: true})
	if err != nil || !reflect.DeepEqual(*cached.UndoCoverage, undocoverage.None()) {
		t.Fatalf("cached scan coverage = %+v, error %v", cached.UndoCoverage, err)
	}
	// A read that does not generate fingerprints states no coverage.
	if read, err := AudioGroups(ctx, d, lib, AudioOptions{IDs: []int64{1}}); err != nil || read.UndoCoverage != nil {
		t.Fatalf("read coverage = %+v, error %v", read.UndoCoverage, err)
	}
}
