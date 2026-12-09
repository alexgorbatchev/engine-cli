package api

import (
	"context"
	"database/sql"
	"fmt"

	"github.com/alexgorbatchev/engine-cli/internal/db"
	"github.com/alexgorbatchev/engine-cli/internal/playlist"
	"github.com/alexgorbatchev/engine-cli/internal/progress"
	"github.com/alexgorbatchev/engine-cli/internal/tags"
)

type createPlaylistParams struct {
	Name   string `json:"name"`
	Parent string `json:"parent"`
	Folder bool   `json:"folder"`
}
type removePlaylistParams struct {
	Identifier string `json:"identifier"`
	Force      bool   `json:"force"`
}
type movePlaylistParams struct {
	Identifier string `json:"identifier"`
	To         string `json:"to"`
	Before     string `json:"before"`
}
type renamePlaylistParams struct {
	Identifier string `json:"identifier"`
	Title      string `json:"title"`
}
type membershipParams struct {
	Playlist string   `json:"playlist"`
	Tracks   []string `json:"tracks"`
}
type moveMembershipParams struct {
	From   string   `json:"from"`
	To     string   `json:"to"`
	Tracks []string `json:"tracks"`
}
type playlistAnalysisStatusParams struct {
	PlaylistID int64 `json:"playlist_id"`
}

func (s *Server) playlistOperations() []operation {
	return append(s.smartlistRuleOperations(), []operation{
		s.renameSmartlistOperation(),
		s.removeSmartlistOperation(),
		s.moveSmartlistOperation(),
		s.importPlaylistOperation(),
		s.exportPlaylistOperation(),
		s.reorderPlaylistOperation(),
		defineCollectionRead("playlist.list", nil, func(ctx context.Context, _ emptyParams) (any, error) {
			return s.database(ctx, func(d *sql.DB) (any, error) { return playlist.GetPlaylistHierarchy(ctx, d) })
		}),
		defineCollectionRead("playlist.tree", nil, func(ctx context.Context, _ emptyParams) (any, error) {
			return s.database(ctx, func(d *sql.DB) (any, error) {
				tree, err := playlist.GetTree(ctx, d)
				if err != nil {
					return nil, err
				}
				managed, err := tags.ManagedPlaylistIDs(ctx, s.config.LibraryDir)
				if err != nil {
					return nil, err
				}
				playlist.MarkTagPlaylists(tree, managed)
				return tree, nil
			})
		}),
		s.detailOperation("playlist"),
		defineCollectionRead("playlist.analysis.status", []string{"playlist_id"}, func(ctx context.Context, p playlistAnalysisStatusParams) (any, error) {
			return s.withDatabase(ctx, true, func(d *sql.DB) (any, error) { return playlist.AnalysisStatus(ctx, d, p.PlaylistID) })
		}),
		define("playlist.rename", true, []string{"identifier", "title"}, func(ctx context.Context, p renamePlaylistParams) (any, error) {
			return s.database(ctx, func(d *sql.DB) (any, error) { return playlist.RenamePlaylist(ctx, d, p.Identifier, p.Title) })
		}),
		define("playlist.create", true, []string{"name"}, func(ctx context.Context, p createPlaylistParams) (any, error) {
			return s.database(ctx, func(d *sql.DB) (any, error) { return playlist.CreatePlaylist(ctx, d, p.Name, p.Parent, p.Folder) })
		}),
		define("playlist.rm", true, []string{"identifier"}, func(ctx context.Context, p removePlaylistParams) (any, error) {
			return s.database(ctx, func(d *sql.DB) (any, error) {
				deleted, err := playlist.DeletePlaylist(ctx, d, p.Identifier, p.Force)
				if err != nil {
					return nil, err
				}
				if err := tags.PruneDeletedPlaylists(ctx, d, s.config.LibraryDir); err != nil {
					return nil, err
				}
				return deleted, nil
			})
		}),
		define("playlist.move", true, []string{"identifier"}, func(ctx context.Context, p movePlaylistParams) (any, error) {
			return s.database(ctx, func(d *sql.DB) (any, error) {
				pl, parent, err := playlist.MovePlaylist(ctx, d, p.Identifier, p.To, p.Before)
				return map[string]any{"playlist": pl, "parent": parent}, err
			})
		}),
		s.membershipOperation("playlist.track.add"),
		s.membershipOperation("playlist.track.rm"),
		define("playlist.track.move", true, []string{"from", "to", "tracks"}, func(ctx context.Context, p moveMembershipParams) (any, error) {
			return s.database(ctx, func(d *sql.DB) (any, error) {
				if err := s.rejectTagPlaylistEdit(ctx, d, p.From); err != nil {
					return nil, err
				}
				if err := s.rejectTagPlaylistEdit(ctx, d, p.To); err != nil {
					return nil, err
				}
				return batch(ctx, "playlist.track.move", p.Tracks, func(ctx context.Context, id string) (membershipMove, error) {
					from, to, tr, err := playlist.MoveTrackBetweenPlaylists(ctx, d, p.From, p.To, id)
					if err != nil {
						return membershipMove{}, err
					}
					return membershipMove{FromPlaylistID: from.ID, ToPlaylistID: to.ID, TrackID: tr.ID}, nil
				})
			})
		}),
	}...)
}

func (s *Server) rejectTagPlaylistEdit(ctx context.Context, d *sql.DB, identifier string) error {
	managed, err := tags.ManagedPlaylistIDs(ctx, s.config.LibraryDir)
	if err != nil || len(managed) == 0 {
		return err
	}
	target, err := db.FindPlaylist(ctx, d, identifier)
	if err != nil || target == nil {
		return err
	}
	if _, ok := managed[target.ID]; ok {
		return &progress.Error{
			Code:  "tag_playlist_read_only",
			Cause: fmt.Errorf("playlist %q is kept by tags; change tags instead", target.Title),
		}
	}
	return nil
}

func (s *Server) membershipOperation(name string) operation {
	return define(name, true, []string{"playlist", "tracks"}, func(ctx context.Context, p membershipParams) (any, error) {
		return s.database(ctx, func(d *sql.DB) (any, error) {
			if err := s.rejectTagPlaylistEdit(ctx, d, p.Playlist); err != nil {
				return nil, err
			}
			return batch(ctx, name, p.Tracks, func(ctx context.Context, id string) (membershipChange, error) {
				run := playlist.AddTrackToPlaylist
				if name == "playlist.track.rm" {
					run = playlist.RemoveTrackFromPlaylist
				}
				pl, tr, err := run(ctx, d, p.Playlist, id)
				if err != nil {
					return membershipChange{}, err
				}
				return membershipChange{PlaylistID: pl.ID, TrackID: tr.ID}, nil
			})
		})
	})
}
