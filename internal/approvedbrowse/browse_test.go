package approvedbrowse

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/alexgorbatchev/engine-cli/internal/testtemp"
)

func createDir(t *testing.T, parent, name string) string {
	t.Helper()
	path := filepath.Join(parent, name)
	if err := os.Mkdir(path, 0700); err != nil {
		t.Fatal(err)
	}
	return path
}

func createFile(t *testing.T, parent, name string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(parent, name), nil, 0600); err != nil {
		t.Fatal(err)
	}
}

func physicalTemp(t *testing.T) string {
	t.Helper()
	testtemp.UseDisk(t) // Browsing refuses system locations such as /dev/shm.
	path, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return path
}

func TestApprovedLocationsAndEntries(t *testing.T) {
	base := physicalTemp(t)
	music := createDir(t, base, "Music")
	folder := createDir(t, music, "Playlists")
	hidden := createDir(t, music, ".private")
	system := createDir(t, music, "System Volume Information")
	outside := createDir(t, base, "Music-other")
	approved := createDir(t, base, "Approved")
	unapproved := createDir(t, base, "Unapproved")
	fixed := createDir(t, base, "Fixed")
	for _, name := range []string{"Friday.XML", "Saturday.m3u", "Sunday.m3u8", "audio.mp3", ".hidden.xml"} {
		createFile(t, music, name)
	}
	if runtime.GOOS != "windows" {
		if err := os.Symlink(outside, filepath.Join(music, "Linked folder")); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(filepath.Join(music, "Friday.XML"), filepath.Join(music, "Linked file.xml")); err != nil {
			t.Fatal(err)
		}
	}
	locations := configuredLocations([]string{music, hidden, system, music}, []string{approved, fixed}, func(dir *os.Root, _ uint64) bool {
		return dir.Name() == approved || dir.Name() == unapproved
	})
	places, err := locations.List(t.Context(), Request{Kind: "import"})
	if err != nil || len(places.Roots) != 2 || places.Roots[0].Path != music ||
		places.Roots[1] != (Place{approved, "Approved"}) || len(places.Entries) != 0 {
		t.Fatalf("approved places = %+v, %v", places, err)
	}
	got, err := locations.List(t.Context(), Request{Kind: "import", Root: music, Path: music})
	if err != nil || len(got.Entries) != 4 || got.Parent != "" || got.Entries[1].Path != folder || !got.Entries[1].Directory {
		t.Fatalf("import entries = %+v, %v", got, err)
	}
	got, err = locations.List(t.Context(), Request{Kind: "export", Root: music, Path: music})
	if err != nil || len(got.Entries) != 1 || got.Entries[0].Path != folder {
		t.Fatalf("export entries = %+v, %v", got, err)
	}
	got, err = locations.List(t.Context(), Request{Kind: "export", Root: music, Path: folder})
	if err != nil || got.Parent != music || len(got.Entries) != 0 {
		t.Fatalf("child folder = %+v, %v", got, err)
	}
	got, err = locations.List(t.Context(), Request{Kind: "import", Root: approved, Path: approved})
	if err != nil || got.Path != approved {
		t.Fatalf("approved removable volume = %+v, %v", got, err)
	}
	for _, request := range []Request{
		{Root: music, Path: outside},
		{Root: music, Path: music + string(filepath.Separator) + ".."},
		{Root: music, Path: hidden},
		{Root: music, Path: system},
		{Root: fixed, Path: fixed},
		{Root: unapproved, Path: unapproved},
		{Root: music, Path: "relative"},
		{Path: music},
	} {
		if result, err := locations.List(t.Context(), request); result != nil || !errors.Is(err, ErrOutside) {
			t.Fatalf("outside request %+v returned %+v, %v", request, result, err)
		}
	}
	if runtime.GOOS != "windows" {
		linked := filepath.Join(music, "Linked folder")
		if result, err := locations.List(t.Context(), Request{Root: music, Path: linked}); result != nil || !errors.Is(err, ErrOutside) {
			t.Fatalf("symlink folder returned %+v, %v", result, err)
		}
	}
}

func TestBrowseRefusesAnOrdinaryFolderAsRemovable(t *testing.T) {
	locations := Configure(t.Context(), nil, []string{physicalTemp(t)})
	got, err := locations.List(t.Context(), Request{Kind: "import"})
	if err != nil || len(got.Roots) != 0 {
		t.Fatalf("ordinary folder returned as removable: %+v, %v", got, err)
	}
}

