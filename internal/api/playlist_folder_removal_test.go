package api

import (
	"database/sql"
	"testing"

	"github.com/alexgorbatchev/engine-cli/internal/playlist"
)

func TestRemovingAFolderTogetherWithItsChildReportsBothDeleted(t *testing.T) {
	s, _ := testAPI(t)
	s.config.CheckSystem = allowDesktopCheck
	ctx := t.Context()
	if _, err := s.database(ctx, func(d *sql.DB) (any, error) {
		return d.ExecContext(ctx, "INSERT INTO Playlist(id,title,parentListId) VALUES(2,'Folder',0),(3,'Child',2),(4,'Grandchild',3)")
	}); err != nil {
		t.Fatal(err)
	}
	removed, historyID, err := s.RunOperation(ctx, "playlist.rm", mustJSON(t, map[string]any{"identifiers": []string{"2", "4"}, "force": true}))
	if err != nil || historyID == "" {
		t.Fatalf("remove history %q: %v", historyID, err)
	}
	result := removed.(*playlist.BatchDeleteResult)
	if result.Count != 2 || result.Deleted[0].ID != 2 || result.Deleted[1].ID != 4 {
		t.Fatalf("result %+v", result)
	}
}
