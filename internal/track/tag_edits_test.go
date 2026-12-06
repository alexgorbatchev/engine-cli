package track

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/alexgorbatchev/engine-cli/internal/acquire"
	"github.com/alexgorbatchev/engine-cli/internal/progress"
)

// tagEditFixture serves tag-track inspections from a table of each file's
// tags and records the arguments of every update.
type tagEditFixture struct {
	t       *testing.T
	d       *sql.DB
	lib     string
	tags    map[string]acquire.Inspection
	updates [][]string
	// fail names a file whose update fails; tool fails every inspection.
	fail, tool string
}

func (f *tagEditFixture) run(_ context.Context, name string, args ...string) ([]byte, error) {
	switch name {
	case "tag-track":
		path := args[len(args)-1]
		if f.tool != "" {
			return nil, &progress.Error{Code: f.tool, Cause: errors.New("fixture: tag-track missing")}
		}
		if slices.Contains(args, "inspect") {
			inspection := f.tags[filepath.Base(path)]
			return json.Marshal(acquire.TagResult{Status: "success", Results: []acquire.TagFile{{Status: "success", Inspection: &inspection}}})
		}
		if filepath.Base(path) == f.fail {
			return nil, errors.New("fixture: write refused")
		}
		f.updates = append(f.updates, args)
		output := filepath.Join(args[slices.Index(args, "--out-dir")+1], "tagged.mp3")
		if err := os.WriteFile(output, []byte("tagged"), 0o600); err != nil {
			f.t.Fatal(err)
		}
		return json.Marshal(acquire.TagResult{Status: "success", Results: []acquire.TagFile{{Status: "success", OutputFile: output}}})
	case "ffmpeg":
		return []byte("SHA256=same"), nil
	case "ffprobe":
		return []byte(`{"format":{"tags":{"title":"New"}},"streams":[{"codec_type":"audio","codec_name":"mp3"}]}`), nil
	}
	f.t.Fatalf("unexpected %s", name)
	return nil, nil
}

func (f *tagEditFixture) options() TagEditOptions {
	return TagEditOptions{Library: f.lib, Runner: f.run}
}

func newTagEditFixture(t *testing.T) *tagEditFixture {
	t.Helper()
	d, lib, _ := createTestDB(t)
	f := &tagEditFixture{t: t, d: d, lib: lib, tags: map[string]acquire.Inspection{}}
	for i, name := range []string{"a.mp3", "b.mp3", "c.mp3"} {
		if err := os.WriteFile(filepath.Join(lib, name), []byte("audio"), 0o644); err != nil {
			t.Fatal(err)
		}
		f.tags[name] = acquire.Inspection{Title: "Old " + name, Artist: "Artist", Album: "Album", Genre: "House", Date: "2020", Comment: "promo"}
		if _, err := d.Exec(`INSERT INTO Track(id,title,path) VALUES(?,?,?)`, i+1, "Track "+name, name); err != nil {
			t.Fatal(err)
		}
	}
	return f
}

func text(value string) *string { return &value }

// titleEdits changes each Title, repeats b's Artist as it already is, and clears c's Comment.
func titleEdits() []TagEdit {
	return []TagEdit{
		{Identifier: "1", Title: text("New a")},
		{Identifier: "2", Title: text("New b"), Artist: text("Artist")},
		{Identifier: "3", Title: text("New c"), Comment: text("")},
	}
}

func TestTagEditsReviewOnlyChangedFieldsFromTheFiles(t *testing.T) {
	f := newTagEditFixture(t)
	plan, err := PreviewTagEdits(context.Background(), f.d, titleEdits(), f.options())
	if err != nil {
		t.Fatal(err)
	}
	if plan.ChangedFiles != 3 || plan.ChangedFields != 4 || plan.ClearedFields != 1 || !plan.CanApply || plan.PlanToken == "" {
		t.Fatalf("plan %+v", plan)
	}
	if got := plan.Files[1]; got.TrackID != 2 || got.Path != "b.mp3" || len(got.Changes) != 1 || got.Changes[0] != (TagChange{Field: "title", Before: "Old b.mp3", After: "New b"}) {
		t.Fatalf("file b %+v", got)
	}
	if got := plan.Files[2].Changes; len(got) != 2 || got[1] != (TagChange{Field: "comment", Before: "promo", After: ""}) {
		t.Fatalf("file c changes %+v", got)
	}
	if len(f.updates) != 0 {
		t.Fatalf("the review wrote %v", f.updates)
	}
	again, err := PreviewTagEdits(context.Background(), f.d, titleEdits(), f.options())
	if err != nil || again.PlanToken != plan.PlanToken {
		t.Fatalf("an unchanged review produced another token: %v", err)
	}
	// A file read again after it changed binds a different token.
	if err := os.WriteFile(filepath.Join(f.lib, "a.mp3"), []byte("audio, edited elsewhere"), 0o644); err != nil {
		t.Fatal(err)
	}
	if changed, _ := PreviewTagEdits(context.Background(), f.d, titleEdits(), f.options()); changed.PlanToken == plan.PlanToken {
		t.Fatal("a changed file kept the token")
	}
}

