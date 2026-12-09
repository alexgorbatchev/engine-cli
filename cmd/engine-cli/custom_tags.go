package main

import (
	"fmt"
	"strings"

	"github.com/alexgorbatchev/engine-cli/internal/tags"
	"github.com/spf13/cobra"
)

func newCustomTagsCommand() *cobra.Command {
	root := &cobra.Command{Use: "tag", Short: "Manage library-local custom categories and named values", Args: cobra.NoArgs}
	category := &cobra.Command{Use: "category", Short: "Manage custom tag categories", Args: cobra.NoArgs}
	category.AddCommand(acquisitionCommand("tag.category.list", "list", "List categories, values, assignment counts and current revision", "", nil))
	value := &cobra.Command{Use: "value", Short: "Manage named values within custom tag categories", Args: cobra.NoArgs}
	for _, group := range []struct {
		command *cobra.Command
		subject string
	}{{category, "category"}, {value, "value"}} {
		revision := acquisitionFlag{"revision", "string", "Current custom-tag revision from category list; rejects concurrent changes"}
		createFlags := []acquisitionFlag{revision}
		if group.subject == "value" {
			createFlags = append(createFlags, acquisitionFlag{"category", "string", "Destination category ID"})
		}
		group.command.AddCommand(acquisitionCommand("tag."+group.subject+".create", "create <name>", "Create a named custom tag "+group.subject, "name", createFlags))
		group.command.AddCommand(acquisitionCommand("tag."+group.subject+".update", "update <id>", "Rename a custom tag "+group.subject, "id", []acquisitionFlag{revision, {"name", "string", "New name"}}))
		group.command.AddCommand(acquisitionCommand("tag."+group.subject+".move", "move <id>", "Move a custom tag "+group.subject+" before another, or to the end", "id", []acquisitionFlag{revision, {"before", "string", "ID of the " + group.subject + " to move before; omit to move to the end"}}))
		group.command.AddCommand(acquisitionCommand("tag."+group.subject+".delete", "delete <id>", "Review and delete a custom tag "+group.subject+" and its assignments", "id", []acquisitionFlag{revision, {"dry-run", "bool", "Review affected tracks and assignments without changing the library"}, {"plan-token", "string", "Exact deletion review token; required without --dry-run"}}))
	}
	value.AddCommand(acquisitionCommand("tag.value.merge", "merge <id>", "Review, then move a value's tracks to another value of its category and delete it", "id", []acquisitionFlag{
		{"into", "string", "ID of the value of the same category that takes its tracks"},
		{"revision", "string", "Current custom-tag revision"},
		{"dry-run", "bool", "Review affected tracks without changing the library"},
		{"plan-token", "string", "Exact merge review token; required without --dry-run"},
	}))
	category.AddCommand(acquisitionCommand("tag.category.mode", "mode <id>", "Make a category multiple-choice or single-choice, one value per track", "id", []acquisitionFlag{{"revision", "string", "Current custom-tag revision"}, {"mode", "string", "multiple or single"}}))
	playlists := &cobra.Command{Use: "playlist", Short: "Manage Engine playlists kept current by tag, color and rating queries", Args: cobra.NoArgs}
	playlists.AddCommand(acquisitionCommand("tag.playlist.list", "list", "List tag playlists and their current track counts", "", nil))
	playlists.AddCommand(acquisitionCommand("tag.playlist.create", "create <name>", "Create or preview a tag-managed Engine playlist under Tags", "name", []acquisitionFlag{
		{"query", "json", "JSON query object (tags_any, tags_all, tags_none, untagged, colors, rating_min, rating_max, missing)"},
		{"revision", "string", "Optional current custom-tag revision"},
		{"dry-run", "bool", "Preview final playlist name and matching track count without writing"},
	}))
	playlists.AddCommand(acquisitionCommand("tag.playlist.delete", "delete <id>", "Delete a tag playlist definition and its Engine playlist", "id", []acquisitionFlag{
		{"keep-playlist", "bool", "Keep the Engine playlist as an ordinary manual playlist"},
	}))
	playlists.AddCommand(acquisitionCommand("tag.playlist.reconcile", "reconcile", "Update tag-managed Engine playlists to match current tags, colors and ratings", "", []acquisitionFlag{
		{"id", "string", "Optional tag playlist ID to reconcile; omit to reconcile all"},
	}))
	root.AddCommand(category, value, playlists)
	root.AddCommand(acquisitionCommand("tag.reconcile", "reconcile", "Review and remove assignments for tracks removed outside Engine CLI", "", []acquisitionFlag{{"revision", "string", "Current custom-tag revision"}, {"dry-run", "bool", "Review unavailable tracks without changing assignments"}, {"plan-token", "string", "Exact reconciliation review token; required without --dry-run"}}))
	return root
}

