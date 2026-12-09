package track

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/alexgorbatchev/engine-cli/internal/progress"
)

func strPtr(s string) *string { return &s }
func boolPtr(b bool) *bool    { return &b }

func TestSmartCasePreservesAcronymsDigitsAndMixedCase(t *testing.T) {
	d, libDir, _ := createTestDB(t)
	rows := []struct {
		id     int64
		title  string
		artist string
		album  string
	}{
		{1, "IN HELL I'LL BE IN GOOD COMPANY", "THE DEAD SOUTH", "PROMO PACK EP"},
		{2, "smells like teen spirit", "2CELLOS", "SCORE"},
		{3, "SAD BITCH", "IC3PEAK", "SKAZKA EP"},
		{4, "Midnight Pulse (feat. VCL)", "VCL", "Club Tools"},
		{5, "DON'T STOP IT'S O'CONNOR", "RAO & KELL", "1234"},
		{6, "I’LL BE AT THE CLUB OF LOVE", "deadmau5", "VIP MIX"},
	}
	for _, r := range rows {
		if _, err := d.Exec("INSERT INTO Track(id,title,artist,album,path) VALUES(?,?,?,?,?)",
			r.id, r.title, r.artist, r.album, fmt.Sprintf("%d.mp3", r.id)); err != nil {
			t.Fatal(err)
		}
	}

	opts := BatchTransformOptions{
		Library: true,
		Steps: []TransformStep{
			{Kind: "capitalize", Fields: []string{"title", "artist", "album"}, Recipe: "fix_case"},
		},
		DryRun: true,
	}
	plan, err := PreviewBatchTransform(t.Context(), d, libDir, opts)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, tr := range plan.Tracks {
		for _, ch := range tr.Changes {
			got[fmt.Sprintf("%d:%s", tr.TrackID, ch.Field)] = ch.After
		}
	}
	want := map[string]string{
		"1:title":  "In Hell I'll Be in Good Company",
		"1:artist": "The Dead South",
		"1:album":  "Promo Pack EP",
		"2:title":  "Smells Like Teen Spirit",
		"2:album":  "Score",
		"3:title":  "Sad Bitch",
		"3:album":  "Skazka EP",
		"5:title":  "Don't Stop It's O'Connor",
		"5:artist": "Rao & Kell",
		"6:title":  "I’ll Be at the Club of Love",
		"6:album":  "VIP Mix",
	}
	for k, w := range want {
		if got[k] != w {
			t.Errorf("change %s = %q, want %q", k, got[k], w)
		}
	}
	// Mixed case, digits, consonant acronyms (VCL), and non-letter values must stay untouched.
	for _, untouched := range []string{"2:artist", "3:artist", "4:title", "4:artist", "4:album", "5:album", "6:artist"} {
		if v, ok := got[untouched]; ok {
			t.Errorf("expected %s untouched, got %q", untouched, v)
		}
	}
}

func TestStackedPassesNormalizeFeaturingThenSmartTitleCase(t *testing.T) {
	d, libDir, _ := createTestDB(t)
	if _, err := d.Exec(`INSERT INTO Track(id,title,artist,path) VALUES(1,'MIDNIGHT PULSE (FT. VCL) [Official Music Video]','','1.mp3')`); err != nil {
		t.Fatal(err)
	}
	opts := BatchTransformOptions{
		Identifiers: []string{"1"},
		Steps: []TransformStep{
			{
				Kind:        "find_replace",
				Fields:      []string{"title"},
				Find:        `(?i)[\(\[]\s*official\s+(?:music\s+)?video\s*[\)\]]`,
				Replacement: strPtr(""),
				Mode:        "regex",
				TrimSpaces:  true,
			},
			{
				Kind:        "find_replace",
				Fields:      []string{"title"},
				Find:        `(?i)\b(?:featuring\b|feat\.|ft\.|feat\b|ft\b)`,
				Replacement: strPtr("feat."),
				Mode:        "regex",
			},
			{
				Kind:   "capitalize",
				Fields: []string{"title"},
				Recipe: "smart_title",
			},
		},
		DryRun: true,
	}
	plan, err := PreviewBatchTransform(t.Context(), d, libDir, opts)
	if err != nil {
		t.Fatal(err)
	}
	if !plan.CanApply || plan.ChangedTracks != 1 || plan.ChangedFields != 1 {
		t.Fatalf("unexpected plan: %+v", plan)
	}
	ch := plan.Tracks[0].Changes[0]
	if ch.After != "Midnight Pulse (feat. VCL)" {
		t.Fatalf("got %q, want %q", ch.After, "Midnight Pulse (feat. VCL)")
	}
	if ch.StepIndex == nil || *ch.StepIndex != 2 {
		t.Fatalf("step index = %v, want 2", ch.StepIndex)
	}
	opts.DryRun = false
	opts.PlanToken = plan.PlanToken
	res, err := ApplyBatchTransform(t.Context(), d, libDir, opts)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(res.TrackIDs, []int64{1}) || res.ChangedFields != 1 || !slices.Equal(res.Fields, []string{"title"}) {
		t.Fatalf("unexpected result: %+v", res)
	}
	var title string
	if err := d.QueryRow("SELECT title FROM Track WHERE id=1").Scan(&title); err != nil || title != "Midnight Pulse (feat. VCL)" {
		t.Fatalf("saved title=%q err=%v", title, err)
	}
}

