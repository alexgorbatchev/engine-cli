package track

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/alexgorbatchev/engine-cli/internal/progress"
)

func TestClassifyAudioPath(t *testing.T) {
	dir := t.TempDir()
	audio := filepath.Join(dir, "track.flac")
	if err := os.WriteFile(audio, []byte("flac"), 0644); err != nil {
		t.Fatal(err)
	}
	text := filepath.Join(dir, "notes.txt")
	if err := os.WriteFile(text, []byte("hi"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := ClassifyAudioPath(audio); err != nil {
		t.Fatalf("expected valid audio path, got %v", err)
	}
	if err := ClassifyAudioPath(filepath.Join(dir, "missing.mp3")); progress.ErrorCode(err) != "file_not_found" {
		t.Fatalf("expected file_not_found, got %v (%q)", err, progress.ErrorCode(err))
	}
	if err := ClassifyAudioPath(dir); progress.ErrorCode(err) != "path_is_directory" {
		t.Fatalf("expected path_is_directory, got %v (%q)", err, progress.ErrorCode(err))
	}
	if err := ClassifyAudioPath(text); progress.ErrorCode(err) != "unsupported_audio_format" {
		t.Fatalf("expected unsupported_audio_format, got %v (%q)", err, progress.ErrorCode(err))
	}
}

func TestListFilesConfinedAndRecursive(t *testing.T) {
	rootDir := t.TempDir()
	outsideDir := t.TempDir()
	realRoot, err := filepath.EvalSymlinks(rootDir)
	if err != nil {
		t.Fatal(err)
	}
	realOutside, err := filepath.EvalSymlinks(outsideDir)
	if err != nil {
		t.Fatal(err)
	}
	sub := filepath.Join(realRoot, "Promos")
	hidden := filepath.Join(realRoot, ".hidden")
	if err := os.MkdirAll(sub, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(hidden, 0755); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{
		filepath.Join(realRoot, "root.mp3"),
		filepath.Join(realRoot, "cover.jpg"),
		filepath.Join(realRoot, ".secret.mp3"),
		filepath.Join(sub, "deep.flac"),
		filepath.Join(hidden, "ignored.mp3"),
		filepath.Join(realOutside, "escape.mp3"),
	} {
		if err := os.WriteFile(p, []byte("data"), 0644); err != nil {
			t.Fatal(err)
		}
	}
	_ = os.Symlink(filepath.Join(realOutside, "escape.mp3"), filepath.Join(realRoot, "escape-link.mp3"))
	_ = os.Symlink(realOutside, filepath.Join(realRoot, "escape-dir"))

	roots := []FolderRoot{{Label: "Music", Path: realRoot}}

	audioFlat, err := ListFiles(roots, "", "audio", false)
	if err != nil {
		t.Fatalf("ListFiles flat failed: %v", err)
	}
	if len(audioFlat.Folders) != 1 || audioFlat.Folders[0].Name != "Promos" {
		t.Fatalf("expected only Promos folder, got %+v", audioFlat.Folders)
	}
	if len(audioFlat.Files) != 1 || audioFlat.Files[0].Name != "root.mp3" {
		t.Fatalf("expected only root.mp3, got %+v", audioFlat.Files)
	}

	audioRecursive, err := ListFiles(roots, realRoot, "audio", true)
	if err != nil {
		t.Fatalf("ListFiles recursive failed: %v", err)
	}
	if len(audioRecursive.Files) != 2 {
		t.Fatalf("expected 2 recursive audio files, got %+v", audioRecursive.Files)
	}

	subListing, err := ListFiles(roots, sub, "audio", false)
	if err != nil {
		t.Fatalf("ListFiles sub failed: %v", err)
	}
	if subListing.Parent != realRoot {
		t.Fatalf("expected parent %q, got %q", realRoot, subListing.Parent)
	}

	images, err := ListFiles(roots, realRoot, "image", false)
	if err != nil {
		t.Fatalf("ListFiles image failed: %v", err)
	}
	if len(images.Files) != 1 || images.Files[0].Name != "cover.jpg" {
		t.Fatalf("expected cover.jpg, got %+v", images.Files)
	}

	if _, err := ListFiles(roots, realOutside, "audio", false); progress.ErrorCode(err) != "folder_outside_roots" {
		t.Fatalf("expected folder_outside_roots, got %v", err)
	}
	if _, err := ListFiles(roots, filepath.Join(realRoot, "root.mp3"), "audio", false); progress.ErrorCode(err) != "not_a_directory" {
		t.Fatalf("expected not_a_directory, got %v", err)
	}
	if _, err := ListFiles(roots, filepath.Join(realRoot, "missing"), "audio", false); progress.ErrorCode(err) != "file_not_found" {
		t.Fatalf("expected file_not_found, got %v", err)
	}
	if _, err := ListFiles(nil, "", "audio", false); progress.ErrorCode(err) != "folder_outside_roots" {
		t.Fatalf("expected folder_outside_roots for empty roots, got %v", err)
	}
	if _, err := ListFiles(roots, "", "video", false); err == nil {
		t.Fatalf("expected invalid kind error")
	}
}
