//go:build !linux && !darwin

package state

import "errors"

// limitFileSize has no counterpart here; the test that needs it is not built.
func limitFileSize(int64) (func() error, error) {
	return nil, errors.New("a file size limit is not available on this platform")
}