func TestSplitArtistTitleAndAutoExcludedIssues(t *testing.T) {
	d, libDir, _ := createTestDB(t)
	if _, err := d.Exec(`
		INSERT INTO Track(id,title,artist,path) VALUES
		(1,'Dust Signal - Velocity Feral','','1.mp3'),
		(2,'Voltage Concrete - Extended Mix','Voltage Concrete','2.mp3'),
		(3,'- Missing Artist','','3.mp3'),
		(4,'Missing Title -','','4.mp3'),
		(5,'En Dash – Track Name','','5.mp3')
	`); err != nil {
		t.Fatal(err)
	}
	opts := BatchTransformOptions{
		Library: true,
		Steps:   []TransformStep{{Kind: "split_artist_title"}},
		DryRun:  true,
	}
	plan, err := PreviewBatchTransform(t.Context(), d, libDir, opts)
	if err != nil {
		t.Fatal(err)
	}
	// Tracks 1 and 5 apply (2 fields each = 4 valid changes); track 2 untouched; tracks 3 and 4 start excluded with errors!
	if !plan.CanApply || plan.ChangedTracks != 2 || plan.ChangedFields != 4 || plan.IssueFields != 2 {
		t.Fatalf("unexpected plan counts: canApply=%v tracks=%d fields=%d issues=%d", plan.CanApply, plan.ChangedTracks, plan.ChangedFields, plan.IssueFields)
	}
	byID := map[int64]TrackTransform{}
	for _, tr := range plan.Tracks {
		byID[tr.TrackID] = tr
	}
	if len(byID[2].Changes) != 0 {
		t.Fatalf("track 2 should not split when artist exists: %+v", byID[2].Changes)
	}
	if len(byID[3].Changes) != 1 || byID[3].Changes[0].ErrorCode != SplitArtistEmptyCode || !byID[3].Changes[0].Excluded {
		t.Fatalf("track 3 should start excluded with split artist error: %+v", byID[3].Changes)
	}
	if len(byID[4].Changes) != 1 || byID[4].Changes[0].ErrorCode != "metadata_title_required" || !byID[4].Changes[0].Excluded {
		t.Fatalf("track 4 should start excluded with title required error: %+v", byID[4].Changes)
	}

	// Applying writes ONLY the valid tracks (1 and 5) and leaves 3 and 4 untouched.
	opts.DryRun = false
	opts.PlanToken = plan.PlanToken
	res, err := ApplyBatchTransform(t.Context(), d, libDir, opts)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(res.TrackIDs, []int64{1, 5}) {
		t.Fatalf("applied track IDs = %v, want [1 5]", res.TrackIDs)
	}
	var title, artist string
	if err := d.QueryRow("SELECT title, artist FROM Track WHERE id=1").Scan(&title, &artist); err != nil || title != "Velocity Feral" || artist != "Dust Signal" {
		t.Fatalf("track 1 got %q / %q", artist, title)
	}
	if err := d.QueryRow("SELECT title, artist FROM Track WHERE id=3").Scan(&title, &artist); err != nil || title != "- Missing Artist" || artist != "" {
		t.Fatalf("track 3 was unexpectedly modified: %q / %q", artist, title)
	}
}

