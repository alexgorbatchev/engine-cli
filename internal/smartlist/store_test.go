package smartlist

import (
	"database/sql"
	"errors"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/alexgorbatchev/engine-cli/internal/db"
	"github.com/alexgorbatchev/engine-cli/internal/db/dbtest"
	"github.com/alexgorbatchev/engine-cli/internal/progress"
)

func library(t *testing.T) *sql.DB {
	t.Helper()
	d, err := db.Open(filepath.Join(dbtest.Library(t, "rules-test"), "Database2", "m.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := d.Close(); err != nil {
			t.Error(err)
		}
	})
	return d
}
func document() Document {
	return Document{Match: "all", TimeZone: "UTC", Rules: []Rule{{Filter: "title", Condition: "contains", Value: "house"}}}
}
func requireCode(t *testing.T, err error, code string) {
	t.Helper()
	var failure *progress.Error
	if !errors.As(err, &failure) || failure.Code != code {
		t.Fatalf("got %v; want %s", err, code)
	}
}
func create(t *testing.T, d *sql.DB, name string, parent int64) string {
	t.Helper()
	id, err := Create(t.Context(), d, CreateOptions{Title: name, ParentID: parent, Document: document()})
	if err != nil {
		t.Fatal(err)
	}
	return id
}
func details(t *testing.T, d *sql.DB, id string) *Details {
	t.Helper()
	got, err := Get(t.Context(), d, id, "UTC")
	if err != nil {
		t.Fatal(err)
	}
	return got
}
func TestCreateMaintainsNativeSiblingChains(t *testing.T) {
	d := library(t)
	if _, err := db.CreatePlaylist(t.Context(), d, "Crates", 0, false); err != nil {
		t.Fatal(err)
	}
	first := create(t, d, "House", 0)
	second := create(t, d, "Techno", 0)
	child := create(t, d, "House", 1)
	if _, err := db.CreatePlaylist(t.Context(), d, "House", 0, false); err != nil {
		t.Fatal(err)
	}
	got := details(t, d, first)
	if got.Title != "House" || got.ReadOnly || got.Match != "all" || got.Rules[0].Value != "house" || got.Rules[0].OriginalIndex == nil || *got.Rules[0].OriginalIndex != 0 {
		t.Fatalf("unexpected details %#v", got)
	}
	for _, c := range []struct{ id, parent, next string }{{first, "", second}, {second, "", ""}, {child, "Crates;", ""}} {
		var parent, next, playlist string
		if err := d.QueryRow(`SELECT parentPlaylistPath,nextListUuid,nextPlaylistPath FROM Smartlist WHERE listUuid=?`, c.id).Scan(&parent, &next, &playlist); err != nil {
			t.Fatal(err)
		}
		if parent != c.parent || next != c.next || playlist != "" {
			t.Fatalf("broken placement %q: %q %q %q", c.id, parent, next, playlist)
		}
	}
	_, err := Create(t.Context(), d, CreateOptions{Title: "House", Document: document()})
	requireCode(t, err, "smartlist_name_conflict")
	var tail string
	if err := d.QueryRow(`SELECT nextListUuid FROM Smartlist WHERE listUuid=?`, second).Scan(&tail); err != nil {
		t.Fatal(err)
	}
	if tail != "" {
		t.Fatalf("failed insert altered tail %q", tail)
	}
}
func TestUpdatePreservesIdentityAndRefusesStaleWrites(t *testing.T) {
	d := library(t)
	id := create(t, d, "House", 0)
	before := details(t, d, id)
	var timestamp string
	if err := d.QueryRow(`SELECT lastEditTime FROM Smartlist WHERE listUuid=?`, id).Scan(&timestamp); err != nil {
		t.Fatal(err)
	}
	opts := UpdateOptions{UUID: id, Title: "  Deep house  ", Revision: before.Revision, Document: before.Document}
	opts.Rules = append([]Rule(nil), opts.Rules...)
	opts.Rules[0].Value = "deep"
	if err := Update(t.Context(), d, opts); err != nil {
		t.Fatal(err)
	}
	after := details(t, d, id)
	if after.Title != "Deep house" || after.Rules[0].Value != "deep" || after.Revision == before.Revision {
		t.Fatalf("bad update %#v", after)
	}
	var changed string
	if err := d.QueryRow(`SELECT lastEditTime FROM Smartlist WHERE listUuid=?`, id).Scan(&changed); err != nil {
		t.Fatal(err)
	}
	if changed != timestamp {
		t.Fatal("changed Desktop timestamp")
	}
	requireCode(t, Update(t.Context(), d, opts), "smartlist_changed")
	create(t, d, "Taken", 0)
	opts.Revision = after.Revision
	opts.Title = "Taken"
	requireCode(t, Update(t.Context(), d, opts), "smartlist_name_conflict")
	if !reflect.DeepEqual(details(t, d, id), after) {
		t.Fatal("failed update changed data")
	}
	opts.Title = " "
	requireCode(t, Update(t.Context(), d, opts), "smartlist_rules_invalid")
	opts.Title = "Valid"
	opts.UUID = "missing"
	requireCode(t, Update(t.Context(), d, opts), "smartlist_not_found")
}

