package approvedbrowse

import (
	"bufio"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"
)

func mountID(root *os.Root, name string) (uint64, error) {
	dir, err := root.Open(".")
	if err != nil {
		return 0, err
	}
	defer dir.Close()
	var stat unix.Statx_t
	if err := unix.Statx(int(dir.Fd()), name, unix.AT_SYMLINK_NOFOLLOW, unix.STATX_MNT_ID, &stat); err != nil {
		return 0, err
	}
	if stat.Mask&unix.STATX_MNT_ID == 0 {
		return 0, errors.New("mount identity unavailable")
	}
	return stat.Mnt_id, nil
}

func systemEntry(os.FileInfo) bool { return false }

func isRemovable(ctx context.Context, root *os.Root, id uint64) bool {
	mounts, err := os.Open("/proc/self/mountinfo")
	if err != nil {
		return false
	}
	defer mounts.Close()
	return removableMount(ctx, mounts, id, root.Name(), func(device string) bool {
		return removableBlockDevice("/sys/devices", filepath.Join("/sys/dev/block", device))
	})
}

func removableMount(ctx context.Context, mounts io.Reader, id uint64, path string, removable func(string) bool) bool {
	scan := bufio.NewScanner(mounts)
	key := strconv.FormatUint(id, 10)
	for ctx.Err() == nil && scan.Scan() {
		fields := strings.Fields(scan.Text())
		if len(fields) < 10 || fields[0] != key {
			continue
		}
		// The mount must expose the volume root, not a bound subtree.
		if fields[3] != "/" || decodeMountPath(fields[4]) != path {
			return false
		}
		return removable(fields[2])
	}
	return false
}

func decodeMountPath(path string) string {
	return strings.NewReplacer(`\040`, " ", `\011`, "\t", `\012`, "\n", `\134`, `\`).Replace(path)
}

func removableBlockDevice(devices, link string) bool {
	device, err := filepath.EvalSymlinks(link)
	if err != nil || !strings.HasPrefix(device, devices+"/") || strings.HasPrefix(device, devices+"/virtual/") {
		return false
	}
	for ; device != devices; device = filepath.Dir(device) {
		if value, err := os.ReadFile(filepath.Join(device, "removable")); err == nil && strings.TrimSpace(string(value)) == "1" {
			return true
		}
		if bus, err := os.Readlink(filepath.Join(device, "subsystem")); err == nil {
			switch filepath.Base(bus) {
			case "usb", "thunderbolt":
				return true
			case "mmc":
				kind, err := os.ReadFile(filepath.Join(device, "type"))
				return err == nil && strings.TrimSpace(string(kind)) == "SD"
			}
		}
	}
	return false
}
