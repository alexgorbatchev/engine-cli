package api

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"github.com/alexgorbatchev/engine-cli/internal/progress"
)

// A client can name a playlist that was deleted since it was listed; the code tells it why the import was refused.
func TestTrackAddReportsMissingPlaylist(t *testing.T) {
	s, lib := testAPI(t)
	raw := mustJSON(t, map[string]any{"paths": []string{filepath.Join(lib, "song.mp3")}, "to_playlist": "99"})
	_, _, err := s.RunOperation(context.Background(), "track.add", raw)
	var failure *progress.Error
	if !errors.As(err, &failure) || failure.Code != "playlist_not_found" {
		t.Fatalf("expected playlist_not_found, got %v", err)
	}
}
