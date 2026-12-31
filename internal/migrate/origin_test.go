package migrate

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"

	"github.com/nateranda/djtools/rbxml"
)

// Tracks copied from other libraries keep those libraries' IDs as their origin, which may repeat each other and this
// library's row IDs. Memberships name the origin pair; everything else names the row.
func TestExportIdentifiesTracksByRowAndMembershipsByOrigin(t *testing.T) {
	for _, tt := range []struct {
		name       string
		statements []string
		want       map[string]bool
	}{
		{"origin IDs swapped between rows", []string{
			"UPDATE Track SET originDatabaseUuid='usb', originTrackId=4 WHERE id=1",
			"UPDATE Track SET originDatabaseUuid='other', originTrackId=1 WHERE id=4",
			"UPDATE PlaylistEntity SET databaseUuid='usb', trackId=4 WHERE trackId=1",
			"UPDATE PlaylistEntity SET databaseUuid='other', trackId=1 WHERE trackId=4 AND databaseUuid='scoped'",
		}, map[string]bool{"Relative": true, "Absolute": true}},
		{"one origin ID in two origin libraries", []string{
			"UPDATE Track SET originDatabaseUuid='usb', originTrackId=7 WHERE id=1",
			"UPDATE Track SET originDatabaseUuid='other', originTrackId=7 WHERE id=2",
			"UPDATE PlaylistEntity SET databaseUuid='usb', trackId=7 WHERE trackId=1",
			"UPDATE PlaylistEntity SET databaseUuid='other', trackId=7 WHERE trackId=2",
		}, map[string]bool{"Relative": true, "Absolute": true}},
		{"member whose origin is not in the library", []string{
			"UPDATE PlaylistEntity SET databaseUuid='gone' WHERE listId=2 AND trackId=2",
		}, map[string]bool{"Relative": true}},
		{"member naming a row ID that is another library's origin", []string{
			"UPDATE PlaylistEntity SET databaseUuid='gone', trackId=1 WHERE listId=2 AND trackId=2",
		}, map[string]bool{"Relative": true}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			source, _ := scopedFixture(t)
			d, err := sql.Open("sqlite", filepath.Join(source, "Database2", "m.db"))
			if err != nil {
				t.Fatal(err)
			}
			defer d.Close()
			for _, statement := range tt.statements {
				if _, err := d.Exec(statement); err != nil {
					t.Fatal(err)
				}
			}
			report, err := Export(context.Background(), Options{Source: source, Target: t.TempDir(), Playlists: []string{"2"}})
			if err != nil {
				t.Fatal(err)
			}
			doc, err := rbxml.OpenDocument(report.XML)
			if err != nil {
				t.Fatal(err)
			}
			got := map[string]bool{}
			for _, track := range doc.Collection.Tracks {
				got[track.Name] = true
			}
			set := (*(*doc.Playlists.Node.Nodes)[0].Nodes)[0]
			if len(got) != len(tt.want) || int(set.Entries) != len(tt.want) || report.Exported != len(tt.want) {
				t.Fatalf("tracks=%v entries=%d report=%+v", got, set.Entries, report)
			}
			for name := range tt.want {
				if !got[name] {
					t.Fatalf("tracks=%v, want %v", got, tt.want)
				}
			}
		})
	}
}