func TestUpdateKeepsNativeEpochDayInOtherTimeZones(t *testing.T) {
	const dateRule = `{"col":"dateAdded","con":"BETWEEN","param":"0 AND 86399","v":"2.21.0"}`
	const raw = ` {"rv":1,"match":"all","rules":[{"col":"title","con":"LIKE","param":"'%house%'","v":"2.20.0"},` + dateRule + `]} `
	for _, tc := range []struct{ zone, date string }{
		{"UTC", "1970-01-01"},
		{"America/Los_Angeles", "1969-12-31"},
		{"Asia/Tokyo", "1970-01-01"},
	} {
		t.Run(tc.zone, func(t *testing.T) {
			ctx := t.Context()
			d := library(t)
			id := create(t, d, "Epoch", 0)
			if _, err := d.ExecContext(ctx, `UPDATE Smartlist SET rules=? WHERE listUuid=?`, raw, id); err != nil {
				t.Fatal(err)
			}
			saved, err := Get(ctx, d, id, tc.zone)
			if err != nil || saved.ReadOnly || saved.Rules[1].Value != tc.date {
				t.Fatalf("get got %#v, %v", saved, err)
			}
			if bounds := saved.DateAddedBounds; len(bounds) != 1 || bounds[1] != [2]int64{0, 86399} {
				t.Fatalf("date bounds got %v, want rule 1 at UTC midnight through 23:59:59", bounds)
			}
			preview := PreviewOptions{UUID: id, Revision: saved.Revision, Document: saved.Document}
			if _, err := Preview(ctx, d, "", preview); err != nil {
				t.Fatalf("preview unchanged: %v", err)
			}
			update := UpdateOptions{UUID: id, Title: "Renamed", Revision: saved.Revision, Document: saved.Document}
			if err := Update(ctx, d, update); err != nil {
				t.Fatalf("rename: %v", err)
			}
			title, unchanged, err := read(ctx, d, id)
			if err != nil || title != "Renamed" || unchanged != raw {
				t.Fatalf("renamed to %q with %q, %v", title, unchanged, err)
			}
			update.Revision = revision(title, unchanged)
			update.Rules = update.Rules[1:]
			if err := Update(ctx, d, update); err != nil {
				t.Fatalf("remove neighboring rule: %v", err)
			}
			_, after, err := read(ctx, d, id)
			if err != nil || after != `{"match":"all","rules":[`+dateRule+`],"rv":2}` {
				t.Fatalf("after removal got %q, %v", after, err)
			}
			update.Rules[0].Value = "1969-12-30"
			update.Rules[0].OriginalIndex = new(0)
			update.Revision = revision(title, after)
			if got := InvalidRule(Update(ctx, d, update)); got == nil || *got != (RuleError{Field: "value", Reason: "date"}) {
				t.Fatalf("new pre-epoch date: %v", got)
			}
		})
	}
}

func TestUpdateRecoversLengthFromOldClockOverflow(t *testing.T) {
	const raw = ` {"rv":2,"match":"all","rules":[{"col":"length","con":"<","param":"9007199254741019","v":"2.20.0"}]} `
	ctx := t.Context()
	d := library(t)
	id := create(t, d, "Length", 0)
	if _, err := d.ExecContext(ctx, `UPDATE Smartlist SET rules=? WHERE listUuid=?`, raw, id); err != nil {
		t.Fatal(err)
	}
	saved := details(t, d, id)
	if saved.ReadOnly || saved.Rules[0].Value != "9007199254741019" {
		t.Fatalf("unrecoverable saved length: %#v", saved)
	}
	if _, err := Preview(ctx, d, "", PreviewOptions{UUID: id, Revision: saved.Revision, Document: saved.Document}); err != nil {
		t.Fatalf("preview saved length: %v", err)
	}
	update := UpdateOptions{UUID: id, Title: "Renamed", Revision: saved.Revision, Document: saved.Document}
	if err := Update(ctx, d, update); err != nil {
		t.Fatalf("rename: %v", err)
	}
	title, unchanged, err := read(ctx, d, id)
	if err != nil || title != "Renamed" || unchanged != raw {
		t.Fatalf("renamed to %q with %q, %v", title, unchanged, err)
	}
	update.Revision = revision(title, unchanged)
	update.Rules[0].Value = "150119987579016:32"
	if got := InvalidRule(Update(ctx, d, update)); got == nil || *got != (RuleError{Field: "value", Reason: "too_large"}) {
		t.Fatalf("clock just over limit: %v", got)
	}
	update.Rules[0].Value = "150119987579016:31"
	if err := Update(ctx, d, update); err != nil {
		t.Fatalf("clock at limit: %v", err)
	}
	if got := details(t, d, id); got.ReadOnly || got.Rules[0].Value != "9007199254740991" {
		t.Fatalf("saved exact limit: %#v", got)
	}
}

