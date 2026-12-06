package artwork

import (
	"bytes"
	"context"
	"crypto/sha1"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"image"
	_ "image/gif"
	"image/jpeg"
	_ "image/png"
	"os"
	"path/filepath"

	"github.com/alexgorbatchev/engine-cli/internal/history"
)

const MaxUploadBytes = 8 << 20
const maxImagePixels = 40_000_000

type Prepared struct {
	Image     []byte
	Thumbnail []byte
	Hash      string
}

type Shape string

const (
	Crop Shape = "crop"
	Pad  Shape = "pad"
	Keep Shape = "keep"
)

// Valid reports whether the requested shape is supported.
func (s Shape) Valid() bool { return s == Crop || s == Pad || s == Keep }

// Prepare normalizes an uploaded still image without touching any library files.
func Prepare(ctx context.Context, data []byte, runnerOpt ...CommandRunner) (*Prepared, error) {
	library, _, err := prepareCover(ctx, data, Crop, runnerOpt...)
	return library, err
}

// PrepareFileCover prepares the file image and its Engine-compatible square
// library cover. Keep retains the file image's proportions and pads the library
// version so the whole image stays visible in Engine DJ.
func PrepareFileCover(ctx context.Context, data []byte, shape Shape, runner CommandRunner) (*Prepared, []byte, error) {
	return prepareCover(ctx, data, shape, runner)
}

func prepareCover(ctx context.Context, data []byte, shape Shape, runnerOpt ...CommandRunner) (*Prepared, []byte, error) {
	if !shape.Valid() {
		return nil, nil, fmt.Errorf("choose Crop, Pad or Keep for the cover")
	}
	if len(data) == 0 || len(data) > MaxUploadBytes {
		return nil, nil, fmt.Errorf("choose an image smaller than 8 MB")
	}
	config, _, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil || config.Width <= 0 || config.Height <= 0 || int64(config.Width)*int64(config.Height) > maxImagePixels {
		return nil, nil, fmt.Errorf("choose a PNG, JPEG, or GIF image no larger than 40 megapixels")
	}
	runner := defaultRunner
	if len(runnerOpt) > 0 && runnerOpt[0] != nil {
		runner = runnerOpt[0]
	}
	work, err := os.MkdirTemp("", "engine-artwork-upload-")
	if err != nil {
		return nil, nil, err
	}
	defer os.RemoveAll(work)
	input := filepath.Join(work, "image")
	if err := os.WriteFile(input, data, 0600); err != nil {
		return nil, nil, err
	}
	encode := func(filter string) ([]byte, error) {
		out, err := runner(ctx, "ffmpeg", "-v", "error", "-nostdin", "-i", input, "-frames:v", "1", "-vf", filter, "-f", "image2pipe", "-c:v", "mjpeg", "-q:v", "2", "pipe:1")
		if err != nil {
			return nil, fmt.Errorf("preparing cover image: %w", err)
		}
		return out, nil
	}
	var images [][]byte
	for _, size := range []int{1400, 256} {
		filter := fmt.Sprintf("crop=min(iw\\,ih):min(iw\\,ih),scale=%d:%d", size, size)
		if shape != Crop {
			filter = fmt.Sprintf("scale=%d:%d:force_original_aspect_ratio=decrease,pad=%d:%d:(ow-iw)/2:(oh-ih)/2", size, size, size, size)
		}
		out, err := encode(filter)
		if err != nil {
			return nil, nil, err
		}
		dimensions, err := jpeg.DecodeConfig(bytes.NewReader(out))
		if err != nil || dimensions.Width != size || dimensions.Height != size {
			return nil, nil, fmt.Errorf("could not prepare a square cover image")
		}
		images = append(images, out)
	}
	embedded := images[0]
	if shape == Keep && config.Width != config.Height {
		embedded, err = encode(`scale=min(iw\,1400):min(ih\,1400):force_original_aspect_ratio=decrease`)
		if err != nil {
			return nil, nil, err
		}
		dimensions, err := jpeg.DecodeConfig(bytes.NewReader(embedded))
		if err != nil || dimensions.Width > 1400 || dimensions.Height > 1400 {
			return nil, nil, fmt.Errorf("could not prepare a cover image at its original proportions")
		}
	}
	hash := sha1.Sum(images[0])
	return &Prepared{Image: images[0], Thumbnail: images[1], Hash: hex.EncodeToString(hash[:])}, embedded, nil
}

