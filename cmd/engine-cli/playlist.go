package main

import (
	"context"
	"fmt"
	"path/filepath"

	"github.com/alexgorbatchev/engine-cli/internal/agent"
	"github.com/alexgorbatchev/engine-cli/internal/backup"
	"github.com/alexgorbatchev/engine-cli/internal/db"
	"github.com/alexgorbatchev/engine-cli/internal/history"
	"github.com/alexgorbatchev/engine-cli/internal/playlist"
	"github.com/spf13/cobra"
)

func newPlaylistCommand() *cobra.Command {
	plCmd := &cobra.Command{
		Use:   "playlist",
		Short: "Inspect and manage playlists and folders",
		Long: `Inspect and manage playlists and folders in your Engine DJ collection.

  - Use 'engine-cli playlist list' to view the full folder and playlist tree.
  - Use 'engine-cli playlist tree' to include smart playlists in their saved positions.
  - Use 'engine-cli playlist inspect <id>' to view the songs inside a playlist.
  - Use 'engine-cli playlist create <name>' to create a playlist or folder.
  - Use 'engine-cli playlist rm <id>' to remove a playlist.
  - Use 'engine-cli playlist move <id>' to move a playlist under a parent folder.
  - Use 'engine-cli playlist track' to manage song memberships inside playlists.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			return cmd.Help()
		},
	}

	plCmd.AddCommand(newPlaylistListCommand())
	plCmd.AddCommand(newPlaylistTreeCommand())
	plCmd.AddCommand(newDetailsCommand("playlist"))
	plCmd.AddCommand(newPlaylistCreateCommand())
	plCmd.AddCommand(newPlaylistRenameCommand())
	plCmd.AddCommand(newPlaylistRmCommand())
	plCmd.AddCommand(newPlaylistMoveCommand())
	plCmd.AddCommand(newPlaylistTrackCommand())
	plCmd.AddCommand(newPlaylistReorderCommand())
	plCmd.AddCommand(acquisitionCommand("playlist.export", "export [<id|ref>]", "Review and export playlists to new server-local M3U files", "identifier", []acquisitionFlag{
		{"path", "string", "New server-local M3U/M3U8 destination for one playlist; parent must exist and existing files are never replaced"},
		{"folder", "string", "Existing server-local folder for one file per playlist; taken names become \"Name (N)\""},
		{"identifiers", "strings", "Playlists a --folder export writes, one file each (empty: every playlist with tracks)"},
		{"tracks", "strings", "Track IDs a --folder export writes as one file named by --name"},
		{"name", "string", "File and playlist name for a --tracks export"},
		{"source", "string", "Another library folder on this computer to export from (empty: this library)"},
		{"encoding", "string", "File encoding: utf-8 (default), windows-1252, or iso-8859-1; M3U8 requires utf-8"},
		{"path-mode", "string", "Media paths: absolute, or relative to the destination directory (default: absolute; a --folder export chooses relative when the music shares its volume)"},
		{"skip-unavailable", "bool", "Explicitly omit reviewed unavailable media; no copying or acquisition"},
		{"dry-run", "bool", "Review saved membership order and output without creating files"},
		{"plan-token", "string", "Export the exact reviewed plan; required without --dry-run"},
	}))
	plCmd.AddCommand(acquisitionCommand("playlist.import", "import <path>", "Review and import an M3U playlist using existing collection tracks", "path", []acquisitionFlag{
		{"name", "string", "Name for the new playlist; existing playlists are never replaced"},
		{"parent", "string", "Destination parent playlist ID or opaque reference; omitted uses the collection root"},
		{"encoding", "string", "File encoding: utf-8 (default), windows-1252, or iso-8859-1; M3U8 requires utf-8"},
		{"skip-missing", "bool", "Explicitly omit reviewed missing, unregistered, or ambiguous entries"},
		{"unique-name", "bool", "Import under the first free \"Name (N)\" when the name is taken under the parent"},
		{"dry-run", "bool", "Review ordered entries without changing the collection"},
		{"plan-token", "string", "Apply the exact reviewed plan; required without --dry-run"},
	}))

	return plCmd
}

func newPlaylistListCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "list",
		Short: "Display all playlists and folders in your library",
		Long: `Display the full folder and playlist tree of your Engine DJ collection with song counts, starting from Collection.

In standard mode, displays a clean ASCII tree.
In AGENT=1 mode, displays a compact token-conservative bulleted list.`,
		Example: `  engine-cli playlist list
  engine-cli -l "/Volumes/DJ_USB/Engine Library" playlist list`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			dbPath := filepath.Join(libDirFlag, "Database2", "m.db")
			database, err := db.Open(dbPath, true)
			if err != nil {
				return err
			}
			defer database.Close()

			tree, err := playlist.GetPlaylistHierarchy(cmd.Context(), database)
			if err != nil {
				return err
			}

			if len(tree) == 0 {
				if agent.IsAgentMode() {
					fmt.Fprintln(cmd.OutOrStdout(), "status: empty")
					return nil
				}
				fmt.Fprintln(cmd.OutOrStdout(), "No playlists found in database.")
				return nil
			}

			if agent.IsAgentMode() {
				fmt.Fprint(cmd.OutOrStdout(), playlist.FormatPlaylistBulletList(tree))
				return nil
			}

			fmt.Fprint(cmd.OutOrStdout(), playlist.FormatPlaylistTree(tree))
			return nil
		},
	}
}

func newPlaylistTreeCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "tree",
		Short: "Display playlists, folders and smart playlists together",
		Long: `Display the folder tree of your Engine DJ collection with smart playlists in their saved positions.

Playlists show their ID and song count. Smart playlists show their identifier and whether
Engine DJ treats their rules as read-only. A smart playlist whose saved position is damaged
is listed after the tree; 'engine-cli library smartlist-repair preview' reviews a repair.

In AGENT=1 mode, displays a compact indented list.`,
		Example: `  engine-cli playlist tree
  engine-cli -l "/Volumes/DJ_USB/Engine Library" playlist tree`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			tree, err := history.ReadSmartlistSafe(cmd.Context(), libDirFlag, func(ctx context.Context) (*playlist.Tree, error) {
				database, err := db.Open(filepath.Join(libDirFlag, "Database2", "m.db"), true)
				if err != nil {
					return nil, err
				}
				defer database.Close()
				return playlist.GetTree(ctx, database)
			})
			if err != nil {
				return err
			}
			if len(tree.Nodes) == 0 && len(tree.Issues) == 0 {
				if agent.IsAgentMode() {
					fmt.Fprintln(cmd.OutOrStdout(), "status: empty")
				} else {
					fmt.Fprintln(cmd.OutOrStdout(), "No playlists found in database.")
				}
				return nil
			}
			if agent.IsAgentMode() {
				fmt.Fprint(cmd.OutOrStdout(), playlist.FormatTreeBulletList(tree))
			} else {
				fmt.Fprint(cmd.OutOrStdout(), playlist.FormatTree(tree))
			}
			return nil
		},
	}
}

func newPlaylistCreateCommand() *cobra.Command {
	var parentFlag string
	var folderFlag bool
	var tracksFlag []string

	cmd := &cobra.Command{
		Use:   "create <name>",
		Short: "Create a new playlist or folder",
		Long: `Create a new playlist or folder in your Engine DJ collection hierarchy.

Arguments:
  <name>   The title for the new playlist or folder.`,
		Example: `  engine-cli playlist create "Deep House"
  engine-cli playlist create "Afro House" --parent 2
  engine-cli playlist create "Friday Peak" --tracks 1,2,3
  engine-cli playlist create "Genres" --folder`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			bkInfo, err := backup.AutoBackupIfNeeded(cmd.Context(), libDirFlag, noBackupFlag)
			if err != nil {
				return fmt.Errorf("automatic backup before playlist create: %w", err)
			}
			if bkInfo != nil {
				if agent.IsAgentMode() {
					fmt.Fprintf(cmd.OutOrStdout(), "backup_snapshot: %s\n", bkInfo.Path)
				} else {
					fmt.Fprintf(cmd.OutOrStdout(), "Created automated backup snapshot at %s\n", bkInfo.Path)
				}
			}

			dbPath := filepath.Join(libDirFlag, "Database2", "m.db")
			database, err := db.Open(dbPath)
			if err != nil {
				return err
			}
			defer database.Close()

			created, err := playlist.CreatePlaylistWithTracks(cmd.Context(), database, args[0], parentFlag, folderFlag, tracksFlag)
			if err != nil {
				return err
			}

			kind := "playlist"
			if folderFlag {
				kind = "folder"
			}

			if agent.IsAgentMode() {
				fmt.Fprintln(cmd.OutOrStdout(), "status: ok")
				fmt.Fprintf(cmd.OutOrStdout(), "id: %d\n", created.ID)
				fmt.Fprintf(cmd.OutOrStdout(), "title: %s\n", created.Title)
				fmt.Fprintf(cmd.OutOrStdout(), "parent_id: %d\n", created.ParentListID)
				fmt.Fprintf(cmd.OutOrStdout(), "is_folder: %t\n", created.IsFolder)
				if len(created.TrackIDs) > 0 {
					fmt.Fprintf(cmd.OutOrStdout(), "added_tracks: %d\n", len(created.TrackIDs))
				}
				return nil
			}

			if len(created.TrackIDs) > 0 {
				fmt.Fprintf(cmd.OutOrStdout(), "[OK] Created %s %q [id:%d tracks:%d]\n", kind, created.Title, created.ID, len(created.TrackIDs))
				return nil
			}
			fmt.Fprintf(cmd.OutOrStdout(), "[OK] Created %s %q [id:%d]\n", kind, created.Title, created.ID)
			return nil
		},
	}

	cmd.Flags().StringVarP(&parentFlag, "parent", "p", "", "Parent playlist or folder numeric ID")
	cmd.Flags().BoolVar(&folderFlag, "folder", false, "Create a folder container instead of a regular playlist")
	cmd.Flags().StringSliceVar(&tracksFlag, "tracks", nil, "Optional ordered track IDs or stored paths to add atomically to the new playlist")

	return cmd
}

func newPlaylistRmCommand() *cobra.Command {
	var forceFlag bool

	cmd := &cobra.Command{
		Use:   "rm <id>",
		Short: "Delete a playlist or folder",
		Long: `Delete a playlist or folder from your Engine DJ collection.

Songs inside the playlist will remain in your master collection.

Arguments:
  <id>   The numeric ID of the playlist to delete.`,
		Example: `  engine-cli playlist rm 2
  engine-cli playlist rm 14 --force`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			bkInfo, err := backup.AutoBackupIfNeeded(cmd.Context(), libDirFlag, noBackupFlag)
			if err != nil {
				return fmt.Errorf("automatic backup before playlist rm: %w", err)
			}
			if bkInfo != nil {
				if agent.IsAgentMode() {
					fmt.Fprintf(cmd.OutOrStdout(), "backup_snapshot: %s\n", bkInfo.Path)
				} else {
					fmt.Fprintf(cmd.OutOrStdout(), "Created automated backup snapshot at %s\n", bkInfo.Path)
				}
			}

			dbPath := filepath.Join(libDirFlag, "Database2", "m.db")
			database, err := db.Open(dbPath)
			if err != nil {
				return err
			}
			defer database.Close()

			deleted, err := playlist.DeletePlaylist(cmd.Context(), database, args[0], forceFlag)
			if err != nil {
				return err
			}

			if agent.IsAgentMode() {
				fmt.Fprintln(cmd.OutOrStdout(), "status: ok")
				fmt.Fprintf(cmd.OutOrStdout(), "deleted_id: %d\n", deleted.ID)
				fmt.Fprintf(cmd.OutOrStdout(), "deleted_title: %s\n", deleted.Title)
				return nil
			}

			fmt.Fprintf(cmd.OutOrStdout(), "[OK] Deleted playlist %q [id:%d]\n", deleted.Title, deleted.ID)
			return nil
		},
	}

	cmd.Flags().BoolVarP(&forceFlag, "force", "f", false, "Recursively delete folder, nested child playlists, and saved Smartlists")

	return cmd
}

func newPlaylistMoveCommand() *cobra.Command {
	var toFlag, beforeFlag string

	cmd := &cobra.Command{
		Use:   "move <id>",
		Short: "Relocate a playlist or folder under a parent folder",
		Long: `Move a playlist or folder under a new parent folder in your Engine DJ collection hierarchy.

Arguments:
  <id>   The numeric ID of the playlist to move.`,
		Example: `  engine-cli playlist move 3 --to 2
  engine-cli playlist move 15 --to 0`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if toFlag == "" {
				return fmt.Errorf("destination parent must be specified via --to <parent>")
			}

			bkInfo, err := backup.AutoBackupIfNeeded(cmd.Context(), libDirFlag, noBackupFlag)
			if err != nil {
				return fmt.Errorf("automatic backup before playlist move: %w", err)
			}
			if bkInfo != nil {
				if agent.IsAgentMode() {
					fmt.Fprintf(cmd.OutOrStdout(), "backup_snapshot: %s\n", bkInfo.Path)
				} else {
					fmt.Fprintf(cmd.OutOrStdout(), "Created automated backup snapshot at %s\n", bkInfo.Path)
				}
			}

			dbPath := filepath.Join(libDirFlag, "Database2", "m.db")
			database, err := db.Open(dbPath)
			if err != nil {
				return err
			}
			defer database.Close()

			target, parent, err := playlist.MovePlaylist(cmd.Context(), database, args[0], toFlag, beforeFlag)
			if err != nil {
				return err
			}

			parentName := "Collection"
			if parent != nil {
				parentName = parent.Title
			}

			if agent.IsAgentMode() {
				fmt.Fprintln(cmd.OutOrStdout(), "status: ok")
				fmt.Fprintf(cmd.OutOrStdout(), "id: %d\n", target.ID)
				fmt.Fprintf(cmd.OutOrStdout(), "title: %s\n", target.Title)
				fmt.Fprintf(cmd.OutOrStdout(), "parent_id: %d\n", target.ParentListID)
				return nil
			}

			fmt.Fprintf(cmd.OutOrStdout(), "[OK] Moved playlist %q [id:%d] under %q\n", target.Title, target.ID, parentName)
			return nil
		},
	}

	cmd.Flags().StringVar(&toFlag, "to", "", "Destination parent playlist ID, or 0 for the library root")
	cmd.Flags().StringVar(&beforeFlag, "before", "", "Insert before a destination sibling playlist ID or smart:<UUID>; omitted appends after all siblings")
	_ = cmd.MarkFlagRequired("to")

	return cmd
}

func newPlaylistTrackCommand() *cobra.Command {
	ptCmd := &cobra.Command{
		Use:   "track",
		Short: "Manage track memberships inside playlists",
		Long: `Manage track memberships inside Engine DJ playlists.

  - Use 'engine-cli playlist track add <id> <id|path...>' to add tracks to a playlist.
  - Use 'engine-cli playlist track rm <id> <id|path...>' to remove tracks from a playlist.
  - Use 'engine-cli playlist track move <src-id> <dst-id> <id|path...>' to move tracks between playlists.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			return cmd.Help()
		},
	}

	ptCmd.AddCommand(newPlaylistTrackAddCommand())
	ptCmd.AddCommand(newPlaylistTrackRmCommand())
	ptCmd.AddCommand(newPlaylistTrackMoveCommand())

	return ptCmd
}

func newPlaylistTrackAddCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "add <id> <id|path...>",
		Short: "Add track(s) to a playlist",
		Long: `Add one or more tracks to a playlist.

Arguments:
  <id>           The numeric ID of the playlist.
  <id|path...>   One or more track IDs, or file paths already in the collection.`,
		Example: `  engine-cli playlist track add 2 42
  engine-cli playlist track add 3 42 43`,
		Args: cobra.MinimumNArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			bkInfo, err := backup.AutoBackupIfNeeded(cmd.Context(), libDirFlag, noBackupFlag)
			if err != nil {
				return fmt.Errorf("automatic backup before playlist track add: %w", err)
			}
			if bkInfo != nil {
				if agent.IsAgentMode() {
					fmt.Fprintf(cmd.OutOrStdout(), "backup_snapshot: %s\n", bkInfo.Path)
				} else {
					fmt.Fprintf(cmd.OutOrStdout(), "Created automated backup snapshot at %s\n", bkInfo.Path)
				}
			}

			dbPath := filepath.Join(libDirFlag, "Database2", "m.db")
			database, err := db.Open(dbPath)
			if err != nil {
				return err
			}
			defer database.Close()

			plIdentifier := args[0]
			for _, trackIdent := range args[1:] {
				pl, tr, err := playlist.AddTrackToPlaylist(cmd.Context(), database, plIdentifier, trackIdent)
				if err != nil {
					return err
				}

				if agent.IsAgentMode() {
					fmt.Fprintln(cmd.OutOrStdout(), "status: ok")
					fmt.Fprintf(cmd.OutOrStdout(), "playlist_id: %d\n", pl.ID)
					fmt.Fprintf(cmd.OutOrStdout(), "track_id: %d\n", tr.ID)
				} else {
					title := tr.Title.String
					if title == "" {
						title = tr.Filename.String
					}
					fmt.Fprintf(cmd.OutOrStdout(), "[OK] Added track %q [id:%d] to playlist %q [id:%d]\n", title, tr.ID, pl.Title, pl.ID)
				}
			}

			return nil
		},
	}
}

func newPlaylistTrackRmCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "rm <id> <id|path...>",
		Short: "Remove track(s) from a playlist",
		Long: `Remove one or more tracks from a playlist.

This removes the track from the playlist only; the track remains in your master collection.

Arguments:
  <id>           The numeric ID of the playlist.
  <id|path...>   One or more track IDs, or file paths to remove from the playlist.`,
		Example: `  engine-cli playlist track rm 2 42
  engine-cli playlist track rm 3 43`,
		Args: cobra.MinimumNArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			bkInfo, err := backup.AutoBackupIfNeeded(cmd.Context(), libDirFlag, noBackupFlag)
			if err != nil {
				return fmt.Errorf("automatic backup before playlist track rm: %w", err)
			}
			if bkInfo != nil {
				if agent.IsAgentMode() {
					fmt.Fprintf(cmd.OutOrStdout(), "backup_snapshot: %s\n", bkInfo.Path)
				} else {
					fmt.Fprintf(cmd.OutOrStdout(), "Created automated backup snapshot at %s\n", bkInfo.Path)
				}
			}

			dbPath := filepath.Join(libDirFlag, "Database2", "m.db")
			database, err := db.Open(dbPath)
			if err != nil {
				return err
			}
			defer database.Close()

			plIdentifier := args[0]
			for _, trackIdent := range args[1:] {
				pl, tr, err := playlist.RemoveTrackFromPlaylist(cmd.Context(), database, plIdentifier, trackIdent)
				if err != nil {
					return err
				}

				if agent.IsAgentMode() {
					fmt.Fprintln(cmd.OutOrStdout(), "status: ok")
					fmt.Fprintf(cmd.OutOrStdout(), "playlist_id: %d\n", pl.ID)
					fmt.Fprintf(cmd.OutOrStdout(), "removed_track_id: %d\n", tr.ID)
				} else {
					title := tr.Title.String
					if title == "" {
						title = tr.Filename.String
					}
					fmt.Fprintf(cmd.OutOrStdout(), "[OK] Removed track %q [id:%d] from playlist %q [id:%d]\n", title, tr.ID, pl.Title, pl.ID)
				}
			}

			return nil
		},
	}
}

func newPlaylistTrackMoveCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "move <src-id> <dst-id> <id|path...>",
		Short: "Move track(s) from one playlist to another",
		Long: `Move track memberships from a source playlist to a destination playlist.

Arguments:
  <src-id>       The numeric ID of the source playlist.
  <dst-id>       The numeric ID of the destination playlist.
  <id|path...>   One or more track IDs, or file paths to transfer.`,
		Example: `  engine-cli playlist track move 2 3 42
  engine-cli playlist track move 2 4 43`,
		Args: cobra.MinimumNArgs(3),
		RunE: func(cmd *cobra.Command, args []string) error {
			bkInfo, err := backup.AutoBackupIfNeeded(cmd.Context(), libDirFlag, noBackupFlag)
			if err != nil {
				return fmt.Errorf("automatic backup before playlist track move: %w", err)
			}
			if bkInfo != nil {
				if agent.IsAgentMode() {
					fmt.Fprintf(cmd.OutOrStdout(), "backup_snapshot: %s\n", bkInfo.Path)
				} else {
					fmt.Fprintf(cmd.OutOrStdout(), "Created automated backup snapshot at %s\n", bkInfo.Path)
				}
			}

			dbPath := filepath.Join(libDirFlag, "Database2", "m.db")
			database, err := db.Open(dbPath)
			if err != nil {
				return err
			}
			defer database.Close()

			srcIdentifier := args[0]
			dstIdentifier := args[1]
			for _, trackIdent := range args[2:] {
				srcPL, dstPL, tr, err := playlist.MoveTrackBetweenPlaylists(cmd.Context(), database, srcIdentifier, dstIdentifier, trackIdent)
				if err != nil {
					return err
				}

				if agent.IsAgentMode() {
					fmt.Fprintln(cmd.OutOrStdout(), "status: ok")
					fmt.Fprintf(cmd.OutOrStdout(), "src_playlist_id: %d\n", srcPL.ID)
					fmt.Fprintf(cmd.OutOrStdout(), "dst_playlist_id: %d\n", dstPL.ID)
					fmt.Fprintf(cmd.OutOrStdout(), "track_id: %d\n", tr.ID)
				} else {
					title := tr.Title.String
					if title == "" {
						title = tr.Filename.String
					}
					fmt.Fprintf(cmd.OutOrStdout(), "[OK] Moved track %q [id:%d] from %q to %q\n", title, tr.ID, srcPL.Title, dstPL.Title)
				}
			}

			return nil
		},
	}
}