func TestUnsupportedRulesCannotBeOverwritten(t *testing.T) {
	d := library(t)
	id := create(t, d, "Future", 0)
	const knownRule = `{"v":"2.20.0","col":"title","con":"LIKE","param":"'%house%'"}`
	const futureRule = `{"v":"3.0.0","col":"title","con":"LIKE","param":"'%house%'"}`
	for _, scenario := range []struct {
		name, reason string
		raw          any
		count        *int
		rules        []Rule
	}{
		{name: "NULL", reason: "smartlist_rules_unreadable", rules: []Rule{}},
		{name: "opaque", raw: "opaque", reason: "smartlist_rules_unreadable", rules: []Rule{}},
		{name: "future envelope", raw: `{"rv":99,"match":"all","rules":[]}`, reason: "smartlist_rules_newer_format", count: new(0), rules: []Rule{}},
		{
			name: "mixed versions", raw: `{"rv":2,"match":"all","rules":[` + futureRule + "," + knownRule + `]}`,
			reason: "smartlist_rules_newer_format", count: new(2),
			rules: []Rule{{OriginalIndex: new(1), Filter: "title", Condition: "contains", Value: "house"}},
		},
		{
			name: "malformed individual rule", raw: `{"rv":2,"match":"all","rules":[false,` + knownRule + `]}`,
			reason: "smartlist_rules_unreadable", count: new(2),
			rules: []Rule{{OriginalIndex: new(1), Filter: "title", Condition: "contains", Value: "house"}},
		},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			if _, err := d.Exec(`UPDATE Smartlist SET rules=? WHERE listUuid=?`, scenario.raw, id); err != nil {
				t.Fatal(err)
			}
			before := details(t, d, id)
			if !before.ReadOnly || before.Reason != scenario.reason ||
				!reflect.DeepEqual(before.RuleCount, scenario.count) || !reflect.DeepEqual(before.Rules, scenario.rules) {
				t.Fatalf("unexpected detail %#v", before)
			}
			requireCode(t, Update(t.Context(), d, UpdateOptions{UUID: id, Title: "Overwrite", Revision: before.Revision, Document: document()}), "smartlist_rules_read_only")
			var title string
			var raw any
			if err := d.QueryRow(`SELECT title,rules FROM Smartlist WHERE listUuid=?`, id).Scan(&title, &raw); err != nil {
				t.Fatal(err)
			}
			if title != "Future" || raw != scenario.raw {
				t.Fatal("read-only data changed")
			}
		})
	}
	_, err := Get(t.Context(), d, "missing", "UTC")
	requireCode(t, err, "smartlist_not_found")
	_, err = Get(t.Context(), d, id, "not/a-zone")
	requireCode(t, err, "smartlist_rules_invalid")
}
func TestCreateRefusesUnsafePlacement(t *testing.T) {
	for _, scenario := range []string{"missing-parent", "damaged", "old-schema", "blank", "invalid-rules"} {
		t.Run(scenario, func(t *testing.T) {
			d := library(t)
			opts := CreateOptions{Title: "New", Document: document()}
			code := "smartlist_rules_invalid"
			switch scenario {
			case "missing-parent":
				opts.ParentID = 99
				code = "smartlist_parent_not_found"
			case "damaged":
				id := create(t, d, "Existing", 0)
				if _, err := d.Exec(`UPDATE Smartlist SET parentPlaylistPath='Missing;' WHERE listUuid=?`, id); err != nil {
					t.Fatal(err)
				}
				code = "smartlist_paths_damaged"
			case "old-schema":
				if _, err := d.Exec(`DROP TABLE Smartlist`); err != nil {
					t.Fatal(err)
				}
				code = "smartlist_schema_unavailable"
			case "blank":
				opts.Title = " "
			case "invalid-rules":
				opts.Match = "invalid"
			}
			_, err := Create(t.Context(), d, opts)
			requireCode(t, err, code)
		})
	}
}

func TestCreateAfterNativeNullTerminal(t *testing.T) {
	d := library(t)
	if _, err := d.Exec(`INSERT INTO Smartlist(listUuid,title,parentPlaylistPath,nextPlaylistPath,nextListUuid,rules) VALUES('nullable','Existing',NULL,NULL,NULL,'opaque')`); err != nil {
		t.Fatal(err)
	}
	_, err := Create(t.Context(), d, CreateOptions{Title: "Existing", Document: document()})
	requireCode(t, err, "smartlist_name_conflict")
	id := create(t, d, "New", 0)
	var next string
	if err := d.QueryRow(`SELECT nextListUuid FROM Smartlist WHERE listUuid='nullable'`).Scan(&next); err != nil {
		t.Fatal(err)
	}
	if next != id {
		t.Fatalf("nullable terminal not linked: %q != %q", next, id)
	}
	inventory, err := db.ReadSmartlistInventory(t.Context(), d)
	if err != nil || len(inventory.Issues) > 0 {
		t.Fatalf("damaged inventory %#v: %v", inventory, err)
	}
}
