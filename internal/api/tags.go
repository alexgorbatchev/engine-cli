package api

import (
	"context"
	"database/sql"

	"github.com/alexgorbatchev/engine-cli/internal/tags"
)

type tagCategoryCreateParams struct {
	Name     string `json:"name"`
	Revision string `json:"revision"`
}
type tagCategoryUpdateParams struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Revision string `json:"revision"`
}
type tagValueCreateParams struct {
	Category string `json:"category"`
	Name     string `json:"name"`
	Revision string `json:"revision"`
}
type tagValueUpdateParams tagCategoryUpdateParams

func (p tagCategoryCreateParams) edit() tags.Edit {
	return tags.Edit{Name: p.Name, Revision: p.Revision}
}
func (p tagCategoryUpdateParams) edit() tags.Edit {
	return tags.Edit{ID: p.ID, Name: p.Name, Revision: p.Revision}
}
func (p tagValueCreateParams) edit() tags.Edit {
	return tags.Edit{Category: p.Category, Name: p.Name, Revision: p.Revision}
}
func (p tagValueUpdateParams) edit() tags.Edit {
	return tags.Edit{ID: p.ID, Name: p.Name, Revision: p.Revision}
}

type tagMergeParams tags.MergeOptions

func (p tagMergeParams) operationPreview() bool { return p.DryRun }

func (p tagMergeParams) operationCollectionRead() bool { return p.DryRun }

type tagMoveParams tags.MoveOptions
type tagModeParams tags.ModeOptions

type tagDeleteParams tags.DeleteOptions

func (p tagDeleteParams) operationPreview() bool { return p.DryRun }

type trackCustomTagsParams struct {
	Track string `json:"track"`
}
type assignCustomTagsParams tags.AssignmentEdit

type batchCustomTagsParams struct {
	Tracks []string `json:"tracks"`
}

type batchAssignCustomTagsParams tags.BatchOptions

func (p batchAssignCustomTagsParams) operationPreview() bool { return p.DryRun }

type tagReconcileParams tags.ReconcileOptions

func (p tagReconcileParams) operationPreview() bool { return p.DryRun }

type createTagPlaylistParams tags.CreateTagPlaylistOptions

func (p createTagPlaylistParams) operationPreview() bool { return p.DryRun }

func (p createTagPlaylistParams) operationCollectionRead() bool { return p.DryRun }

type deleteTagPlaylistParams tags.DeleteTagPlaylistOptions

type reconcileTagPlaylistsParams tags.ReconcileTagPlaylistsOptions

func (s *Server) reconcileTagPlaylists(ctx context.Context, d *sql.DB) error {
	_, err := tags.ReconcilePlaylists(ctx, d, s.config.LibraryDir, "")
	return err
}

func (s *Server) reconcileTagPlaylistsDB(ctx context.Context) error {
	managed, err := tags.ManagedPlaylistIDs(ctx, s.config.LibraryDir)
	if err != nil || len(managed) == 0 {
		return err
	}
	_, err = s.database(ctx, func(d *sql.DB) (any, error) {
		return nil, s.reconcileTagPlaylists(ctx, d)
	})
	return err
}

func (p assignCustomTagsParams) validate() error {
	return tags.ValidateAssignment(tags.AssignmentEdit(p))
}

func tagEditOperation[P interface{ edit() tags.Edit }](s *Server, name string, required []string, category bool) operation {
	before := func(ctx context.Context, p P, _ *boundOperation) error {
		return tags.CheckEdit(ctx, s.config.LibraryDir, p.edit(), category)
	}
	return defineChecked(name, "collection", required, before, func(ctx context.Context, p P) (any, error) {
		if category {
			return tags.EditCategory(ctx, s.config.LibraryDir, p.edit())
		}
		return tags.EditValue(ctx, s.config.LibraryDir, p.edit())
	})
}

