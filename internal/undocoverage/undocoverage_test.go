package undocoverage

import (
	"encoding/json"
	"reflect"
	"testing"
)

func TestOfDerivesScopeFromEffects(t *testing.T) {
	tests := []struct {
		name    string
		effects []Effect
		want    Coverage
	}{
		{
			name:    "collection values",
			effects: []Effect{RestoresValues(3, UnitTrack)},
			want:    Coverage{Scope: ScopeCollection, SingleRecord: true, Effects: []Effect{{KindRestoresValues, 3, UnitTrack}}},
		},
		{
			name:    "added and removed rows",
			effects: []Effect{RemovesAdded(1, UnitPlaylist), RestoresRemoved(2, UnitTrack)},
			want:    Coverage{Scope: ScopeCollection, SingleRecord: true, Effects: []Effect{{KindRemovesAdded, 1, UnitPlaylist}, {KindRestoresRemoved, 2, UnitTrack}}},
		},
		{
			name:    "files only",
			effects: []Effect{RestoresFileContents(4), DeletesCreatedFiles(1), RestoresDeletedFiles(2), MovesFilesBack(5)},
			want: Coverage{Scope: ScopeFiles, SingleRecord: true, Effects: []Effect{
				{KindRestoresFileContents, 4, UnitFile}, {KindDeletesCreatedFiles, 1, UnitFile},
				{KindRestoresDeletedFiles, 2, UnitFile}, {KindMovesFilesBack, 5, UnitFile},
			}},
		},
		{
			name:    "databases and files",
			effects: []Effect{DeletesCreatedFiles(2), RestoresValues(2, UnitPath)},
			want:    Coverage{Scope: ScopeBoth, SingleRecord: true, Effects: []Effect{{KindDeletesCreatedFiles, 2, UnitFile}, {KindRestoresValues, 2, UnitPath}}},
		},
		{
			name:    "zero counts are left out",
			effects: []Effect{RestoresDeletedFiles(0), RestoresRemoved(1, UnitTrack)},
			want:    Coverage{Scope: ScopeCollection, SingleRecord: true, Effects: []Effect{{KindRestoresRemoved, 1, UnitTrack}}},
		},
		{
			name:    "nothing changes",
			effects: []Effect{RestoresValues(0, UnitTrack), MovesFilesBack(0)},
			want:    None(),
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := Of(tt.effects...); !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("Of() = %+v, want %+v", got, tt.want)
			}
		})
	}
}

func TestCoverageJSONShape(t *testing.T) {
	tests := []struct {
		name     string
		coverage Coverage
		want     string
	}{
		{"none", None(), `{"scope":"none","single_record":false,"effects":[]}`},
		{
			"both",
			Of(DeletesCreatedFiles(41), RestoresValues(41, UnitPath)),
			`{"scope":"both","single_record":true,"effects":[{"kind":"deletes_created_files","count":41,"unit":"file"},{"kind":"restores_values","count":41,"unit":"path"}]}`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			raw, err := json.Marshal(tt.coverage)
			if err != nil {
				t.Fatal(err)
			}
			if string(raw) != tt.want {
				t.Fatalf("JSON = %s, want %s", raw, tt.want)
			}
		})
	}
}
