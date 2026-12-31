package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/alexgorbatchev/engine-cli/internal/agent"
	"github.com/alexgorbatchev/engine-cli/internal/artwork"
	"github.com/alexgorbatchev/engine-cli/internal/backup"
	"github.com/alexgorbatchev/engine-cli/internal/db"
	"github.com/alexgorbatchev/engine-cli/internal/progress"
	"github.com/alexgorbatchev/engine-cli/internal/sync"
	"github.com/alexgorbatchev/engine-cli/internal/verify"
	"github.com/spf13/cobra"
)

func newLibraryCommand() *cobra.Command {
	libCmd := &cobra.Command{
		Use:     "library",
		Aliases: []string{"lib", "db"},
		Short:   "Manage, audit, synchronize, and back up Engine DJ databases",
		Long: `Manage, audit, synchronize, and back up Engine DJ databases and library files.

  - Use 'engine-cli library verify' to audit database integrity and missing files.
  - Use 'engine-cli library refresh' to synchronize on-disk metadata tags with database.
  - Use 'engine-cli library backup [path]' to create or list backup snapshots.
  - Use 'engine-cli library restore <path>' to restore from a backup snapshot.
  - Use 'engine-cli library prune' to delete orphaned artwork rows, cache files and data left by removed tracks.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			return cmd.Help()
		},
	}

	libCmd.AddCommand(newLibraryVerifyCommand())
	libCmd.AddCommand(newLibraryDiscoverCommand())
	libCmd.AddCommand(acquisitionCommand("library.create", "create <path>", "Create a new Engine library at this path", "path", nil))
	addLibraryLifecycleCommands(libCmd)
	libCmd.AddCommand(newLibraryRegisterCommand(), newLibraryEntitiesCommand())
	libCmd.AddCommand(newLibraryRefreshCommand())
	libCmd.AddCommand(newLibraryTransferCommand())
	libCmd.AddCommand(newLibraryBackupCommand())
	libCmd.AddCommand(newLibraryRestoreCommand())
	libCmd.AddCommand(newLibraryPruneCommand())
	libCmd.AddCommand(newHistoryCommand())
	libCmd.AddCommand(newUndoCommand())
	libCmd.AddCommand(newSmartlistRepairCommand())
	libCmd.AddCommand(newTagCopiesCommand())
	libCmd.AddCommand(newLibraryFixtureCommand())

	return libCmd
}

func newLibraryVerifyCommand() *cobra.Command {
	var jsonOutput bool

	cmd := &cobra.Command{
		Use:   "verify",
		Short: "Check your library for missing songs, broken links, and empty playlists",
		Long: `Perform a read-only audit of your Engine DJ collection to find missing audio files, file size mismatches, broken playlist links, and missing album artwork.

Outputs a clear plain text summary by default or JSON when --json is passed.
If any collection or playlist check cannot finish, the command fails without a report.
Retry the check; if it still fails, inspect the library in Engine DJ before making changes.`,
		Example: `  engine-cli library verify
  engine-cli -l "/Volumes/DJ_USB/Engine Library" library verify
  engine-cli library verify --json`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) (err error) {
			var result []byte
			defer func() { err = errors.Join(err, writeLibraryResult(cmd, result)) }()
			dbPath := filepath.Join(libDirFlag, "Database2", "m.db")
			database, err := db.Open(dbPath, true)
			if err != nil {
				return err
			}
			defer database.Close()

			report, err := verify.VerifyLibrary(cmd.Context(), database, libDirFlag)
			if err != nil {
				return err
			}

			if jsonOutput {
				encoder := json.NewEncoder(cmd.OutOrStdout())
				encoder.SetIndent("", "  ")
				if err := encoder.Encode(report); err != nil {
					return fmt.Errorf("writing JSON verification report: %w", err)
				}
				return nil
			}

			statusStr := "healthy"
			if !report.IsHealthy {
				statusStr = "issues_detected"
			}

			if agent.IsAgentMode() {
				result = fmt.Appendf(result, "total_tracks: %d\n", report.TotalTracks)
				result = fmt.Appendf(result, "missing_files: %d\n", report.MissingOnDiskCount)
				result = fmt.Appendf(result, "files_on_unmounted_volumes: %d\n", report.NotMountedCount)
				result = fmt.Appendf(result, "unreadable_files: %d\n", report.UnreadableCount)
				result = fmt.Appendf(result, "corrupt_sizes: %d\n", report.BytesMismatchCount)
				result = fmt.Appendf(result, "broken_entities: %d\n", report.OrphanedCount)
				result = fmt.Appendf(result, "missing_artwork: %d\n", report.MissingArtCount)
				result = fmt.Appendf(result, "empty_playlists: %d\n", report.EmptyPlaylistCount)
				result = fmt.Appendf(result, "status: %s\n", statusStr)
				return nil
			}

			result = fmt.Appendln(result, "Library Verification Report")
			result = fmt.Appendf(result, "  Total Tracks Audited:   %d\n", report.TotalTracks)
			result = fmt.Appendf(result, "  Missing Audio Files:    %d\n", report.MissingOnDiskCount)
			result = fmt.Appendf(result, "  On Unmounted Volumes:   %d\n", report.NotMountedCount)
			result = fmt.Appendf(result, "  Unreadable Audio Files: %d\n", report.UnreadableCount)
			result = fmt.Appendf(result, "  Size Mismatches:        %d\n", report.BytesMismatchCount)
			result = fmt.Appendf(result, "  Broken Playlist Links:  %d\n", report.OrphanedCount)
			result = fmt.Appendf(result, "  Missing Album Covers:   %d\n", report.MissingArtCount)
			result = fmt.Appendf(result, "  Empty Playlists:        %d\n", report.EmptyPlaylistCount)
			result = fmt.Appendf(result, "  Overall Health Status:  %s\n", statusStr)

			if len(report.Issues) > 0 {
				result = fmt.Appendln(result, "\nDetected Issues:")
				for _, iss := range report.Issues {
					result = fmt.Appendf(result, "  [%s] %s\n", iss.Type, iss.Description)
				}
			}

			return nil
		},
	}

	cmd.Flags().BoolVar(&jsonOutput, "json", false, "Output verification report in JSON format")

	return cmd
}

func newLibraryRefreshCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "refresh",
		Short: "Update song information in Engine DJ from audio files on disk",
		Long: `Scan your audio files and update song titles, artists, BPM, and file sizes in your Engine DJ collection if you modified them outside Engine DJ. Also finds and lists any new songs on disk that are not yet added to your collection.

Automatically saves a safety backup of your library before making changes unless --no-backup is specified.`,
		Example: `  engine-cli library refresh
  engine-cli -l "/Volumes/DJ_USB/Engine Library" library refresh
  engine-cli --no-backup library refresh`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) (err error) {
			var result []byte
			defer func() { err = errors.Join(err, writeLibraryResult(cmd, result)) }()
			bkInfo, err := backup.AutoBackupIfNeeded(cmd.Context(), libDirFlag, noBackupFlag)
			if err != nil {
				return fmt.Errorf("automatic backup before sync: %w", err)
			}
			if bkInfo != nil {
				if agent.IsAgentMode() {
					if _, err := fmt.Fprintf(cmd.ErrOrStderr(), "backup_snapshot: %s\n", bkInfo.Path); err != nil {
						return err
					}
				} else {
					if _, err := fmt.Fprintf(cmd.ErrOrStderr(), "Created automated backup snapshot at %s\n", bkInfo.Path); err != nil {
						return err
					}
				}
			}

			dbPath := filepath.Join(libDirFlag, "Database2", "m.db")
			database, err := db.Open(dbPath)
			if err != nil {
				return err
			}
			defer database.Close()

			if !agent.IsAgentMode() {
				if _, err := fmt.Fprintln(cmd.ErrOrStderr(), "Scanning on-disk audio files and synchronizing tags with database..."); err != nil {
					return err
				}
			}
			report, refreshErr := sync.SyncLibrary(cmd.Context(), database, libDirFlag)
			if report == nil {
				return refreshErr
			}

			if agent.IsAgentMode() {
				if refreshErr != nil {
					result = fmt.Appendln(result, "status: incomplete")
					result = fmt.Appendf(result, "error_code: %s\n", progress.ErrorCode(refreshErr))
				} else {
					result = fmt.Appendln(result, "status: complete")
				}
				result = fmt.Appendf(result, "total_tracks: %d\n", report.TotalDBTracks)
				result = fmt.Appendf(result, "updated_records: %d\n", report.UpdatedCount)
				result = fmt.Appendf(result, "missing_files: %d\n", report.MissingCount)
				result = fmt.Appendf(result, "unindexed_files: %d\n", report.UnindexedCount)
				for _, p := range report.UnindexedPaths {
					result = fmt.Appendf(result, "unindexed: %s\n", p)
				}
				return refreshErr
			}

			if refreshErr != nil {
				result = fmt.Appendln(result, "Refresh stopped before completion. Review the partial counts below; use library undo to revert saved updates.")
			} else {
				result = fmt.Appendln(result, "Library Sync Complete!")
			}
			result = fmt.Appendf(result, "  Total Tracks in DB:   %d\n", report.TotalDBTracks)
			result = fmt.Appendf(result, "  Updated Records:      %d\n", report.UpdatedCount)
			result = fmt.Appendf(result, "  Missing Files:        %d\n", report.MissingCount)
			result = fmt.Appendf(result, "  Unindexed Disk Files: %d\n", report.UnindexedCount)

			if len(report.UnindexedPaths) > 0 {
				result = fmt.Appendln(result, "\nUnindexed audio files found on disk:")
				for idx, p := range report.UnindexedPaths {
					if idx < 15 {
						result = fmt.Appendf(result, "  - %s\n", p)
					}
				}
				if len(report.UnindexedPaths) > 15 {
					result = fmt.Appendf(result, "  ... and %d more files\n", len(report.UnindexedPaths)-15)
				}
			}

			return refreshErr
		},
	}
}

func newLibraryBackupCommand() *cobra.Command {
	var listBackups bool
	var outDirFlag, label, reason string

	cmd := &cobra.Command{
		Use:   "backup [path]",
		Short: "Create a safety backup snapshot of your Engine DJ library",
		Long: `Create a timestamped backup snapshot of your Engine DJ SQLite databases (Database2/m.db, p.db) and Artwork/ thumbnail cache.

Includes committed changes even while databases are open. Each database is captured independently.
Close Engine DJ if you need matching state across all database files and artwork.

By default, backups are saved in <lib-dir>/.engine-cli/backups, or to an optional [path] specified as an argument or via -o.`,
		Example: `  engine-cli library backup
  engine-cli library backup "/Volumes/BackupDrive/EngineBackups"
  engine-cli library backup --list`,
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) (err error) {
			var result []byte
			defer func() { err = errors.Join(err, writeLibraryResult(cmd, result)) }()
			destDir := outDirFlag
			if len(args) > 0 && args[0] != "" {
				destDir = args[0]
			}
			if destDir == "" {
				var err error
				destDir, err = backup.GetDefaultBackupDir(libDirFlag)
				if err != nil {
					return err
				}
			}

			if listBackups {
				backups, err := backup.ListBackups(libDirFlag, destDir)
				if err != nil {
					return err
				}
				if len(backups) == 0 {
					if agent.IsAgentMode() {
						result = fmt.Appendln(result, "count: 0")
						return nil
					}
					result = fmt.Appendf(result, "No backups found in %s\n", destDir)
					return nil
				}

				if agent.IsAgentMode() {
					result = fmt.Appendf(result, "count: %d\n", len(backups))
					for _, b := range backups {
						result = fmt.Appendf(result, "backup: %s | timestamp: %s | size_bytes: %d | kind: %s | label: %s\n", b.Path, b.Timestamp.Format("2006-01-02T15:04:05Z"), b.SizeBytes, b.Kind, b.Label)
					}
					return nil
				}

				result = fmt.Appendf(result, "Available Backups in %s:\n", destDir)
				for _, b := range backups {
					name := b.Label
					if name == "" {
						name = b.Kind
					}
					result = fmt.Appendf(result, "  - %s (%s, %d bytes) %s\n", b.Path, b.Timestamp.Format("2006-01-02 15:04:05"), b.SizeBytes, name)
				}
				return nil
			}

			if !agent.IsAgentMode() {
				if _, err := fmt.Fprintf(cmd.ErrOrStderr(), "Creating backup snapshot from %s...\n", libDirFlag); err != nil {
					return err
				}
			}
			info, err := backup.CreateBackupWith(cmd.Context(), libDirFlag, destDir, backup.Options{Label: label, Reason: reason, Kind: backup.KindManual})
			if err != nil {
				return err
			}

			if agent.IsAgentMode() {
				result = fmt.Appendln(result, "status: success")
				result = fmt.Appendf(result, "path: %s\n", info.Path)
				result = fmt.Appendf(result, "size_bytes: %d\n", info.SizeBytes)
				result = fmt.Appendf(result, "db_files: %d\n", info.DBFiles)
				result = fmt.Appendf(result, "art_files: %d\n", info.ArtFiles)
				return nil
			}

			result = fmt.Appendln(result, "Backup Created Successfully!")
			result = fmt.Appendf(result, "  Snapshot Location: %s\n", info.Path)
			result = fmt.Appendf(result, "  Total Size:        %d bytes\n", info.SizeBytes)
			result = fmt.Appendf(result, "  Database Files:    %d\n", info.DBFiles)
			result = fmt.Appendf(result, "  Artwork Files:     %d\n", info.ArtFiles)

			return nil
		},
	}

	cmd.Flags().BoolVar(&listBackups, "list", false, "List available backup snapshots without creating a new backup")
	cmd.Flags().StringVar(&label, "label", "", "Name for this backup, such as \"Before cleanup\"")
	cmd.Flags().StringVar(&reason, "reason", "", "Why this backup was made")
	cmd.Flags().StringVarP(&outDirFlag, "out-dir", "o", "", "Destination directory for backup snapshots (default: <lib-dir>/.engine-cli/backups)")

	return cmd
}

func newLibraryRestoreCommand() *cobra.Command {
	var dryRun bool
	var planToken string
	c := &cobra.Command{
		Use:   "restore <path>",
		Short: "Restore your Engine DJ library from a previous backup snapshot",
		Long: `Restore your Engine DJ SQLite databases and Artwork/ cache from a previous backup snapshot directory.

Close Engine DJ before restoring.

Use --dry-run to review the restore first: what the backup holds, the later changes it rolls back, the newer
artwork it keeps, the companion stores it removes and a plan token. Apply with --plan-token to refuse a backup
or library that changed since the review. Restore never changes audio files.

Arguments:
  <path>   The full path to the backup snapshot folder. Use 'engine-cli library backup --list' to find snapshots.`,
		Example: `  engine-cli library restore <lib-dir>/.engine-cli/backups/backup-2026-08-23T20-30-00Z
  engine-cli -l "/Volumes/DJ_USB/Engine Library" library restore "/Backups/backup-2026-08-23T20-30-00Z"`,
		Args: cobra.ExactArgs(1),
		// The plan check takes the locks that the restore's history entry holds, so it runs before RunE. A stale plan
		// is refused before the automatic backup.
		PreRunE: func(cmd *cobra.Command, args []string) error {
			if planToken == "" {
				return nil
			}
			if dryRun {
				return fmt.Errorf("--plan-token applies a reviewed restore; --dry-run returns a new one")
			}
			return backup.CheckRestorePlan(cmd.Context(), args[0], libDirFlag, planToken)
		},
		RunE: func(cmd *cobra.Command, args []string) (err error) {
			var result []byte
			defer func() { err = errors.Join(err, writeLibraryResult(cmd, result)) }()
			snapshotPath := args[0]
			if dryRun {
				review, err := backup.ReviewRestore(cmd.Context(), snapshotPath, libDirFlag)
				if err != nil {
					return err
				}
				result = fmt.Appendf(result, "backup: %s\nlabel: %s\ndatabases: %d\nartwork_files: %d\nrolls_back: %d\nkeeps_artwork: %d\nremoves_stores: %s\naudio_unchanged: true\nplan_token: %s\ndry_run: true\n",
					review.Backup.Path, review.Backup.Label, review.Contents.Databases, review.Contents.ArtworkFiles, len(review.RollsBack), review.KeepsArtwork, strings.Join(review.RemovesStores, ","), review.PlanToken)
				return nil
			}
			bkInfo, err := backup.AutoBackupIfNeeded(cmd.Context(), libDirFlag, noBackupFlag)
			if err != nil {
				return fmt.Errorf("automatic safety backup before restore: %w", err)
			}
			if bkInfo != nil {
				if agent.IsAgentMode() {
					if _, err := fmt.Fprintf(cmd.ErrOrStderr(), "safety_backup: %s\n", bkInfo.Path); err != nil {
						return err
					}
				} else {
					if _, err := fmt.Fprintf(cmd.ErrOrStderr(), "Saved pre-restore safety backup to %s\n", bkInfo.Path); err != nil {
						return err
					}
				}
			}

			if !agent.IsAgentMode() {
				if _, err := fmt.Fprintf(cmd.ErrOrStderr(), "Restoring library from %s to %s...\n", snapshotPath, libDirFlag); err != nil {
					return err
				}
			}

			err = backup.RestoreBackup(cmd.Context(), snapshotPath, libDirFlag)
			if err != nil {
				return err
			}

			if agent.IsAgentMode() {
				result = fmt.Appendln(result, "status: success")
				result = fmt.Appendf(result, "restored_from: %s\n", snapshotPath)
				result = fmt.Appendf(result, "target_dir: %s\n", libDirFlag)
				return nil
			}

			result = fmt.Appendln(result, "Library Restored Successfully!")
			result = fmt.Appendf(result, "  Restored From: %s\n", snapshotPath)
			result = fmt.Appendf(result, "  Target Library: %s\n", libDirFlag)

			return nil
		},
	}
	c.Flags().BoolVar(&dryRun, "dry-run", false, "Review what the restore rolls back, keeps and removes without changing the library")
	c.Flags().StringVar(&planToken, "plan-token", "", "Restore only if the backup and library still match the dry run that returned this token")
	return c
}

func newLibraryPruneCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "prune",
		Short: "Clean up unused cover art and data left by removed tracks",
		Long: `Scan your collection to find and delete old, unneeded cover art records and cached thumbnail files that are no longer used by any songs in your library. Also deletes performance data and prepare list
entries left behind by tracks that no longer exist.

Automatically saves a safety backup of your library before applying changes unless --no-backup is specified.`,
		Example: `  engine-cli library prune
  engine-cli -l "/Volumes/DJ_USB/Engine Library" library prune
  engine-cli --no-backup library prune`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) (err error) {
			var result []byte
			defer func() { err = errors.Join(err, writeLibraryResult(cmd, result)) }()
			bkInfo, err := backup.AutoBackupIfNeeded(cmd.Context(), libDirFlag, noBackupFlag)
			if err != nil {
				return fmt.Errorf("automatic backup before library prune: %w", err)
			}
			if bkInfo != nil {
				if agent.IsAgentMode() {
					if _, err := fmt.Fprintf(cmd.ErrOrStderr(), "backup_snapshot: %s\n", bkInfo.Path); err != nil {
						return err
					}
				} else {
					if _, err := fmt.Fprintf(cmd.ErrOrStderr(), "Created automated backup snapshot at %s\n", bkInfo.Path); err != nil {
						return err
					}
				}
			}

			dbPath := filepath.Join(libDirFlag, "Database2", "m.db")
			database, err := db.Open(dbPath)
			if err != nil {
				return err
			}
			defer database.Close()

			artCacheDir := filepath.Join(libDirFlag, "Artwork")

			if !agent.IsAgentMode() {
				if _, err := fmt.Fprintln(cmd.ErrOrStderr(), "Pruning unused album artwork and data left by removed tracks..."); err != nil {
					return err
				}
			}
			report, err := artwork.PruneArtwork(cmd.Context(), database, artCacheDir)
			if err != nil {
				return err
			}

			if agent.IsAgentMode() {
				result = fmt.Appendln(result, "status: complete")
				result = fmt.Appendf(result, "deleted_db_rows: %d\n", report.DeletedDBRows)
				result = fmt.Appendf(result, "deleted_disk_files: %d\n", report.DeletedDiskFiles)
				result = fmt.Appendf(result, "deleted_performance_rows: %d\n", report.DeletedPerformanceRows)
				result = fmt.Appendf(result, "deleted_prepare_rows: %d\n", report.DeletedPrepareRows)
				return nil
			}

			result = fmt.Appendln(result, "Library Prune Complete!")
			result = fmt.Appendf(result, "  Deleted DB Rows:    %d\n", report.DeletedDBRows)
			result = fmt.Appendf(result, "  Deleted Disk Files: %d\n", report.DeletedDiskFiles)
			result = fmt.Appendf(result, "  Deleted Leftover Performance Rows: %d\n", report.DeletedPerformanceRows)
			result = fmt.Appendf(result, "  Deleted Leftover Prepare Entries:  %d\n", report.DeletedPrepareRows)

			return nil
		},
	}
}

func writeLibraryResult(cmd *cobra.Command, result []byte) error {
	if len(result) == 0 {
		return nil
	}
	_, err := cmd.OutOrStdout().Write(result)
	if err != nil {
		return fmt.Errorf("writing library result: %w", err)
	}
	return nil
}
