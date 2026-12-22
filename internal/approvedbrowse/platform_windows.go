package approvedbrowse

import (
	"context"
	"os"
	"path/filepath"
	"syscall"

	"golang.org/x/sys/windows"
)

func mountID(root *os.Root, name string) (uint64, error) {
	// Windows mount points are reparse points and systemEntry excludes them.
	dir, err := root.Open(".")
	if err != nil {
		return 0, err
	}
	defer dir.Close()
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(windows.Handle(dir.Fd()), &info); err != nil {
		return 0, err
	}
	return uint64(info.VolumeSerialNumber), nil
}

func systemEntry(info os.FileInfo) bool {
	attributes := info.Sys().(*syscall.Win32FileAttributeData).FileAttributes
	return attributes&(windows.FILE_ATTRIBUTE_HIDDEN|windows.FILE_ATTRIBUTE_SYSTEM|windows.FILE_ATTRIBUTE_REPARSE_POINT) != 0
}

func isRemovable(_ context.Context, root *os.Root, _ uint64) bool {
	path := root.Name()
	if filepath.Dir(path) != path || len(filepath.VolumeName(path)) != 2 {
		return false
	}
	name, err := windows.UTF16PtrFromString(path)
	return err == nil && windows.GetDriveType(name) == windows.DRIVE_REMOVABLE
}
