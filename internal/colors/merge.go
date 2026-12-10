package colors

import (
	"context"
	"slices"
	"strings"

	"github.com/alexgorbatchev/engine-cli/internal/companion"
)

// MergeSpec describes one duplicate group's color merge target and optional
// explicit color resolution ("#RRGGBB" or "none" to clear).
type MergeSpec struct {
	Keep        companion.Origin
	Removed     []companion.Origin
	ChosenColor string
}

// MergePreview summarizes the colors present across a group and the resulting
// color that will apply if merged.
type MergePreview struct {
	ResultingColor  string
	AvailableColors []string
	Conflict        bool
}

// CheckMerge rejects ambiguous survivor colors before collection safety
// enrollment. MergeOrigins repeats the decision before companion publication.
func CheckMerge(ctx context.Context, library string, keep companion.Origin, removed []companion.Origin) error {
	return CheckMergeWithColor(ctx, library, keep, removed, "")
}

// CheckMergeWithColor validates one merge with an optional explicit color choice.
func CheckMergeWithColor(ctx context.Context, library string, keep companion.Origin, removed []companion.Origin, chosenColor string) error {
	state, err := Read(ctx, library)
	if err != nil {
		return err
	}
	_, err = mergedStateWithColor(state, keep, removed, chosenColor, false)
	return err
}

// PreviewMerge inspects one merge against an already-read color state. When
// requireChoiceOnDifferent is true, distinct non-empty colors between keeper
// and removed tracks also report Conflict unless chosenColor resolves it.
func PreviewMerge(state State, keep companion.Origin, removed []companion.Origin, chosenColor string, requireChoiceOnDifferent bool) (MergePreview, error) {
	byOrigin := make(map[companion.Origin]string, len(state.Assignments))
	for _, a := range state.Assignments {
		byOrigin[companion.Origin{UUID: a.OriginUUID, ID: a.OriginTrackID}] = a.Color
	}
	var available []string
	addColor := func(c string) {
		if c != "" && !slices.Contains(available, c) {
			available = append(available, c)
		}
	}
	addColor(byOrigin[keep])
	for _, rem := range removed {
		addColor(byOrigin[rem])
	}
	if strings.TrimSpace(chosenColor) != "" {
		resolved, err := resolveChosenColor(chosenColor)
		if err != nil {
			return MergePreview{AvailableColors: available}, err
		}
		return MergePreview{ResultingColor: resolved, AvailableColors: available}, nil
	}
	if requireChoiceOnDifferent && len(available) > 1 {
		return MergePreview{AvailableColors: available, Conflict: true},
			failure("color_merge_conflict", "copies have different colors; choose the color to keep before merging")
	}
	next, err := mergedStateWithColor(state, keep, removed, "", false)
	if err != nil {
		return MergePreview{AvailableColors: available, Conflict: true}, err
	}
	resulting := ""
	for _, a := range next.Assignments {
		if (companion.Origin{UUID: a.OriginUUID, ID: a.OriginTrackID}) == keep {
			resulting = a.Color
			break
		}
	}
	return MergePreview{ResultingColor: resulting, AvailableColors: available}, nil
}

func MergeOrigins(ctx context.Context, library string, keep companion.Origin, removed []companion.Origin) error {
	return MergeOriginsWithColor(ctx, library, keep, removed, "")
}

func MergeOriginsWithColor(ctx context.Context, library string, keep companion.Origin, removed []companion.Origin, chosenColor string) error {
	return MergeBatchOrigins(ctx, library, []MergeSpec{{Keep: keep, Removed: removed, ChosenColor: chosenColor}})
}

// MergeBatchOrigins applies all color merges for a batch in one companion write.
func MergeBatchOrigins(ctx context.Context, library string, specs []MergeSpec) error {
	state, err := Read(ctx, library)
	if err != nil {
		return err
	}
	next := state
	for _, spec := range specs {
		next, err = mergedStateWithColor(next, spec.Keep, spec.Removed, spec.ChosenColor, false)
		if err != nil {
			return err
		}
	}
	if next.Revision() == state.Revision() {
		return nil
	}
	_, err = Replace(ctx, library, state.Revision(), next)
	return err
}

func resolveChosenColor(chosen string) (string, error) {
	trimmed := strings.TrimSpace(chosen)
	if strings.EqualFold(trimmed, "none") {
		return "", nil
	}
	return normalize(trimmed)
}

func mergedStateWithColor(state State, keep companion.Origin, removed []companion.Origin, chosenColor string, requireChoiceOnDifferent bool) (State, error) {
	assigned := ""
	for _, a := range state.Assignments {
		if (companion.Origin{UUID: a.OriginUUID, ID: a.OriginTrackID}) == keep {
			assigned = a.Color
			break
		}
	}
	selected := assigned
	hasExplicit := strings.TrimSpace(chosenColor) != ""
	if hasExplicit {
		resolved, err := resolveChosenColor(chosenColor)
		if err != nil {
			return State{}, err
		}
		selected = resolved
	}
	next := State{Assignments: []Assignment{}}
	for _, a := range state.Assignments {
		origin := companion.Origin{UUID: a.OriginUUID, ID: a.OriginTrackID}
		if origin == keep {
			continue
		}
		if !slices.Contains(removed, origin) {
			next.Assignments = append(next.Assignments, a)
			continue
		}
		if !hasExplicit {
			if requireChoiceOnDifferent && assigned != "" && a.Color != "" && assigned != a.Color {
				return State{}, failure("color_merge_conflict", "copies have different colors; choose the color to keep before merging")
			}
			if assigned == "" && selected != "" && selected != a.Color {
				return State{}, failure("color_merge_conflict", "the removed tracks have different colors; assign the survivor's color before merging")
			}
			if selected == "" {
				selected = a.Color
			}
		}
	}
	if selected != "" {
		next.Assignments = append(next.Assignments, Assignment{OriginUUID: keep.UUID, OriginTrackID: keep.ID, Color: selected})
	}
	return canonical(next), nil
}
