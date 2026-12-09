package main

import (
	"encoding/json"
	"fmt"

	"github.com/alexgorbatchev/engine-cli/internal/track"
	"github.com/spf13/cobra"
)

func newTransformCommand() *cobra.Command {
	var stepsJSON, excludeJSON, token string
	var playlistID int64
	var library, dryRun, asJSON bool
	var keepAdd, keepRemove []string
	c := &cobra.Command{
		Use:         "transform [tr|id|path...]",
		Short:       "Review and apply ordered multi-pass metadata cleanup as one undoable edit",
		Args:        cobra.MaximumNArgs(track.MaxMetadataBatch),
		Annotations: map[string]string{"engine-api-operation": "true"},
	}
	c.Flags().Int64Var(&playlistID, "playlist", 0, "Transform every track in the given playlist ID")
	c.Flags().BoolVar(&library, "library", false, "Transform every track in the library")
	c.Flags().StringVar(&stepsJSON, "steps", "", "JSON array of ordered transform steps (required)")
	c.Flags().StringVar(&excludeJSON, "exclude", "", "Optional JSON array of {track_id,field} exclusions")
	c.Flags().StringSliceVar(&keepAdd, "keep-as-written-add", nil, "Spellings to add to the library keep-as-written list")
	c.Flags().StringSliceVar(&keepRemove, "keep-as-written-remove", nil, "Spellings to remove from the library keep-as-written list")
	c.Flags().BoolVar(&dryRun, "dry-run", false, "Review cleanup changes without changing the collection")
	c.Flags().StringVar(&token, "plan-token", "", "Apply the exact reviewed plan; required without --dry-run")
	c.Flags().BoolVar(&asJSON, "json", false, "Print the review or affected track IDs as JSON")
	c.RunE = func(c *cobra.Command, args []string) error {
		if stepsJSON == "" {
			return fmt.Errorf("supply --steps as a JSON array of transform steps")
		}
		var steps []track.TransformStep
		if err := json.Unmarshal([]byte(stepsJSON), &steps); err != nil {
			return fmt.Errorf("invalid --steps JSON: %w", err)
		}
		params := map[string]any{
			"steps":      steps,
			"dry_run":    dryRun,
			"plan_token": token,
		}
		if len(args) > 0 {
			params["identifiers"] = args
		}
		if playlistID != 0 {
			params["playlist_id"] = playlistID
		}
		if library {
			params["library"] = true
		}
		if excludeJSON != "" {
			var exclude []track.TransformExclusion
			if err := json.Unmarshal([]byte(excludeJSON), &exclude); err != nil {
				return fmt.Errorf("invalid --exclude JSON: %w", err)
			}
			params["exclude"] = exclude
		}
		if len(keepAdd) > 0 {
			params["keep_as_written_add"] = keepAdd
		}
		if len(keepRemove) > 0 {
			params["keep_as_written_remove"] = keepRemove
		}
		return runOperation(c, "track.batch.transform", params, asJSON, "")
	}
	return c
}