func TestFieldLevelExclusionAndPlaylistScope(t *testing.T) {
	d, libDir, _ := createTestDB(t)
	if _, err := d.Exec(`
		INSERT INTO Track(id,title,artist,path) VALUES
		(1,'OLD SONG','OLD ARTIST','1.mp3'),
		(2,'OLD TRACK','OLD BAND','2.mp3'),
		(3,'OLD OUTSIDE','OLD OTHER','3.mp3');
		INSERT INTO Playlist(id,title,parentListId,isPersisted,nextListId,lastEditTime,isExplicitlyExported) VALUES(10,'Crate',0,1,0,0,1);
		INSERT INTO PlaylistEntity(id,listId,trackId,databaseUuid,nextEntityId,membershipReference) VALUES
		(1,10,1,'u',2,0),
		(2,10,2,'u',0,0);
	`); err != nil {
		t.Fatal(err)
	}
	opts := BatchTransformOptions{
		PlaylistID: 10,
		Steps:      []TransformStep{{Kind: "capitalize", Fields: []string{"title", "artist"}, Recipe: "fix_case"}},
		Exclude: []TransformExclusion{
			{TrackID: 1, Field: "artist"},
			{TrackID: 2},
		},
		DryRun: true,
	}
	plan, err := PreviewBatchTransform(t.Context(), d, libDir, opts)
	if err != nil {
		t.Fatal(err)
	}
	if plan.SelectedTracks != 2 || plan.ChangedTracks != 1 || plan.ChangedFields != 1 || plan.ExcludedFields != 3 {
		t.Fatalf("unexpected counts: %+v", plan)
	}
	opts.DryRun = false
	opts.PlanToken = plan.PlanToken
	res, err := ApplyBatchTransform(t.Context(), d, libDir, opts)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(res.TrackIDs, []int64{1}) || res.ChangedFields != 1 {
		t.Fatalf("unexpected apply result: %+v", res)
	}
	var t1Title, t1Artist, t2Title, t3Title string
	_ = d.QueryRow("SELECT title, artist FROM Track WHERE id=1").Scan(&t1Title, &t1Artist)
	_ = d.QueryRow("SELECT title FROM Track WHERE id=2").Scan(&t2Title)
	_ = d.QueryRow("SELECT title FROM Track WHERE id=3").Scan(&t3Title)
	if t1Title != "Old Song" || t1Artist != "OLD ARTIST" || t2Title != "OLD TRACK" || t3Title != "OLD OUTSIDE" {
		t.Fatalf("unexpected saved values: %q %q %q %q", t1Title, t1Artist, t2Title, t3Title)
	}
}