func newTrackCustomTagsCommand() *cobra.Command {
	root := &cobra.Command{Use: "custom-tags", Short: "Inspect and change library-local custom values for selected tracks", Args: cobra.NoArgs}
	root.AddCommand(acquisitionCommand("track.custom-tags.list", "list", "List library taxonomy and current track assignments in one revision", "", nil))
	root.AddCommand(acquisitionCommand("track.custom-tags.inspect", "inspect <track>", "Inspect custom values and current taxonomy revision", "track", nil))
	root.AddCommand(acquisitionCommand("track.custom-tags.update", "update <track>", "Replace all custom values on one track; --values= clears them", "track", []acquisitionFlag{{"values", "strings", "Complete value ID list; repeat or use commas, explicit empty clears all"}, {"revision", "string", "Current custom-tag revision from inspection or category list"}}))
	root.AddCommand(acquisitionCommand("track.custom-tags.batch-inspect", "batch-inspect", "Inspect mixed custom-tag assignments on selected tracks", "", []acquisitionFlag{{"tracks", "strings", "Selected track IDs or selectors, in selection order (1–500)"}}))
	root.AddCommand(acquisitionCommand("track.custom-tags.batch-update", "batch-update", "Review and atomically add or remove selected custom-tag values", "", []acquisitionFlag{{"tracks", "strings", "Selected track IDs or selectors, in selection order (1–500)"}, {"revision", "string", "Current custom-tag revision"}, {"add", "strings", "Value IDs to add; explicit empty preserves all other assignments"}, {"remove", "strings", "Value IDs to remove; explicit empty preserves all other assignments"}, {"dry-run", "bool", "Review exact assignment impact without changing the library"}, {"plan-token", "string", "Exact batch review token; required without --dry-run"}}))
	return root
}

