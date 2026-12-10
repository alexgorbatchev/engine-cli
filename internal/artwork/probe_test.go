package artwork

import (
	"bytes"
	"context"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alexgorbatchev/engine-cli/internal/progress"
)

func encodeTestPNG(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.Set(x, y, color.RGBA{R: 40, G: 120, B: 200, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestProbeImageLocalAndRemote(t *testing.T) {
	dir := t.TempDir()
	wideBytes := encodeTestPNG(t, 80, 40)
	squareBytes := encodeTestPNG(t, 64, 64)
	widePath := filepath.Join(dir, "wide.png")
	if err := os.WriteFile(widePath, wideBytes, 0644); err != nil {
		t.Fatal(err)
	}
	badPath := filepath.Join(dir, "bad.png")
	if err := os.WriteFile(badPath, []byte("not-an-image"), 0644); err != nil {
		t.Fatal(err)
	}
	hugePath := filepath.Join(dir, "huge.png")
	if err := os.Truncate(func() string {
		f, err := os.Create(hugePath)
		if err != nil {
			t.Fatal(err)
		}
		_ = f.Close()
		return hugePath
	}(), MaxUploadBytes+1); err != nil {
		t.Fatal(err)
	}

	probe, err := ProbeImage(t.Context(), widePath, "", ProbeOptions{})
	if err != nil {
		t.Fatalf("ProbeImage local failed: %v", err)
	}
	if probe.Width != 80 || probe.Height != 40 || probe.IsSquare || probe.MimeType != "image/png" {
		t.Fatalf("unexpected probe: %+v", probe)
	}
	if !strings.HasPrefix(probe.Thumbnail, "data:image/png;base64,") {
		t.Fatalf("unexpected thumbnail prefix: %q", probe.Thumbnail[:min(30, len(probe.Thumbnail))])
	}

	if _, err := ProbeImage(t.Context(), filepath.Join(dir, "missing.png"), "", ProbeOptions{}); progress.ErrorCode(err) != "artwork_not_found" {
		t.Fatalf("expected artwork_not_found, got %v", err)
	}
	if _, err := ProbeImage(t.Context(), dir, "", ProbeOptions{}); progress.ErrorCode(err) != "path_is_directory" {
		t.Fatalf("expected path_is_directory, got %v", err)
	}
	if _, err := ProbeImage(t.Context(), badPath, "", ProbeOptions{}); progress.ErrorCode(err) != "invalid_artwork" {
		t.Fatalf("expected invalid_artwork, got %v", err)
	}
	if _, err := ProbeImage(t.Context(), hugePath, "", ProbeOptions{}); progress.ErrorCode(err) != "invalid_artwork" {
		t.Fatalf("expected invalid_artwork for huge local image, got %v", err)
	}
	if _, err := ProbeImage(t.Context(), "", "", ProbeOptions{}); err == nil {
		t.Fatalf("expected error when neither path nor url given")
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/ok.png", "/":
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write(squareBytes)
		case "/huge.png":
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write(make([]byte, MaxUploadBytes+1))
		case "/missing.png":
			http.NotFound(w, r)
		default:
			w.WriteHeader(http.StatusInternalServerError)
		}
	}))
	defer srv.Close()

	remote, err := ProbeImage(context.Background(), "", srv.URL+"/ok.png", ProbeOptions{HTTPClient: srv.Client()})
	if err != nil {
		t.Fatalf("ProbeImage remote failed: %v", err)
	}
	if !remote.IsSquare || remote.Width != 64 || remote.Name != "ok.png" {
		t.Fatalf("unexpected remote probe: %+v", remote)
	}
	rootRemote, err := ProbeImage(context.Background(), "", srv.URL+"/", ProbeOptions{HTTPClient: srv.Client()})
	if err != nil || rootRemote.Name != "cover" {
		t.Fatalf("expected default cover name, got %+v err=%v", rootRemote, err)
	}
	if _, err := ProbeImage(context.Background(), "", srv.URL+"/huge.png", ProbeOptions{HTTPClient: srv.Client()}); progress.ErrorCode(err) != "invalid_artwork" {
		t.Fatalf("expected invalid_artwork for huge remote image, got %v", err)
	}
	if _, err := ProbeImage(context.Background(), "", srv.URL+"/missing.png", ProbeOptions{HTTPClient: srv.Client()}); progress.ErrorCode(err) != "artwork_not_found" {
		t.Fatalf("expected artwork_not_found for 404, got %v", err)
	}
	if _, err := ProbeImage(context.Background(), "", srv.URL+"/err.png", ProbeOptions{HTTPClient: srv.Client()}); progress.ErrorCode(err) != "source_unreachable" {
		t.Fatalf("expected source_unreachable for 500, got %v", err)
	}
	if _, err := ProbeImage(context.Background(), "", "ftp://example.com/a.png", ProbeOptions{}); progress.ErrorCode(err) != "invalid_artwork" {
		t.Fatalf("expected invalid_artwork for ftp scheme, got %v", err)
	}
	if _, err := ProbeImage(context.Background(), "", "http://127.0.0.1:1/unreachable.png", ProbeOptions{}); progress.ErrorCode(err) != "source_unreachable" {
		t.Fatalf("expected source_unreachable for closed port, got %v", err)
	}
}
