package artwork

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"time"

	"github.com/alexgorbatchev/engine-cli/internal/progress"
)

// ImageProbe describes a cover image read from a server path or HTTP(S) URL
// before anything is written to audio files.
type ImageProbe struct {
	Name      string `json:"name"`
	Width     int    `json:"width"`
	Height    int    `json:"height"`
	SizeBytes int64  `json:"size_bytes"`
	MimeType  string `json:"mime_type"`
	IsSquare  bool   `json:"is_square"`
	Thumbnail string `json:"thumbnail"`
	Data      []byte `json:"artwork_image"`
}

// ProbeOptions configures image probing from a path or URL.
type ProbeOptions struct {
	HTTPClient *http.Client
	Runner     CommandRunner
}

// ProbeImage validates and reads an image from path or rawURL (exactly one),
// returning its dimensions, file size, thumbnail data URL, and raw image bytes.
func ProbeImage(ctx context.Context, path, rawURL string, opts ProbeOptions) (*ImageProbe, error) {
	if (path == "") == (rawURL == "") {
		return nil, fmt.Errorf("choose either path or url")
	}
	var data []byte
	var name string
	var err error
	if path != "" {
		name = filepath.Base(path)
		data, err = readLocalImage(path)
	} else {
		name, data, err = fetchRemoteImage(ctx, rawURL, opts.HTTPClient)
	}
	if err != nil {
		return nil, err
	}
	if len(data) == 0 || len(data) > MaxUploadBytes {
		return nil, &progress.Error{Code: "invalid_artwork", Cause: fmt.Errorf("choose an image smaller than 8 MB")}
	}
	config, format, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil || config.Width <= 0 || config.Height <= 0 || int64(config.Width)*int64(config.Height) > maxImagePixels {
		return nil, &progress.Error{Code: "invalid_artwork", Cause: fmt.Errorf("choose a PNG, JPEG, or GIF image no larger than 40 megapixels")}
	}
	mimeType := "image/" + format
	thumbnail := "data:" + mimeType + ";base64," + base64.StdEncoding.EncodeToString(data)
	return &ImageProbe{
		Name:      name,
		Width:     config.Width,
		Height:    config.Height,
		SizeBytes: int64(len(data)),
		MimeType:  mimeType,
		IsSquare:  config.Width == config.Height,
		Thumbnail: thumbnail,
		Data:      data,
	}, nil
}

func readLocalImage(path string) ([]byte, error) {
	info, err := os.Stat(path)
	if err != nil {
		switch {
		case errors.Is(err, os.ErrNotExist):
			return nil, &progress.Error{Code: "artwork_not_found", Cause: fmt.Errorf("image not found: %s", path)}
		case errors.Is(err, os.ErrPermission):
			return nil, &progress.Error{Code: "permission_denied", Cause: fmt.Errorf("permission denied: %s", path)}
		default:
			return nil, &progress.Error{Code: "artwork_not_found", Cause: err}
		}
	}
	if info.IsDir() {
		return nil, &progress.Error{Code: "path_is_directory", Cause: fmt.Errorf("image path is a folder: %s", path)}
	}
	if !info.Mode().IsRegular() {
		return nil, &progress.Error{Code: "artwork_not_found", Cause: fmt.Errorf("image is not a regular file: %s", path)}
	}
	if info.Size() > MaxUploadBytes {
		return nil, &progress.Error{Code: "invalid_artwork", Cause: fmt.Errorf("choose an image smaller than 8 MB")}
	}
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrPermission) {
			return nil, &progress.Error{Code: "permission_denied", Cause: err}
		}
		return nil, &progress.Error{Code: "artwork_not_found", Cause: err}
	}
	return data, nil
}

func fetchRemoteImage(ctx context.Context, rawURL string, client *http.Client) (string, []byte, error) {
	parsed, err := url.Parse(rawURL)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
		return "", nil, &progress.Error{Code: "invalid_artwork", Cause: fmt.Errorf("image url must use http or https")}
	}
	if client == nil {
		client = &http.Client{Timeout: 15 * time.Second}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return "", nil, &progress.Error{Code: "invalid_artwork", Cause: err}
	}
	resp, err := client.Do(req)
	if err != nil {
		return "", nil, &progress.Error{Code: "source_unreachable", Cause: err}
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return "", nil, &progress.Error{Code: "artwork_not_found", Cause: fmt.Errorf("image returned status 404")}
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", nil, &progress.Error{Code: "source_unreachable", Cause: fmt.Errorf("image returned status %d", resp.StatusCode)}
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, MaxUploadBytes+1))
	if err != nil {
		return "", nil, &progress.Error{Code: "source_unreachable", Cause: err}
	}
	if len(data) > MaxUploadBytes {
		return "", nil, &progress.Error{Code: "invalid_artwork", Cause: fmt.Errorf("choose an image smaller than 8 MB")}
	}
	name := filepath.Base(parsed.Path)
	if name == "" || name == "." || name == "/" {
		name = "cover"
	}
	return name, data, nil
}
