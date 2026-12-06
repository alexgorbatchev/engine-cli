package history

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"

	"zombiezen.com/go/sqlite"
	"zombiezen.com/go/sqlite/sqlitex"
)

// taggedAudio binds a file replacement to the track that wrote it. Other tracks
// can point to the same file and can change in the same reviewed tag edit.
type taggedAudio struct {
	Path     string `json:"path"`
	Track    int64  `json:"track"`
	OriginDB string `json:"origin_database"`
	OriginID int64  `json:"origin_track"`
}

// RecordTaggedAudio saves the row identity before a tag write publishes its
// file. Only an actual change in the file snapshots participates in Undo.
func RecordTaggedAudio(ctx context.Context, tx *sql.Tx, id int64, path string) error {
	r, _ := ctx.Value(recorderKey{}).(*recorder)
	if r == nil {
		return ctx.Err()
	}
	audio := taggedAudio{Path: path, Track: id}
	err := tx.QueryRowContext(ctx, `
		SELECT coalesce(originDatabaseUuid, ''), coalesce(originTrackId, 0)
		FROM Track WHERE id=?
	`, id).Scan(&audio.OriginDB, &audio.OriginID)
	if err != nil || audio.OriginDB == "" || audio.OriginID <= 0 {
		return err
	}
	return recordTaggedAudio(ctx, []taggedAudio{audio})
}

func recordTaggedAudio(ctx context.Context, audio []taggedAudio) error {
	r, _ := ctx.Value(recorderKey{}).(*recorder)
	if r == nil || len(audio) == 0 {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.entry.TaggedAudio = append(r.entry.TaggedAudio, audio...)
	return writeEntry(r.dir, r.entry)
}

// reconcileTaggedAudio updates the final database image, so the preview and
// apply see the same result even when the undone record never changed fileBytes.
// The final row must still name the exact file restored by the plan.
func (p *undoPlan) reconcileTaggedAudio(ctx context.Context, dir, engine string) (func(), error) {
	if len(p.taggedAudio) == 0 {
		return nil, nil
	}
	image, planned := p.databases[engine]
	if !planned {
		image = engine
	}
	if image == "" || (!planned && p.expectedDB[engine] == "") {
		p.taggedAudio = nil
		return nil, nil
	}
	edits, err := p.taggedAudioSizes(ctx, dir, image)
	if err != nil || len(edits) == 0 {
		return nil, err
	}
	var cleanup func()
	if !planned {
		work, err := os.MkdirTemp("", "engine-undo-audio-")
		if err != nil {
			return nil, err
		}
		cleanup = func() { os.RemoveAll(work) }
		image = filepath.Join(work, "m.db")
		if err := copyDatabase(ctx, engine, image); err != nil {
			cleanup()
			return nil, err
		}
		digest, err := fingerprint(ctx, image)
		if err != nil || digest != p.expectedDB[engine] {
			cleanup()
			if err != nil {
				return nil, err
			}
			return nil, undoConflict("database changed while preparing the restored audio size")
		}
	}
	if err := setTaggedAudioSizes(ctx, image, edits); err != nil {
		if cleanup != nil {
			cleanup()
		}
		return nil, err
	}
	p.databases[engine] = image
	return cleanup, nil
}

func (p *undoPlan) taggedAudioSizes(ctx context.Context, dir, image string) (map[int64]int64, error) {
	c, err := open(ctx, image, sqlite.OpenReadOnly)
	if err != nil {
		return nil, err
	}
	defer c.Close()
	edits := make(map[int64]int64)
	matched := p.taggedAudio[:0]
	for _, audio := range p.taggedAudio {
		info, err := os.Stat(filepath.Join(dir, "objects", p.files[audio.Path].Hash))
		if err != nil {
			return nil, err
		}
		err = sqlitex.ExecuteTransient(c, `
			SELECT path, fileBytes FROM Track
			WHERE id=? AND originDatabaseUuid=? AND originTrackId=?
		`, &sqlitex.ExecOptions{
			Args: []any{audio.Track, audio.OriginDB, audio.OriginID},
			ResultFunc: func(s *sqlite.Stmt) error {
				stored := s.ColumnText(0)
				if stored == "" {
					return nil
				}
				if !filepath.IsAbs(stored) {
					stored = filepath.Join(p.library, stored)
				}
				if filepath.Clean(stored) != audio.Path {
					return nil
				}
				matched = append(matched, audio)
				if size := s.ColumnInt64(1); size > 0 && size != info.Size() {
					edits[audio.Track] = info.Size()
				}
				return nil
			},
		})
		if err != nil {
			return nil, err
		}
	}
	p.taggedAudio = matched
	return edits, nil
}

func setTaggedAudioSizes(ctx context.Context, image string, edits map[int64]int64) (err error) {
	c, err := open(ctx, image, sqlite.OpenReadWrite)
	if err != nil {
		return err
	}
	defer func() {
		if closeErr := c.Close(); err == nil {
			err = closeErr
		}
	}()
	return withoutTriggers(c, func() error {
		for id, size := range edits {
			if err := sqlitex.ExecuteTransient(c, "UPDATE Track SET fileBytes=? WHERE id=?", &sqlitex.ExecOptions{Args: []any{size, id}}); err != nil {
				return err
			}
		}
		return nil
	})
}
