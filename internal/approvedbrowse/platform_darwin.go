package approvedbrowse

import (
	"context"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

func mountID(root *os.Root, name string) (uint64, error) {
	info, err := root.Lstat(name)
	if err != nil {
		return 0, err
	}
	return uint64(info.Sys().(*syscall.Stat_t).Dev), nil
}

func systemEntry(info os.FileInfo) bool {
	return info.Sys().(*syscall.Stat_t).Flags&(unix.UF_HIDDEN|unix.SF_RESTRICTED) != 0
}

func isRemovable(ctx context.Context, root *os.Root, _ uint64) bool {
	dir, err := root.Open(".")
	if err != nil {
		return false
	}
	defer dir.Close()
	var fs unix.Statfs_t
	if err := unix.Fstatfs(int(dir.Fd()), &fs); err != nil || fs.Flags&unix.MNT_LOCAL == 0 ||
		fs.Flags&unix.MNT_DONTBROWSE != 0 || unix.ByteSliceToString(fs.Mntonname[:]) != root.Name() {
		return false
	}
	device := unix.ByteSliceToString(fs.Mntfromname[:])
	if !strings.HasPrefix(device, "/dev/disk") {
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	info, err := exec.CommandContext(ctx, "/usr/sbin/diskutil", "info", "-plist", device).Output()
	return err == nil && removableDisk(info, root.Name(), device)
}
