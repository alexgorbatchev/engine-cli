// Package volumes lists the drives on this computer that can hold an export:
// the system volume and attached drives, by name, with their free space.
package volumes

import (
	"context"
	"path/filepath"
	"sort"
	"strings"

	"github.com/alexgorbatchev/engine-cli/internal/diskspace"
)

// Volume is one mounted drive. FreeBytes is nil when its free space cannot be
// read, such as a drive detached while listing.
type Volume struct {
	Path      string `json:"path"`
	Name      string `json:"name"`
	Removable bool   `json:"removable"`
	FreeBytes *int64 `json:"free_bytes"`
}

// PathInfo summarizes the volume that holds a library path.
type PathInfo struct {
	VolumeLabel string
	Removable   bool
	FreeBytes   *int64
}

// Match resolves the longest matching mount for path from a previously listed
// slice of volumes, reading live free space directly for path when possible.
func Match(vols []Volume, path string) PathInfo {
	return matchWithFree(vols, path, diskspace.Available)
}

func matchWithFree(vols []Volume, path string, free func(string) (uint64, error)) PathInfo {
	clean := filepath.Clean(path)
	var best *Volume
	bestLen := -1
	for i := range vols {
		v := &vols[i]
		mountPath := filepath.Clean(v.Path)
		if isWithinMount(mountPath, clean) && len(mountPath) > bestLen {
			best = v
			bestLen = len(mountPath)
		}
	}
	var info PathInfo
	if best != nil {
		info.VolumeLabel = best.Name
		info.Removable = best.Removable
		info.FreeBytes = best.FreeBytes
	}
	if bytes, err := free(clean); err == nil {
		value := int64(min(bytes, uint64(1<<62)))
		info.FreeBytes = &value
	}
	return info
}

func isWithinMount(mountPath, target string) bool {
	if mountPath == target {
		return true
	}
	if mountPath == string(filepath.Separator) {
		return strings.HasPrefix(target, mountPath)
	}
	return strings.HasPrefix(target, mountPath+string(filepath.Separator))
}

// Report lists drives with attached drives first, by name, then the system volume.
type Report struct {
	Volumes []Volume `json:"volumes"`
}

type mount struct {
	path      string
	name      string
	removable bool
}

// List reads the mounted drives and each one's free space.
func List(ctx context.Context) (*Report, error) {
	mounts, err := mounted()
	if err != nil {
		return nil, err
	}
	return report(ctx, mounts, diskspace.Available)
}

func report(ctx context.Context, mounts []mount, free func(string) (uint64, error)) (*Report, error) {
	result := &Report{Volumes: []Volume{}}
	for _, m := range mounts {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		volume := Volume{Path: filepath.Clean(m.path), Name: m.name, Removable: m.removable}
		if volume.Name == "" {
			volume.Name = filepath.Base(volume.Path)
		}
		if bytes, err := free(volume.Path); err == nil {
			value := int64(min(bytes, uint64(1<<62)))
			volume.FreeBytes = &value
		}
		result.Volumes = append(result.Volumes, volume)
	}
	sort.SliceStable(result.Volumes, func(i, j int) bool {
		a, b := result.Volumes[i], result.Volumes[j]
		if a.Removable != b.Removable {
			return a.Removable
		}
		return a.Name < b.Name
	})
	return result, nil
}