func TestBrowseRejectsUnavailableAndInvalidFolders(t *testing.T) {
	base := physicalTemp(t)
	music := createDir(t, base, "Music")
	file := filepath.Join(base, "Record.m3u")
	createFile(t, base, "Record.m3u")
	locations := Configure(t.Context(), []string{music, file, "relative", filepath.Join(base, "missing")}, nil)
	places, err := locations.List(t.Context(), Request{Kind: "import"})
	if err != nil || len(places.Roots) != 1 || places.Roots[0].Path != music {
		t.Fatalf("invalid folders appeared in places: %+v, %v", places, err)
	}
	if listing, err := locations.List(t.Context(), Request{Root: music, Path: filepath.Join(music, "missing")}); listing != nil || !errors.Is(err, ErrUnavailable) {
		t.Fatalf("missing child folder returned %+v, %v", listing, err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if listing, err := locations.List(ctx, Request{Root: music, Path: music}); listing != nil || !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled request returned %+v, %v", listing, err)
	}
	if err := os.Remove(music); err != nil {
		t.Fatal(err)
	}
	if listing, err := locations.List(t.Context(), Request{Root: music, Path: music}); listing != nil || !errors.Is(err, ErrUnavailable) {
		t.Fatalf("missing configured folder returned %+v, %v", listing, err)
	}
}

func TestBrowsePaginationAndSearch(t *testing.T) {
	music := physicalTemp(t)
	for i := range 105 {
		createFile(t, music, fmt.Sprintf("Set %03d.m3u", i))
	}
	locations := Configure(t.Context(), []string{music}, nil)
	request := Request{Kind: "import", Root: music, Path: music, Search: "sET"}
	first, err := locations.List(t.Context(), request)
	if err != nil || len(first.Entries) != 100 || first.Entries[0].Name != "Set 000.m3u" || first.Next != "Set 099.m3u" {
		t.Fatalf("first page = %+v, %v", first, err)
	}
	request.After = first.Next
	second, err := locations.List(t.Context(), request)
	if err != nil || len(second.Entries) != 5 || second.Entries[0].Name != "Set 100.m3u" || second.Next != "" {
		t.Fatalf("second page = %+v, %v", second, err)
	}
	request.Search = "missing"
	empty, err := locations.List(t.Context(), request)
	if err != nil || len(empty.Entries) != 0 {
		t.Fatalf("no matches page = %+v, %v", empty, err)
	}
}

func TestBrowseRejectsReplacementRoot(t *testing.T) {
	parent := physicalTemp(t)
	music := createDir(t, parent, "Music")
	locations := Configure(t.Context(), []string{music}, nil)
	if err := os.Rename(music, filepath.Join(parent, "Unplugged")); err != nil {
		t.Fatal(err)
	}
	createDir(t, parent, "Music")
	createFile(t, music, "private.xml")
	got, err := locations.List(t.Context(), Request{Kind: "import", Root: music, Path: music})
	if got != nil || !errors.Is(err, ErrUnavailable) {
		t.Fatalf("replacement root returned %+v, %v", got, err)
	}
}

func TestBrowseRejectsChangedMountAndClosedDirectory(t *testing.T) {
	dir := physicalTemp(t)
	createDir(t, dir, "music")
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	mount, err := mountID(root, ".")
	if err != nil {
		t.Fatal(err)
	}
	req := Request{Path: dir}
	got, _, err := page(t.Context(), root, mount, req)
	if err != nil || len(got) != 1 || got[0].Name != "music" {
		t.Fatalf("expected one browsable directory, got %+v, %v", got, err)
	}
	// Simulate a different volume replacing the approved one after configuration.
	if child, err := openChild(root, "music", mount+1); child != nil || !errors.Is(err, ErrOutside) {
		t.Fatalf("opened a child on a different mount: %v, %v", child, err)
	}
	got, next, err := page(t.Context(), root, mount+1, req)
	if err != nil || len(got) != 0 || next != "" {
		t.Fatalf("listed entries from a different mount: %+v, %q, %v", got, next, err)
	}
	if err := root.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := mountID(root, "."); err == nil {
		t.Fatal("mount identity succeeded after the directory was closed")
	}
	if _, _, err := page(t.Context(), root, mount, req); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("closed directory error = %v, want ErrUnavailable", err)
	}
}
