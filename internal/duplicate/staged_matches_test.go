package duplicate

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/alexgorbatchev/engine-cli/internal/fingerprint"
)

func TestStagedMatcherExactFingerprintAndMetadata(t *testing.T) {
	libDir := t.TempDir()
	d := library(t)
	audio1 := []byte("exact-audio-bytes-001")
	audio2 := []byte("different-encoding-bytes-002")
	path1 := filepath.Join(libDir, "Music", "track1.mp3")
	path2 := filepath.Join(libDir, "Music", "track2.flac")
	if err := os.MkdirAll(filepath.Dir(path1), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path1, audio1, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path2, audio2, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`INSERT INTO Track(id,title,artist,album,length,bitrate,fileType,path,fileBytes) VALUES
		(10,'Six Day War','Colonel Bagshot','',298,320,'mp3','Music/track1.mp3',?),
		(20,'Night Market','Vesper','',349,192,'flac','Music/track2.flac',?)`, len(audio1), len(audio2)); err != nil {
		t.Fatal(err)
	}

	// Build a synthetic fingerprint cache with identical informative raw words for track2 & a staged copy.
	sha2, err := hashFileSHA256(path2)
	if err != nil {
		t.Fatal(err)
	}
	stagedFPPath := filepath.Join(t.TempDir(), "staged-fp.mp3")
	if err := os.WriteFile(stagedFPPath, []byte("reencoded-vesper-bytes"), 0o600); err != nil {
		t.Fatal(err)
	}
	shaStagedFP, err := hashFileSHA256(stagedFPPath)
	if err != nil {
		t.Fatal(err)
	}
	words := make([]uint32, 40)
	for i := range words {
		words[i] = uint32(i+1) * 2654435761
	}
	fpAudio := fingerprint.Audio{Profile: fingerprint.Profile, Duration: 349, Raw: words}
	if err := fingerprint.Save(t.Context(), libDir, fingerprint.Index{sha2: fpAudio, shaStagedFP: fpAudio}); err != nil {
		t.Fatal(err)
	}

	matcher, err := NewStagedMatcher(t.Context(), d, libDir)
	if err != nil {
		t.Fatal(err)
	}

	// 1. Exact byte match (even when filename-only title has no tags).
	stagedExact := filepath.Join(t.TempDir(), "1079190_unknown.mp3")
	if err := os.WriteFile(stagedExact, audio1, 0o600); err != nil {
		t.Fatal(err)
	}
	exactMatches := matcher.Match(t.Context(), stagedExact, "", 0, "", "1079190_unknown.mp3", 298)
	if len(exactMatches) != 1 || exactMatches[0].TrackID != 10 || exactMatches[0].Kind != "exact" {
		t.Fatalf("exactMatches = %+v", exactMatches)
	}

	// 2. Fingerprint match (different bytes, cached fingerprint matches track 20).
	fpMatches := matcher.Match(t.Context(), stagedFPPath, shaStagedFP, 0, "", "untagged.mp3", 349)
	if len(fpMatches) != 1 || fpMatches[0].TrackID != 20 || fpMatches[0].Kind != "fingerprint" {
		t.Fatalf("fpMatches = %+v", fpMatches)
	}

	// 3. Metadata match via "Artist - Title" fallback when artist tag is blank.
	metaMatches := matcher.Match(t.Context(), "", "", 0, "", "Colonel Bagshot - Six Day War (KUSHT Edit).mp3", 298)
	if len(metaMatches) != 1 || metaMatches[0].TrackID != 10 || metaMatches[0].Kind != "metadata" {
		t.Fatalf("metaMatches = %+v", metaMatches)
	}

	// 4. Multi-match sorting: exact > fingerprint > metadata.
	if matchKindRank("exact") <= matchKindRank("fingerprint") || matchKindRank("fingerprint") <= matchKindRank("metadata") || matchKindRank("metadata") <= matchKindRank("other") {
		t.Fatal("matchKindRank ordering broken")
	}
	if got := resolveCollectionPath(libDir, ""); got != "" {
		t.Fatalf("expected empty path, got %q", got)
	}
	if got := resolveCollectionPath(libDir, path1); got != path1 {
		t.Fatalf("expected abs path %q, got %q", path1, got)
	}
	if got := resolveCollectionPath(libDir, filepath.Join("Music", "track1.mp3")); got != path1 {
		t.Fatalf("expected rel path %q, got %q", path1, got)
	}

	// 5. Nil matcher returns nil safely.
	var nilMatcher *StagedMatcher
	if got := nilMatcher.Match(t.Context(), "", "", 0, "A", "B", 10); got != nil {
		t.Fatalf("nilMatcher returned %+v", got)
	}
}