func (s *Server) tagDeleteOperation(category bool) operation {
	name := "tag.value.delete"
	if category {
		name = "tag.category.delete"
	}
	before := func(ctx context.Context, p tagDeleteParams, _ *boundOperation) error {
		return tags.CheckDelete(ctx, s.config.LibraryDir, tags.DeleteOptions(p), category)
	}
	return defineChecked(name, "collection", []string{"id", "revision"}, before, func(ctx context.Context, p tagDeleteParams) (any, error) {
		result, err := tags.Delete(ctx, s.config.LibraryDir, tags.DeleteOptions(p), category)
		if err != nil || p.DryRun {
			return result, err
		}
		if err := s.reconcileTagPlaylistsDB(ctx); err != nil {
			return nil, err
		}
		return result, nil
	})
}

func (s *Server) tagMoveOperation(category bool) operation {
	name := "tag.value.move"
	if category {
		name = "tag.category.move"
	}
	before := func(ctx context.Context, p tagMoveParams, _ *boundOperation) error {
		return tags.CheckMove(ctx, s.config.LibraryDir, tags.MoveOptions(p), category)
	}
	return defineChecked(name, "collection", []string{"id", "revision"}, before, func(ctx context.Context, p tagMoveParams) (any, error) {
		return tags.Move(ctx, s.config.LibraryDir, tags.MoveOptions(p), category)
	})
}