func TestKeepAsWrittenDraftAddSaveAndRelease(t *testing.T) {
	d, libDir, _ := createTestDB(t)
	if _, err := d.Exec(`
		INSERT INTO Track(id,title,artist,path) VALUES
		(1,'Night Market','RAO & KELL','1.mp3'),
		(2,'Day Market','RAO & KELL','2.mp3')
	`); err != nil {
		t.Fatal(err)
	}
	// Step 1: Preview with draft addition "RAO & KELL" -> 0 track changes, 2 kept_as_written (draft), CanApply=true!
	opts := BatchTransformOptions{
		Library:          true,
		Steps:            []TransformStep{{Kind: "capitalize", Fields: []string{"artist"}, Recipe: "fix_case"}},
		KeepAsWrittenAdd: []string{"RAO & KELL"},
		DryRun:           true,
	}
	plan, err := PreviewBatchTransform(t.Context(), d, libDir, opts)
	if err != nil {
		t.Fatal(err)
	}
	if !plan.CanApply || plan.ChangedFields != 0 || len(plan.KeepAsWrittenAdd) != 1 || len(plan.KeptAsWritten) != 2 {
		t.Fatalf("unexpected spelling-only plan: %+v", plan)
	}
	if plan.KeptAsWritten[0].Source != "draft" || plan.KeptAsWritten[0].WouldBe != "Rao & Kell" || plan.KeptAsWritten[0].Spelling != "RAO & KELL" {
		t.Fatalf("unexpected kept match: %+v", plan.KeptAsWritten[0])
	}
	// Apply spelling-only plan
	opts.DryRun = false
	opts.PlanToken = plan.PlanToken
	res, err := ApplyBatchTransform(t.Context(), d, libDir, opts)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.TrackIDs) != 0 || !slices.Equal(res.KeepAsWrittenAdded, []string{"RAO & KELL"}) {
		t.Fatalf("unexpected spelling-only result: %+v", res)
	}
	// Step 2: New preview with no draft additions shows source="saved" and CanApply=false
	opts2 := BatchTransformOptions{
		Library: true,
		Steps:   []TransformStep{{Kind: "capitalize", Fields: []string{"artist"}, Recipe: "fix_case"}},
		DryRun:  true,
	}
	plan2, err := PreviewBatchTransform(t.Context(), d, libDir, opts2)
	if err != nil {
		t.Fatal(err)
	}
	if plan2.CanApply || len(plan2.KeptAsWritten) != 2 || plan2.KeptAsWritten[0].Source != "saved" {
		t.Fatalf("expected saved kept_as_written: %+v", plan2)
	}
	// Step 3: Release saved spelling -> changes return and Apply updates both DB and keep-as-written list!
	opts3 := BatchTransformOptions{
		Library:             true,
		Steps:               []TransformStep{{Kind: "capitalize", Fields: []string{"artist"}, Recipe: "fix_case"}},
		KeepAsWrittenRemove: []string{"RAO & KELL"},
		DryRun:              true,
	}
	plan3, err := PreviewBatchTransform(t.Context(), d, libDir, opts3)
	if err != nil {
		t.Fatal(err)
	}
	if !plan3.CanApply || plan3.ChangedFields != 2 || len(plan3.KeepAsWrittenRemove) != 1 || len(plan3.KeptAsWritten) != 0 {
		t.Fatalf("expected released spelling plan: %+v", plan3)
	}
	opts3.DryRun = false
	opts3.PlanToken = plan3.PlanToken
	res3, err := ApplyBatchTransform(t.Context(), d, libDir, opts3)
	if err != nil {
		t.Fatal(err)
	}
	if len(res3.TrackIDs) != 2 || !slices.Equal(res3.KeepAsWrittenRemoved, []string{"RAO & KELL"}) {
		t.Fatalf("unexpected release result: %+v", res3)
	}
	saved, err := ReadKeepAsWritten(t.Context(), libDir)
	if err != nil || len(saved) != 0 {
		t.Fatalf("keep-as-written after release: %v err=%v", saved, err)
	}
}

