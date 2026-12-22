//go:build !linux && !darwin && !windows

package approvedbrowse

import (
	"context"
	"errors"
	"os"
)

func mountID(*os.Root, string) (uint64, error) {
	return 0, errors.New("mount identity unavailable")
}

func systemEntry(os.FileInfo) bool { return true }

func isRemovable(context.Context, *os.Root, uint64) bool { return false }