func printCustomTags(command *cobra.Command, result any) (bool, error) {
	output := command.OutOrStdout()
	switch value := result.(type) {
	case *tags.CollectionTags:
		if _, err := fmt.Fprintf(output, "Custom tags: %d categories\nAssigned tracks: %d\nUnavailable tracks: %d\nRevision: %s\n", len(value.Categories), len(value.Tracks), value.UnavailableTracks, value.Revision); err != nil {
			return true, err
		}
		for _, track := range value.Tracks {
			if _, err := fmt.Fprintf(output, "Track %d: %s\n", track.TrackID, strings.Join(track.Values, ", ")); err != nil {
				return true, err
			}
		}
		return true, nil
	case *tags.Taxonomy:
		if _, err := fmt.Fprintf(output, "Custom tags: %d categories\nUnavailable tracks: %d\nRevision: %s\n", len(value.Categories), value.UnavailableTracks, value.Revision); err != nil {
			return true, err
		}
		for _, category := range value.Categories {
			if _, err := fmt.Fprintf(output, "%s [%s] — %s choice\n", category.Name, category.ID, category.Mode); err != nil {
				return true, err
			}
			for _, v := range category.Values {
				if _, err := fmt.Fprintf(output, "  %s [%s] — %d tracks\n", v.Name, v.ID, v.TrackCount); err != nil {
					return true, err
				}
			}
		}
		return true, nil
	case *tags.TrackTags:
		_, err := fmt.Fprintf(output, "Track: %d\nCustom values: %s\nRevision: %s\n", value.TrackID, strings.Join(value.Values, ", "), value.Revision)
		return true, err
	case *tags.BatchTags:
		if _, err := fmt.Fprintf(output, "Selected tracks: %v\nRevision: %s\n", value.TrackIDs, value.Revision); err != nil {
			return true, err
		}
		for _, category := range value.Categories {
			if _, err := fmt.Fprintf(output, "%s [%s]\n", category.Name, category.ID); err != nil {
				return true, err
			}
			for _, v := range category.Values {
				if _, err := fmt.Fprintf(output, "  %s [%s] — %d of %d selected tracks\n", v.Name, v.ID, v.SelectedTracks, len(value.TrackIDs)); err != nil {
					return true, err
				}
			}
		}
		return true, nil
	case *tags.BatchChange:
		_, err := fmt.Fprintf(output, "Selected tracks: %v\nAdd values: %s\nRemove values: %s\nReplaced values: %s\nChanged tracks: %d\nAdded assignments: %d\nRemoved assignments: %d\nApplied: %t\nRevision: %s\nPlan token: %s\n", value.TrackIDs, strings.Join(value.Add, ", "), strings.Join(value.Remove, ", "), strings.Join(value.Replaced, ", "), value.ChangedTracks, value.AddedAssignments, value.RemovedAssignments, value.Applied, value.Revision, value.PlanToken)
		return true, err
	case *tags.Mutation:
		_, err := fmt.Fprintf(output, "Custom tag: %s\nChanged: %t\nRevision: %s\n", value.ID, value.Changed, value.Revision)
		return true, err
	case *tags.Deletion:
		_, err := fmt.Fprintf(output, "Custom tag: %s\nAffected tracks: %d\nRemoved assignments: %d\nRemoved values: %d\nApplied: %t\nRevision: %s\nPlan token: %s\n", value.ID, value.AffectedTracks, value.RemovedAssignments, value.RemovedValues, value.Applied, value.Revision, value.PlanToken)
		return true, err
	case *tags.Merge:
		_, err := fmt.Fprintf(output, "Merged value: %s\nInto value: %s\nAffected tracks: %d\nMoved assignments: %d\nApplied: %t\nRevision: %s\nPlan token: %s\n", value.ID, value.Into, value.AffectedTracks, value.MovedAssignments, value.Applied, value.Revision, value.PlanToken)
		return true, err
	case *tags.Reconciliation:
		_, err := fmt.Fprintf(output, "Unavailable tracks: %d\nRemoved assignments: %d\nApplied: %t\nRevision: %s\nPlan token: %s\n", value.UnavailableTracks, value.RemovedAssignments, value.Applied, value.Revision, value.PlanToken)
		return true, err
	case *tags.TagPlaylistList:
		if _, err := fmt.Fprintf(output, "Tag playlists: %d\nRevision: %s\n", len(value.Playlists), value.Revision); err != nil {
			return true, err
		}
		for _, p := range value.Playlists {
			if _, err := fmt.Fprintf(output, "  %s [%s] — playlist:%d tracks:%d\n", p.Name, p.ID, p.PlaylistID, p.TrackCount); err != nil {
				return true, err
			}
		}
		return true, nil
	case *tags.CreateTagPlaylistResult:
		_, err := fmt.Fprintf(output, "Tag playlist: %s\nPlaylist ID: %d\nMatched tracks: %d\nApplied: %t\nRevision: %s\n", value.Name, value.PlaylistID, value.MatchedTracks, value.Applied, value.Revision)
		return true, err
	case *tags.DeleteTagPlaylistResult:
		_, err := fmt.Fprintf(output, "Deleted tag playlist: %s (playlist:%d)\n", value.ID, value.PlaylistID)
		return true, err
	case *tags.ReconcileTagPlaylistsResult:
		if _, err := fmt.Fprintf(output, "Reconciled tag playlists: %d (%d updated)\n", len(value.Playlists), value.Updated); err != nil {
			return true, err
		}
		for _, p := range value.Playlists {
			if _, err := fmt.Fprintf(output, "  %s [%s] — +%d -%d (%d tracks)\n", p.Name, p.ID, p.Added, p.Removed, p.TrackCount); err != nil {
				return true, err
			}
		}
		return true, nil
	default:
		return false, nil
	}
}