func (s *Server) tagOperations() []operation {
	return []operation{
		defineCollectionRead("tag.category.list", nil, func(ctx context.Context, _ emptyParams) (any, error) {
			return tags.List(ctx, s.config.LibraryDir)
		}),
		defineChecked("tag.reconcile", "collection", []string{"revision"}, func(ctx context.Context, p tagReconcileParams, _ *boundOperation) error {
			return tags.CheckReconciliation(ctx, s.config.LibraryDir, tags.ReconcileOptions(p))
		}, func(ctx context.Context, p tagReconcileParams) (any, error) {
			result, err := tags.Reconcile(ctx, s.config.LibraryDir, tags.ReconcileOptions(p))
			if err != nil || p.DryRun {
				return result, err
			}
			if err := s.reconcileTagPlaylistsDB(ctx); err != nil {
				return nil, err
			}
			return result, nil
		}),
		tagEditOperation[tagCategoryCreateParams](s, "tag.category.create", []string{"name", "revision"}, true),
		tagEditOperation[tagCategoryUpdateParams](s, "tag.category.update", []string{"id", "name", "revision"}, true),
		s.tagDeleteOperation(true),
		s.tagMoveOperation(true),
		defineChecked("tag.category.mode", "collection", []string{"id", "mode", "revision"}, func(ctx context.Context, p tagModeParams, _ *boundOperation) error {
			return tags.CheckMode(ctx, s.config.LibraryDir, tags.ModeOptions(p))
		}, func(ctx context.Context, p tagModeParams) (any, error) {
			return tags.SetMode(ctx, s.config.LibraryDir, tags.ModeOptions(p))
		}),
		tagEditOperation[tagValueCreateParams](s, "tag.value.create", []string{"category", "name", "revision"}, false),
		tagEditOperation[tagValueUpdateParams](s, "tag.value.update", []string{"id", "name", "revision"}, false),
		s.tagDeleteOperation(false),
		s.tagMoveOperation(false),
		defineChecked("tag.value.merge", "collection", []string{"id", "into", "revision"}, func(ctx context.Context, p tagMergeParams, _ *boundOperation) error {
			return tags.CheckMerge(ctx, s.config.LibraryDir, tags.MergeOptions(p))
		}, func(ctx context.Context, p tagMergeParams) (any, error) {
			result, err := tags.MergeValue(ctx, s.config.LibraryDir, tags.MergeOptions(p))
			if err != nil || p.DryRun {
				return result, err
			}
			if err := s.reconcileTagPlaylistsDB(ctx); err != nil {
				return nil, err
			}
			return result, nil
		}),
		defineCollectionRead("tag.playlist.list", nil, func(ctx context.Context, _ emptyParams) (any, error) {
			return s.database(ctx, func(d *sql.DB) (any, error) {
				return tags.ListPlaylists(ctx, d, s.config.LibraryDir)
			})
		}),
		defineChecked("tag.playlist.create", "collection", []string{"name", "query"}, func(ctx context.Context, p createTagPlaylistParams, _ *boundOperation) error {
			return tags.CheckCreatePlaylist(ctx, s.config.LibraryDir, tags.CreateTagPlaylistOptions(p))
		}, func(ctx context.Context, p createTagPlaylistParams) (any, error) {
			return s.withDatabase(ctx, p.DryRun, func(d *sql.DB) (any, error) {
				return tags.CreatePlaylist(ctx, d, s.config.LibraryDir, tags.CreateTagPlaylistOptions(p))
			})
		}),
		defineChecked("tag.playlist.delete", "collection", []string{"id"}, func(ctx context.Context, p deleteTagPlaylistParams, _ *boundOperation) error {
			return tags.CheckDeletePlaylist(ctx, s.config.LibraryDir, tags.DeleteTagPlaylistOptions(p))
		}, func(ctx context.Context, p deleteTagPlaylistParams) (any, error) {
			return s.database(ctx, func(d *sql.DB) (any, error) {
				return tags.DeletePlaylist(ctx, d, s.config.LibraryDir, tags.DeleteTagPlaylistOptions(p))
			})
		}),
		define("tag.playlist.reconcile", true, nil, func(ctx context.Context, p reconcileTagPlaylistsParams) (any, error) {
			return s.database(ctx, func(d *sql.DB) (any, error) {
				return tags.ReconcilePlaylists(ctx, d, s.config.LibraryDir, p.ID)
			})
		}),
		defineCollectionRead("track.custom-tags.inspect", []string{"track"}, func(ctx context.Context, p trackCustomTagsParams) (any, error) {
			return s.database(ctx, func(d *sql.DB) (any, error) { return tags.InspectTrack(ctx, d, s.config.LibraryDir, p.Track) })
		}),
		defineCollectionRead("track.custom-tags.batch-inspect", []string{"tracks"}, func(ctx context.Context, p batchCustomTagsParams) (any, error) {
			return s.database(ctx, func(d *sql.DB) (any, error) { return tags.InspectBatch(ctx, d, s.config.LibraryDir, p.Tracks) })
		}),
		defineChecked("track.custom-tags.batch-update", "collection", []string{"tracks", "revision", "add", "remove"}, func(ctx context.Context, p batchAssignCustomTagsParams, _ *boundOperation) error {
			_, err := s.database(ctx, func(d *sql.DB) (any, error) {
				return nil, tags.CheckBatch(ctx, d, s.config.LibraryDir, tags.BatchOptions(p))
			})
			return err
		}, func(ctx context.Context, p batchAssignCustomTagsParams) (any, error) {
			return s.database(ctx, func(d *sql.DB) (any, error) {
				result, err := tags.AssignBatch(ctx, d, s.config.LibraryDir, tags.BatchOptions(p))
				if err != nil || p.DryRun {
					return result, err
				}
				if err := s.reconcileTagPlaylists(ctx, d); err != nil {
					return nil, err
				}
				return result, nil
			})
		}),
		defineChecked("track.custom-tags.update", "collection", []string{"track", "revision", "values"}, func(ctx context.Context, p assignCustomTagsParams, _ *boundOperation) error {
			_, err := s.database(ctx, func(d *sql.DB) (any, error) {
				return nil, tags.CheckAssignment(ctx, d, s.config.LibraryDir, tags.AssignmentEdit(p))
			})
			return err
		}, func(ctx context.Context, p assignCustomTagsParams) (any, error) {
			return s.database(ctx, func(d *sql.DB) (any, error) {
				result, err := tags.Assign(ctx, d, s.config.LibraryDir, tags.AssignmentEdit(p))
				if err != nil {
					return nil, err
				}
				if err := s.reconcileTagPlaylists(ctx, d); err != nil {
					return nil, err
				}
				return result, nil
			})
		}),
	}
}

func (p tagDeleteParams) operationCollectionRead() bool { return p.DryRun }

func (p batchAssignCustomTagsParams) operationCollectionRead() bool { return p.DryRun }

func (p tagReconcileParams) operationCollectionRead() bool { return p.DryRun }
