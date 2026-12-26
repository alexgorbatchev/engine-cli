package approvedbrowse

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestBrowseLinuxExcludesSystemLocations(t *testing.T) {
	music := physicalTemp(t)
	locations := Configure(t.Context(), []string{music, "/proc", "/proc/self", "/sys", "/dev", "/etc"}, nil)
	got, err := locations.List(t.Context(), Request{Kind: "import"})
	if err != nil || len(got.Roots) != 1 || got.Roots[0].Path != music {
		t.Fatalf("system locations were browsable: %+v, %v", got, err)
	}
}

func TestBrowseLinuxRequiresExactRemovableMount(t *testing.T) {
	const mountTable = "111 30 8:5 / /run/media/Library rw - ext4 /dev/sdb5 rw\n" +
		"112 30 8:6 / /run/media/Music\\040Drive rw - exfat /dev/sdb6 rw\n" +
		"113 30 8:6 /subfolder /run/media/Bind rw - exfat /dev/sdb6 rw\n"
	for _, sample := range []struct {
		id   uint64
		path string
		want bool
	}{
		{112, "/run/media/Music Drive", true},
		{112, "/run/media/Music Drive/Playlists", false},
		{111, "/run/media/Library", false},
		{113, "/run/media/Bind", false},
		{114, "/run/media/Music Drive", false},
	} {
		removable := func(device string) bool { return device == "8:6" }
		got := removableMount(t.Context(), strings.NewReader(mountTable), sample.id, sample.path, removable)
		if got != sample.want {
			t.Errorf("mount %d at %s: got %v, want %v", sample.id, sample.path, got, sample.want)
		}
	}
	if protectedSystemPath("/run/media/Music Drive") {
		t.Fatal("automounted removable volumes were treated as system directories")
	}
}

func TestBrowseLinuxRemovableBlockDevice(t *testing.T) {
	devices := createDir(t, physicalTemp(t), "devices")
	for _, test := range []struct {
		name, bus, kind string
		want            bool
	}{
		{"external", "usb", "", true},
		{"card", "mmc", "SD", true},
		{"embedded", "mmc", "MMC", false},
		{"internal", "scsi", "", false},
		{"removable", "scsi", "", true},
		{"virtual", "usb", "", false},
	} {
		t.Run(test.name, func(t *testing.T) {
			parent := createDir(t, devices, test.name)
			if err := os.Symlink("/sys/bus/"+test.bus, filepath.Join(parent, "subsystem")); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(parent, "type"), []byte(test.kind+"\n"), 0600); err != nil {
				t.Fatal(err)
			}
			if test.name == "removable" {
				if err := os.WriteFile(filepath.Join(parent, "removable"), []byte("1\n"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			disk := createDir(t, parent, "partition")
			link := filepath.Join(physicalTemp(t), "block-device")
			if err := os.Symlink(disk, link); err != nil {
				t.Fatal(err)
			}
			if got := removableBlockDevice(devices, link); got != test.want {
				t.Fatalf("removable = %v, want %v", got, test.want)
			}
		})
	}
}

func TestMountIDRejectsRemovedChild(t *testing.T) {
	dir := physicalTemp(t)
	child := createDir(t, dir, "music")
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if err := os.Remove(child); err != nil {
		t.Fatal(err)
	}
	if _, err := mountID(root, "music"); !os.IsNotExist(err) {
		t.Fatalf("mount identity after removal: %v, want not exist", err)
	}
}