func TestTagEditsWriteExactlyTheReviewedFieldsInPlace(t *testing.T) {
	f := newTagEditFixture(t)
	ctx, edits := context.Background(), titleEdits()
	plan, err := PreviewTagEdits(ctx, f.d, edits, f.options())
	if err != nil {
		t.Fatal(err)
	}
	result, err := ApplyTagEdits(ctx, f.d, edits, plan.PlanToken, f.options())
	if err != nil || result.Status != "success" || result.Succeeded != 3 || !slices.Equal(result.TrackIDs, []int64{1, 2, 3}) {
		t.Fatalf("result %+v %v", result, err)
	}
	for i, args := range f.updates {
		joined := strings.Join(args, " ")
		// Only the reviewed fields reach tag-track, and never with a lookup.
		if !strings.Contains(joined, "--title New") || !strings.Contains(joined, "--no-lookup") || slices.ContainsFunc([]string{"--artist", "--album", "--genre", "--date"}, func(flag string) bool { return strings.Contains(joined, flag) }) {
			t.Fatalf("update %d args %v", i, args)
		}
		if (i == 2) != strings.Contains(joined, "--comment") {
			t.Fatalf("update %d comment args %v", i, args)
		}
	}
	for _, name := range []string{"a.mp3", "b.mp3", "c.mp3"} {
		if data, err := os.ReadFile(filepath.Join(f.lib, name)); err != nil || string(data) != "tagged" {
			t.Fatalf("%s not written in place: %q %v", name, data, err)
		}
	}
}

func TestTagEditsRefuseStaleAndUnchangedReviews(t *testing.T) {
	f := newTagEditFixture(t)
	ctx, edits := context.Background(), titleEdits()
	var code *progress.Error
	if err := CheckTagEdits(ctx, f.d, edits, "stale", f.options()); !errors.As(err, &code) || code.Code != "file_tags_plan_stale" {
		t.Fatalf("stale token %v", err)
	}
	if err := CheckTagEdits(ctx, f.d, edits, "", f.options()); err == nil {
		t.Fatal("applied without a review")
	}
	same := []TagEdit{{Identifier: "1", Title: text("Old a.mp3")}}
	plan, err := PreviewTagEdits(ctx, f.d, same, f.options())
	if err != nil || plan.CanApply {
		t.Fatalf("unchanged plan %+v %v", plan, err)
	}
	if _, err := ApplyTagEdits(ctx, f.d, same, plan.PlanToken, f.options()); !errors.As(err, &code) || code.Code != "file_tags_unchanged" {
		t.Fatalf("unchanged apply %v", err)
	}
	if len(f.updates) != 0 {
		t.Fatalf("a refused review wrote %v", f.updates)
	}
}

func TestTagEditsReportEachFileThatFails(t *testing.T) {
	f := newTagEditFixture(t)
	ctx := context.Background()
	if err := os.Remove(filepath.Join(f.lib, "c.mp3")); err != nil {
		t.Fatal(err)
	}
	edits := append(titleEdits(), TagEdit{Identifier: "99", Title: text("Ghost")})
	plan, err := PreviewTagEdits(ctx, f.d, edits, f.options())
	if err != nil {
		t.Fatal(err)
	}
	if plan.ChangedFiles != 2 || plan.Files[2].ErrorCode != "file_not_found" || plan.Files[3].ErrorCode != "not_found" {
		t.Fatalf("plan %+v", plan.Files)
	}
	f.fail = "b.mp3"
	result, err := ApplyTagEdits(ctx, f.d, edits, plan.PlanToken, f.options())
	if err != nil || result.Status != "partial" || result.Succeeded != 1 || result.Failed != 1 || result.Files[1].Error == "" {
		t.Fatalf("partial result %+v %v", result, err)
	}
	// Every changed file failing fails the job, keeping the per-file results.
	f.fail = "a.mp3"
	only := []TagEdit{{Identifier: "1", Title: text("Again")}}
	plan, err = PreviewTagEdits(ctx, f.d, only, f.options())
	if err != nil {
		t.Fatal(err)
	}
	var code *progress.Error
	if result, err := ApplyTagEdits(ctx, f.d, only, plan.PlanToken, f.options()); !errors.As(err, &code) || code.Code != "batch_failed" || result.Status != "failed" {
		t.Fatalf("all failed %+v %v", result, err)
	}
}