func TestTransformPipelineValidationAndHelpers(t *testing.T) {
	d, libDir, _ := createTestDB(t)
	if _, err := d.Exec(`INSERT INTO Track(id,title,artist,path) VALUES(1,'  Hello   World  ','turkish istanbul','1.mp3')`); err != nil {
		t.Fatal(err)
	}
	// Trim spaces + Turkish upper/title + legacy FindReplace/Capitalize with exclusions
	opts := BatchTransformOptions{
		Identifiers: []string{"1"},
		Steps: []TransformStep{
			{Kind: "trim_spaces", Fields: []string{"title"}},
			{Kind: "capitalize", Fields: []string{"artist"}, Recipe: "upper", Language: "tr"},
			{Kind: "capitalize", Fields: []string{"title"}, Recipe: "lower"},
			{Kind: "capitalize", Fields: []string{"title"}, Recipe: "title", Language: "nl"},
		},
		DryRun: true,
	}
	plan, err := PreviewBatchTransform(t.Context(), d, libDir, opts)
	if err != nil {
		t.Fatal(err)
	}
	if !plan.CanApply || plan.ChangedFields != 2 {
		t.Fatalf("unexpected plan: %+v", plan)
	}

	// Legacy capitalization with fix_case + exclude
	capOpts := CapitalizationOptions{
		Identifiers: []string{"1"},
		Fields:      []string{"title", "artist"},
		Recipe:      "fix_case",
		Exclude:     []TransformExclusion{{TrackID: 1, Field: "title"}},
		DryRun:      true,
	}
	capPlan, err := PreviewCapitalization(t.Context(), d, capOpts)
	if err != nil || !capPlan.CanApply || capPlan.ChangedFields != 1 {
		t.Fatalf("legacy fix_case plan=%+v err=%v", capPlan, err)
	}

	// Custom separator split with OnlyEmptyArtist=false
	splitOpts := BatchTransformOptions{
		Identifiers: []string{"1"},
		Steps: []TransformStep{
			{Kind: "find_replace", Fields: []string{"title"}, Find: "Hello   World", Replacement: strPtr("A :: B"), Mode: "literal", MatchCase: true},
			{Kind: "split_artist_title", Separator: " :: ", OnlyEmptyArtist: boolPtr(false)},
		},
		DryRun: true,
	}
	splitPlan, err := PreviewBatchTransform(t.Context(), d, libDir, splitOpts)
	if err != nil || !splitPlan.CanApply {
		t.Fatalf("custom split plan=%+v err=%v", splitPlan, err)
	}

	// Validation error matrix
	bad := []BatchTransformOptions{
		{Steps: []TransformStep{{Kind: "trim_spaces", Fields: []string{"title"}}}},
		{Library: true, PlaylistID: 1, Steps: []TransformStep{{Kind: "trim_spaces", Fields: []string{"title"}}}},
		{Identifiers: []string{""}, Steps: []TransformStep{{Kind: "trim_spaces", Fields: []string{"title"}}}},
		{PlaylistID: -1, Steps: []TransformStep{{Kind: "trim_spaces", Fields: []string{"title"}}}},
		{Library: true, Steps: nil},
		{Library: true, Steps: []TransformStep{{Kind: "unknown"}}},
		{Library: true, Steps: []TransformStep{{Kind: "find_replace", Fields: []string{"title"}, Find: "(", Replacement: strPtr(""), Mode: "regex"}}},
		{Library: true, Steps: []TransformStep{{Kind: "find_replace", Fields: []string{"title"}, Find: "a", Replacement: nil}}},
		{Library: true, Steps: []TransformStep{{Kind: "find_replace", Fields: []string{"title"}, Find: "", Replacement: strPtr("")}}},
		{Library: true, Steps: []TransformStep{{Kind: "find_replace", Fields: []string{"title"}, Find: "a", Replacement: strPtr(""), Mode: "bad"}}},
		{Library: true, Steps: []TransformStep{{Kind: "capitalize", Fields: []string{"title"}, Recipe: "bad"}}},
		{Library: true, Steps: []TransformStep{{Kind: "capitalize", Fields: []string{"title"}, Recipe: "fix_case", Language: "!!!"}}},
		{Library: true, Steps: []TransformStep{{Kind: "trim_spaces", Fields: []string{"path"}}}},
		{Library: true, Steps: []TransformStep{{Kind: "split_artist_title", Separator: strings.Repeat("x", 65)}}},
		{Library: true, Steps: []TransformStep{{Kind: "trim_spaces", Fields: []string{"title"}}}, Exclude: []TransformExclusion{{TrackID: 0}}},
		{Library: true, Steps: []TransformStep{{Kind: "trim_spaces", Fields: []string{"title"}}}, Exclude: []TransformExclusion{{TrackID: 1, Field: "path"}}},
		{Library: true, Steps: []TransformStep{{Kind: "trim_spaces", Fields: []string{"title"}}}, KeepAsWrittenAdd: []string{""}},
		{Library: true, Steps: []TransformStep{{Kind: "trim_spaces", Fields: []string{"title"}}}, KeepAsWrittenRemove: []string{strings.Repeat("a", 600)}},
	}
	for i, b := range bad {
		if err := b.Validate(); err == nil {
			t.Errorf("bad case %d unexpectedly passed Validate", i)
		}
	}
	if _, err := PreviewBatchTransform(t.Context(), nil, libDir, opts); err == nil {
		t.Fatal("nil db accepted")
	}
	if _, err := ApplyBatchTransform(t.Context(), nil, libDir, opts); err == nil {
		t.Fatal("nil db accepted on apply")
	}
	if _, err := PreviewBatchTransform(t.Context(), d, libDir, BatchTransformOptions{
		PlaylistID: 9999,
		Steps:      []TransformStep{{Kind: "trim_spaces", Fields: []string{"title"}}},
		DryRun:     true,
	}); progress.ErrorCode(err) != "not_found" {
		t.Fatalf("missing playlist err=%v", err)
	}
	// Corrupted keep-as-written.json fails read explicitly
	badKeepPath := filepath.Join(libDir, ".engine-cli", "keep-as-written.json")
	_ = os.MkdirAll(filepath.Dir(badKeepPath), 0o700)
	_ = os.WriteFile(badKeepPath, []byte("{bad"), 0o600)
	if _, err := ReadKeepAsWritten(t.Context(), libDir); err == nil {
		t.Fatal("corrupt keep-as-written JSON accepted")
	}
	// Cancelled context
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := ReadKeepAsWritten(canceled, libDir); err == nil {
		t.Fatal("canceled context accepted")
	}
}
