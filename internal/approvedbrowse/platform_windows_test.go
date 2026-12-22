package approvedbrowse

import (
	"path/filepath"
	"testing"

	"golang.org/x/sys/windows"
)

func TestBrowseWindowsExcludesSystemAndHiddenAttributes(t *testing.T) {
	music := physicalTemp(t)
	for _, entry := range []struct {
		name string
		attr uint32
	}{
		{"Hidden.m3u", windows.FILE_ATTRIBUTE_HIDDEN},
		{"System.m3u", windows.FILE_ATTRIBUTE_SYSTEM},
	} {
		createFile(t, music, entry.name)
		path, err := windows.UTF16PtrFromString(filepath.Join(music, entry.name))
		if err != nil {
			t.Fatal(err)
		}
		if err := windows.SetFileAttributes(path, entry.attr); err != nil {
			t.Fatal(err)
		}
	}
	createFile(t, music, "Visible.m3u")
	got, err := Configure(t.Context(), []string{music}, nil).List(t.Context(), Request{Kind: "import", Root: music, Path: music})
	if err != nil || len(got.Entries) != 1 || got.Entries[0].Name != "Visible.m3u" {
		t.Fatalf("Windows entries = %+v, %v", got, err)
	}
}