func TestTagEditsValidateBeforeReadingFiles(t *testing.T) {
	f := newTagEditFixture(t)
	f.tool = "tool_unavailable"
	ctx := context.Background()
	var code *progress.Error
	for _, edits := range [][]TagEdit{
		nil,
		{{Identifier: " "}},
		{{Identifier: "1"}, {Identifier: "1"}},
		{{Identifier: "1", Date: text("next friday")}},
		make([]TagEdit, MaxTagEdits+1),
	} {
		if _, err := PreviewTagEdits(ctx, f.d, edits, f.options()); err == nil {
			t.Fatalf("accepted %+v", edits)
		}
	}
	if _, err := PreviewTagEdits(ctx, f.d, []TagEdit{{Identifier: "1", Date: text("next friday")}}, f.options()); !errors.As(err, &code) || code.Code != "invalid_tag_date" {
		t.Fatalf("date code %v", err)
	}
	for _, date := range []string{"", "2024", "2024-05", "2024-05-17"} {
		if err := ValidateTagEdits([]TagEdit{{Identifier: "1", Date: text(date)}}); err != nil {
			t.Fatalf("refused date %q: %v", date, err)
		}
	}
	// A missing tool fails the whole review, so the dock can offer the Engine update.
	if _, err := PreviewTagEdits(ctx, f.d, titleEdits(), f.options()); !errors.As(err, &code) || code.Code != "tool_unavailable" {
		t.Fatalf("missing tool %v", err)
	}
}

