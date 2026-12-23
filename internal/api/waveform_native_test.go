//go:build pcm_native

package api

import (
	"encoding/binary"
	"math"
	"net/http"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func writeToneFixture(t *testing.T, path, duration string) {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "ffmpeg", "-y", "-hide_banner", "-v", "error", "-f", "lavfi", "-i", "sine=frequency=65:sample_rate=48000:duration="+duration, "-c:a", "pcm_s16le", "-f", "wav", path)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("fixture: %v %s", err, output)
	}
}

func TestNativeWaveformMeasuresATrackForAGrant(t *testing.T) {
	s, lib := testAPI(t)
	path := filepath.Join(lib, "song.mp3")
	writeToneFixture(t, path, "2")
	libraries, err := s.openLibraryPaths([]string{lib})
	if err != nil {
		t.Fatal(err)
	}
	access, err := s.CompanionHandler(netip.MustParseAddrPort("127.0.0.1:8788"), companionTestOrigin)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(access.Close)
	_, token := approveCompanionLibrary(t, access, libraries[0].Key, false)
	target := libraries[0].URL + "/tracks/1/waveform"

	w := requestWithCompanionGrant(access, token, http.MethodGet, target, "")
	header := w.Header()
	if w.Code != http.StatusOK || w.Body.Len() != 210*3*4 || header.Get("X-Waveform-Sample-Rate") != "44100" ||
		header.Get("X-Waveform-Block-Frames") != "420" || header.Get("X-Waveform-Frames") != "88200" {
		t.Fatalf("waveform=%d %d bytes %v", w.Code, w.Body.Len(), header)
	}
	// A 65 Hz tone belongs to the low band.
	levels := make([]float32, 3)
	for band := range levels {
		levels[band] = math.Float32frombits(binary.LittleEndian.Uint32(w.Body.Bytes()[(100*3+band)*4:]))
	}
	if levels[0] < 0.05 || levels[1] > levels[0]/2 || levels[2] > levels[0]/20 {
		t.Fatalf("levels=%v", levels)
	}

	head := requestWithCompanionGrant(access, token, http.MethodHead, target, "")
	etag := header.Get("ETag")
	if head.Code != http.StatusOK || etag == "" || head.Header().Get("ETag") != etag {
		t.Fatalf("HEAD=%d %q, GET %q", head.Code, head.Header().Get("ETag"), etag)
	}
	if err := os.Chtimes(path, time.Time{}, time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if changed := requestAPI(t, s, http.MethodHead, target, ""); changed.Header().Get("ETag") == etag {
		t.Fatal("a changed file kept its version")
	}
	if !s.collection.TryAcquire(collectionCapacity) {
		t.Fatal("measuring kept the collection barrier")
	}
	s.collection.Release(collectionCapacity)
}

func TestNativePCMInt16Windows(t *testing.T) {
	s, lib := testAPI(t)
	writeToneFixture(t, filepath.Join(lib, "song.mp3"), "0.2")
	created := requestAPI(t, s, http.MethodPost, "/v1/tracks/1/pcm", `{"sample_rate":48000,"format":"s16le"}`)
	location := created.Header().Get("Location")
	if created.Code != http.StatusCreated || !strings.Contains(created.Body.String(), `"format":"s16le"`) {
		t.Fatalf("created=%d %s", created.Code, created.Body)
	}
	window := requestAPI(t, s, http.MethodGet, location+"/windows?start_frame=0&frame_count=1000", "")
	if window.Code != http.StatusOK || window.Body.Len() != 4000 || window.Header().Get("X-PCM-Frame-Count") != "1000" {
		t.Fatalf("window=%d %d bytes %v", window.Code, window.Body.Len(), window.Header())
	}
	float := requestAPI(t, s, http.MethodPost, "/v1/tracks/1/pcm", `{"sample_rate":48000}`)
	reference := requestAPI(t, s, http.MethodGet, float.Header().Get("Location")+"/windows?start_frame=0&frame_count=1000", "").Body.Bytes()
	for i := range 2000 {
		got := float64(int16(binary.LittleEndian.Uint16(window.Body.Bytes()[i*2:]))) / 32767
		want := float64(math.Float32frombits(binary.LittleEndian.Uint32(reference[i*4:])))
		if math.Abs(got-want) > 1.0/65534+1e-9 {
			t.Fatalf("sample %d = %v, want %v", i, got, want)
		}
	}
}
