package track

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"

	"github.com/alexgorbatchev/engine-cli/internal/db"
)

// MetadataRevision identifies what an editor read, including the field values
// themselves so two writes in the same millisecond produce distinct revisions.
func MetadataRevision(t *db.Track) string {
	values, _ := json.Marshal([]any{
		t.ID, t.Path, t.Filename, t.LastEditTime,
		t.Title, t.Artist, t.Album, t.Genre, t.Comment, t.Label, t.Composer, t.Remixer,
		t.Year, t.Rating, t.Key, t.AlbumArtID, t.AlbumArt, t.AlbumArtSourceHash,
	})
	sum := sha256.Sum256(values)
	return hex.EncodeToString(sum[:])
}

func checkMetadataRevision(ctx context.Context, q db.Reader, id int64, expected string) error {
	current, err := db.ReadTrackByID(ctx, q, id)
	if err != nil {
		return err
	}
	if current == nil || MetadataRevision(current) != expected {
		return batchEditError("track_changed_since_view", "track information changed after it was opened")
	}
	return nil
}