func TestTagEditsThreeTitlesPreserveOtherEmbeddedTagsInRealFiles(t *testing.T) {
	for _, tool := range []string{"ffmpeg", "ffprobe", "tag-track"} {
		if _, err := exec.LookPath(tool); err != nil {
			if os.Getenv("ENGINE_CLI_REQUIRE_REAL_FILE_TAG_TESTS") == "true" {
				t.Fatalf("%s is required for real-file tag tests: %v", tool, err)
			}
			t.Skipf("%s not available on PATH: %v", tool, err)
		}
	}
	d, lib, _ := createTestDB(t)
	ctx := context.Background()

	type sample struct {
		name     string
		codec    []string
		before   acquire.Inspection
		newTitle string
		curated  string
	}
	samples := []sample{
		{
			name:     "one.mp3",
			codec:    []string{"-c:a", "libmp3lame", "-b:a", "192k"},
			before:   acquire.Inspection{Title: "Old One", Artist: "Amélie & Co.", Album: "Night Sessions", Genre: "Deep House", Date: "2021", Comment: "promo vinyl"},
			newTitle: "New One (Club Mix)",
			curated:  "Curated One",
		},
		{
			name:     "two.flac",
			codec:    []string{"-c:a", "flac"},
			before:   acquire.Inspection{Title: "Old Two", Artist: "DJ Kölsch", Album: "1989", Genre: "Melodic Techno", Date: "2017-09-22", Comment: "club edit"},
			newTitle: "New Two (Extended)",
			curated:  "Curated Two",
		},
		{
			name:     "three.m4a",
			codec:    []string{"-c:a", "aac", "-b:a", "192k"},
			before:   acquire.Inspection{Title: "Old Three", Artist: "Björk", Album: "Homogenic", Genre: "Electronic", Date: "1997-09-22", Comment: "master"},
			newTitle: "New Three (Dub)",
			curated:  "Curated Three",
		},
	}

	originalsDir := t.TempDir()
	type snapshot struct {
		path      string
		origCopy  string
		mode      os.FileMode
		modTime   int64
		size      int64
		inspected acquire.Inspection
		probed    map[string]string
	}
	snapshots := make([]snapshot, len(samples))

	realRunner := func(ctx context.Context, name string, args ...string) ([]byte, error) {
		return exec.CommandContext(ctx, name, args...).Output()
	}

	var updateCalls [][]string
	recordingRunner := func(ctx context.Context, name string, args ...string) ([]byte, error) {
		if name == "tag-track" && slices.Contains(args, "update") {
			updateCalls = append(updateCalls, slices.Clone(args))
		}
		return exec.CommandContext(ctx, name, args...).Output()
	}

	inspect := func(path string) acquire.Inspection {
		t.Helper()
		res, err := (acquire.Client{Runner: realRunner}).Tags(ctx, "inspect", path, "", acquire.TagOptions{})
		if err != nil || len(res.Results) != 1 || res.Results[0].Inspection == nil {
			t.Fatalf("inspect %s: %+v %v", path, res, err)
		}
		return *res.Results[0].Inspection
	}

	edits := make([]TagEdit, len(samples))
	for i, s := range samples {
		path := filepath.Join(lib, s.name)
		args := []string{
			"-v", "error", "-y",
			"-f", "lavfi", "-i", "sine=frequency=440:duration=1",
		}
		args = append(args, s.codec...)
		args = append(args,
			"-metadata", "title="+s.before.Title,
			"-metadata", "artist="+s.before.Artist,
			"-metadata", "album="+s.before.Album,
			"-metadata", "genre="+s.before.Genre,
			"-metadata", "date="+s.before.Date,
			"-metadata", "comment="+s.before.Comment,
			path,
		)
		if out, err := exec.CommandContext(ctx, "ffmpeg", args...).CombinedOutput(); err != nil {
			t.Fatalf("ffmpeg %s: %v: %s", s.name, err, out)
		}
		if err := os.Chmod(path, 0o644); err != nil {
			t.Fatal(err)
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		origCopy := filepath.Join(originalsDir, s.name)
		if err := os.WriteFile(origCopy, raw, 0o600); err != nil {
			t.Fatal(err)
		}
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		beforeInspected := inspect(path)
		beforeProbed, err := probeEmbeddedTags(ctx, realRunner, path)
		if err != nil {
			t.Fatalf("ffprobe %s: %v", s.name, err)
		}
		for _, field := range []string{"artist", "album", "genre", "date"} {
			if beforeProbed[field] == "" {
				t.Fatalf("%s missing initial %s in ffprobe: %+v", s.name, field, beforeProbed)
			}
		}
		if beforeInspected.Artist == "" || beforeInspected.Album == "" || beforeInspected.Genre == "" || beforeInspected.Date == "" {
			t.Fatalf("%s missing initial fields in tag-track inspect: %+v", s.name, beforeInspected)
		}
		if _, err := d.Exec(`INSERT INTO Track(id,title,artist,path,fileBytes) VALUES(?,?,?,?,?)`, i+1, s.curated, "Curated Artist", s.name, info.Size()); err != nil {
			t.Fatal(err)
		}
		snapshots[i] = snapshot{
			path:      path,
			origCopy:  origCopy,
			mode:      info.Mode().Perm(),
			modTime:   info.ModTime().UnixNano(),
			size:      info.Size(),
			inspected: beforeInspected,
			probed:    beforeProbed,
		}
		edits[i] = TagEdit{Identifier: strconv.Itoa(i + 1), Title: text(s.newTitle)}
	}

	opts := TagEditOptions{Library: lib, Runner: recordingRunner}
	plan, err := PreviewTagEdits(ctx, d, edits, opts)
	if err != nil {
		t.Fatalf("PreviewTagEdits: %v", err)
	}
	if plan.ChangedFiles != 3 || plan.ChangedFields != 3 || plan.ClearedFields != 0 || plan.ChangedTracks != 0 || !plan.CanApply || plan.PlanToken == "" {
		t.Fatalf("plan=%+v", plan)
	}
	if len(updateCalls) != 0 {
		t.Fatalf("review invoked update: %v", updateCalls)
	}
	for i, file := range plan.Files {
		want := TagChange{Field: "title", Before: snapshots[i].inspected.Title, After: samples[i].newTitle}
		if len(file.Changes) != 1 || file.Changes[0] != want || len(file.TrackChanges) != 0 {
			t.Fatalf("plan file %d=%+v want single title change %+v", i, file, want)
		}
		info, err := os.Stat(snapshots[i].path)
		if err != nil {
			t.Fatal(err)
		}
		if info.ModTime().UnixNano() != snapshots[i].modTime || info.Size() != snapshots[i].size {
			t.Fatalf("review modified %s", samples[i].name)
		}
	}

	result, err := ApplyTagEdits(ctx, d, edits, plan.PlanToken, opts)
	if err != nil || result.Status != "success" || result.Succeeded != 3 || result.Failed != 0 || result.UpdatedTracks != 0 {
		t.Fatalf("ApplyTagEdits result=%+v err=%v", result, err)
	}
	if len(updateCalls) != 3 {
		t.Fatalf("expected 3 tag-track update calls, got %d: %v", len(updateCalls), updateCalls)
	}
	for i, args := range updateCalls {
		if !slices.Contains(args, "--no-lookup") || !slices.Contains(args, "--title") {
			t.Fatalf("update %d missing --no-lookup or --title: %v", i, args)
		}
		for _, forbidden := range []string{"--artist", "--album", "--genre", "--date", "--comment"} {
			if slices.Contains(args, forbidden) {
				t.Fatalf("update %d unexpectedly passed %s: %v", i, forbidden, args)
			}
		}
	}

	for i, s := range samples {
		snap := snapshots[i]
		info, err := os.Stat(snap.path)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != snap.mode {
			t.Fatalf("%s mode changed from %o to %o", s.name, snap.mode, info.Mode().Perm())
		}
		if err := VerifyAudioPreserved(ctx, realRunner, snap.origCopy, snap.path); err != nil {
			t.Fatalf("%s audio stream changed: %v", s.name, err)
		}
		afterInspected := inspect(snap.path)
		if afterInspected.Title != s.newTitle {
			t.Fatalf("%s inspected title=%q want %q", s.name, afterInspected.Title, s.newTitle)
		}
		for _, pair := range []struct {
			field         string
			before, after string
		}{
			{"artist", snap.inspected.Artist, afterInspected.Artist},
			{"album", snap.inspected.Album, afterInspected.Album},
			{"genre", snap.inspected.Genre, afterInspected.Genre},
			{"date", snap.inspected.Date, afterInspected.Date},
			{"comment", snap.inspected.Comment, afterInspected.Comment},
		} {
			if !bytes.Equal([]byte(pair.before), []byte(pair.after)) {
				t.Fatalf("%s tag-track %s bytes changed: before=%x (%q) after=%x (%q)", s.name, pair.field, pair.before, pair.before, pair.after, pair.after)
			}
		}

		afterProbed, err := probeEmbeddedTags(ctx, realRunner, snap.path)
		if err != nil {
			t.Fatalf("ffprobe after %s: %v", s.name, err)
		}
		if afterProbed["title"] != s.newTitle {
			t.Fatalf("%s ffprobe title=%q want %q", s.name, afterProbed["title"], s.newTitle)
		}
		for _, field := range []string{"artist", "album", "genre", "date", "comment"} {
			if !bytes.Equal([]byte(snap.probed[field]), []byte(afterProbed[field])) {
				t.Fatalf("%s ffprobe %s bytes changed: before=%x (%q) after=%x (%q)", s.name, field, snap.probed[field], snap.probed[field], afterProbed[field], afterProbed[field])
			}
		}

		var dbTitle string
		if err := d.QueryRow(`SELECT title FROM Track WHERE id=?`, i+1).Scan(&dbTitle); err != nil {
			t.Fatal(err)
		}
		// A file tag write refreshes the edited track info fields from the file.
		if dbTitle != s.newTitle {
			t.Fatalf("%s Track.title=%q want written %q", s.name, dbTitle, s.newTitle)
		}
	}

	entries, err := os.ReadDir(lib)
	if err != nil {
		t.Fatal(err)
	}
	var audioFiles []string
	for _, entry := range entries {
		if !entry.IsDir() {
			audioFiles = append(audioFiles, entry.Name())
		}
	}
	slices.Sort(audioFiles)
	if !slices.Equal(audioFiles, []string{"one.mp3", "three.m4a", "two.flac"}) {
		t.Fatalf("unexpected audio files in library: %v", audioFiles)
	}
}

// probeEmbeddedTags reads a file's embedded tags with ffprobe, independently of
// tag-track, as lowercase keys with the year standing in for a missing date.
func probeEmbeddedTags(ctx context.Context, runner func(context.Context, string, ...string) ([]byte, error), path string) (map[string]string, error) {
	probe, err := probeUpgrade(ctx, runner, path)
	if err != nil {
		return nil, err
	}
	tags := map[string]string{}
	for _, stream := range probe.Streams {
		if stream.CodecType == "audio" {
			mergeUpgradeTags(tags, stream.Tags)
		}
	}
	mergeUpgradeTags(tags, probe.Format.Tags)
	if tags["date"] == "" && tags["year"] != "" {
		tags["date"] = tags["year"]
	}
	return tags, nil
}
