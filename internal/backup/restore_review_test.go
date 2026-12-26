package backup

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/alexgorbatchev/engine-cli/internal/db"
	"github.com/alexgorbatchev/engine-cli/internal/history"
	"github.com/alexgorbatchev/engine-cli/internal/progress"
	"github.com/alexgorbatchev/engine-cli/internal/tags"
)

func TestRestoreReviewBindsRenamedSnapshotAndLaterChanges(t *testing.T) {
	ctx := t.Context()
	lib, out := createDummyEngineLibrary(t), t.TempDir()
	info, err := CreateBackupWith(ctx, lib, out, Options{Label: "  Before set  ", Reason: "collection edit", Kind: KindAutomatic})
	if err != nil {
		t.Fatal(err)
	}
	renamed := filepath.Join(out, "external-copy")
	if err := os.Rename(info.Path, renamed); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(renamed, "Artwork", "ignored-folder"), 0755); err != nil {
		t.Fatal(err)
	}
	keep := filepath.Join(lib, "Artwork", "newer.jpg")
	if err := os.WriteFile(keep, []byte("newer artwork"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := tags.EditCategory(ctx, lib, tags.Edit{Name: "Energy", Revision: tagRevision(t, lib)}); err != nil {
		t.Fatal(err)
	}
	entry, err := history.Run(ctx, lib, "test.collection.edit", history.ScopeCollection, nil, func(ctx context.Context) error {
		d, err := db.Open(filepath.Join(lib, "Database2", "m.db"))
		if err != nil {
			return err
		}
		defer d.Close()
		_, err = d.ExecContext(ctx, "UPDATE fixture SET value = 'after backup'")
		return err
	})
	if err != nil || entry == nil {
		t.Fatalf("recording collection edit: %+v, %v", entry, err)
	}
	review, err := ReviewRestore(ctx, renamed, lib)
	if err != nil {
		t.Fatal(err)
	}
	if review.Backup.Name != "external-copy" || review.Backup.Label != "Before set" || review.Backup.Kind != KindAutomatic || review.Backup.Reason != info.Reason || !review.Backup.Timestamp.Equal(info.Timestamp) {
		t.Fatalf("renamed backup lost metadata: %+v", review.Backup)
	}
	if review.Contents.Databases != 3 || review.Contents.ArtworkFiles != 1 || review.KeepsArtwork != 1 ||
		!slices.Equal(review.RemovesStores, []string{"tags"}) || !review.Undoable || !review.AudioUnchanged {
		t.Fatalf("wrong restore impact: %+v", review)
	}
	if !slices.ContainsFunc(review.RollsBack, func(row history.ReviewRecord) bool { return row.ID == entry.ID }) {
		t.Fatalf("later edit missing from restore review: %+v", review.RollsBack)
	}
	if err := CheckRestorePlan(ctx, renamed, lib, review.PlanToken); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(renamed, "Artwork", "sample_art.jpg"), []byte("changed snapshot artwork"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := CheckRestorePlan(ctx, renamed, lib, review.PlanToken); progress.ErrorCode(err) != RestorePlanStaleCode {
		t.Fatalf("changed snapshot still accepted: %v", err)
	}

	if err := os.WriteFile(filepath.Join(renamed, metadataName), []byte("{bad json"), 0600); err != nil {
		t.Fatal(err)
	}
	mtime := time.Date(2024, 6, 4, 12, 30, 0, 0, time.UTC)
	if err := os.Chtimes(renamed, mtime, mtime); err != nil {
		t.Fatal(err)
	}
	fallback, err := ReviewRestore(ctx, renamed, lib)
	if err != nil || !fallback.Backup.Timestamp.Equal(mtime) || fallback.Backup.Label != "" {
		t.Fatalf("legacy metadata fallback = %+v, %v", fallback, err)
	}
}

func TestRestoreReviewRejectsUnavailableSnapshots(t *testing.T) {
	ctx := t.Context()
	lib, base := t.TempDir(), t.TempDir()
	for _, dir := range []string{filepath.Join(base, "missing"), base} {
		if err := CheckRestorePlan(ctx, dir, lib, "old review"); progress.ErrorCode(err) != "backup_unavailable" {
			t.Fatalf("restore allowed for %q: %v", dir, err)
		}
	}
	if review, err := ReviewRestore(ctx, "", lib); review != nil || err == nil {
		t.Fatalf("empty backup path accepted: %+v, %v", review, err)
	}
	if _, err := CreateBackupWith(ctx, lib, base, Options{Label: strings.Repeat("é", 121)}); err == nil {
		t.Fatal("overlong Unicode label accepted")
	}
	if _, err := CreateBackupWith(ctx, lib, base, Options{Label: "two\nlines"}); err == nil {
		t.Fatal("multiline label accepted")
	}
	if entries, err := os.ReadDir(base); err != nil || len(entries) != 0 {
		t.Fatalf("invalid label published a snapshot: %v, %v", entries, err)
	}
}

func TestBackupReportUsesLegacyFolderTimeAndLinksAutomaticHistory(t *testing.T) {
	lib, out := createDummyEngineLibrary(t), t.TempDir()
	ctx := t.Context()
	info, err := CreateBackupWith(ctx, lib, out, Options{Kind: KindAutomatic})
	if err != nil {
		t.Fatal(err)
	}
	entry, err := history.Run(ctx, lib, "test.collection.edit", history.ScopeCollection, nil, func(ctx context.Context) error {
		return os.WriteFile(filepath.Join(lib, "Artwork", "new.jpg"), []byte("history-owned artwork"), 0600)
	})
	if err != nil || entry == nil {
		t.Fatalf("recording collection edit: %+v, %v", entry, err)
	}
	legacy := filepath.Join(out, "backup_unparseable")
	if err := os.Mkdir(legacy, 0755); err != nil {
		t.Fatal(err)
	}
	mtime := time.Date(2023, 4, 5, 6, 7, 8, 0, time.UTC)
	if err := os.Chtimes(legacy, mtime, mtime); err != nil {
		t.Fatal(err)
	}
	report, err := ListReport(lib, out)
	if err != nil || len(report.Backups) != 2 {
		t.Fatalf("report = %+v, %v", report, err)
	}
	if report.Backups[0].Name != info.Name || report.Backups[0].Precedes != entry.ID ||
		report.Backups[1].Name != "backup_unparseable" || !report.Backups[1].Timestamp.Equal(mtime) || report.Backups[1].Readable {
		t.Fatalf("wrong timeline: %+v", report.Backups)
	}
	empty, err := ListReport(lib, t.TempDir())
	if err != nil || empty.Backups == nil || len(empty.Backups) != 0 {
		t.Fatalf("empty timeline = %+v, %v", empty, err)
	}
}

func TestRestoreReviewReportsStoredTagsAndRefusesDamagedCompanions(t *testing.T) {
	lib, out := createDummyEngineLibrary(t), t.TempDir()
	ctx := t.Context()
	if _, err := tags.EditCategory(ctx, lib, tags.Edit{Name: "Energy", Revision: tagRevision(t, lib)}); err != nil {
		t.Fatal(err)
	}
	info, err := CreateBackupWith(ctx, lib, out, Options{})
	if err != nil {
		t.Fatal(err)
	}
	review, err := ReviewRestore(ctx, info.Path, lib)
	if err != nil || review.Backup.Kind != KindManual || !slices.Equal(review.Contents.Stores, []string{"tags"}) || len(review.RemovesStores) != 0 {
		t.Fatalf("tagged backup review = %+v, %v", review, err)
	}

	manifest := filepath.Join(info.Path, companionFolder, companionManifest)
	if err := os.WriteFile(manifest, []byte("malformed"), 0600); err != nil {
		t.Fatal(err)
	}
	if review, err := ReviewRestore(ctx, info.Path, lib); review != nil || err == nil {
		t.Fatalf("damaged manifest accepted: %+v, %v", review, err)
	}
	if report, err := ListReport(lib, manifest); report != nil || err == nil {
		t.Fatalf("non-directory listing = %+v, %v", report, err)
	}
}