// Store joins the caller's track transaction and preserves the cache file for undo.
func (p *Prepared) Store(ctx context.Context, tx *sql.Tx, library string) (int64, error) {
	id, err := p.storeThumbnail(ctx, tx)
	if err != nil {
		return 0, err
	}
	path, err := p.cachePath(library)
	if err != nil {
		return 0, err
	}
	if err := history.Preserve(ctx, path); err != nil {
		return 0, err
	}
	if err := p.storeCache(path); err != nil {
		return 0, err
	}
	return id, nil
}

// CommitBatch links the thumbnail to the selected rows before publishing the
// cache. A commit failure restores the previous cache entry while the caller
// still owns collection exclusion and History has the before-image.
func (p *Prepared) CommitBatch(ctx context.Context, tx *sql.Tx, library string, link func(int64) error) error {
	id, err := p.storeThumbnail(ctx, tx)
	if err != nil {
		return err
	}
	if err := link(id); err != nil {
		return err
	}
	path, err := p.cachePath(library)
	if err != nil {
		return err
	}
	if err := history.Preserve(ctx, path); err != nil {
		return err
	}
	restore, discard, err := saveCacheBefore(path)
	if err != nil {
		return err
	}
	defer discard()
	if err := p.storeCache(path); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		if restoreErr := restore(); restoreErr != nil {
			return errors.Join(err, restoreErr, history.RequireRecovery(ctx))
		}
		return err
	}
	return nil
}

func (p *Prepared) storeThumbnail(ctx context.Context, tx *sql.Tx) (int64, error) {
	var id int64
	err := tx.QueryRowContext(ctx, "SELECT id FROM AlbumArt WHERE hash=?", p.Hash).Scan(&id)
	if err == sql.ErrNoRows {
		result, err := tx.ExecContext(ctx, "INSERT INTO AlbumArt(hash,albumArt) VALUES(?,?)", p.Hash, p.Thumbnail)
		if err != nil {
			return 0, err
		}
		id, err = result.LastInsertId()
		if err != nil {
			return 0, err
		}
	} else if err != nil {
		return 0, err
	}
	return id, nil
}

func (p *Prepared) cachePath(library string) (string, error) {
	hash, err := hex.DecodeString(p.Hash)
	if err != nil {
		return "", err
	}
	return filepath.Join(library, "Artwork", base64.RawURLEncoding.EncodeToString(hash)+".jpg"), nil
}

func (p *Prepared) storeCache(path string) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0755); err != nil {
		return err
	}
	file, err := os.CreateTemp(dir, ".cover-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	if _, err := file.Write(p.Image); err != nil {
		file.Close()
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	return os.Rename(file.Name(), path)
}

// saveCacheBefore copies only the one cache file this write can replace.
func saveCacheBefore(path string) (restore func() error, discard func(), err error) {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return func() error { return os.Remove(path) }, func() {}, nil
	}
	if err != nil {
		return nil, nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, nil, fmt.Errorf("the artwork cache destination is not a regular file")
	}
	before, err := os.Open(path)
	if err != nil {
		return nil, nil, err
	}
	defer before.Close()
	backup, err := os.CreateTemp(filepath.Dir(path), ".cover-before-*")
	if err != nil {
		return nil, nil, err
	}
	cleanup := func() { _ = os.Remove(backup.Name()) }
	_, copyErr := backup.ReadFrom(before)
	if err := errors.Join(copyErr, backup.Chmod(info.Mode().Perm()), backup.Close()); err != nil {
		cleanup()
		return nil, nil, err
	}
	return func() error { return os.Rename(backup.Name(), path) }, cleanup, nil
}
