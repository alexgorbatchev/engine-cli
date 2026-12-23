package api

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestWaveformFailuresAreCoded(t *testing.T) {
	s, lib := testAPI(t)
	expect := func(path, code string, status int) {
		t.Helper()
		w := requestAPI(t, s, http.MethodGet, path, "")
		if w.Code != status || !strings.Contains(w.Body.String(), `"code":"`+code+`"`) || w.Header().Get("ETag") != "" {
			t.Fatalf("%s: status=%d body=%s headers=%v", path, w.Code, w.Body, w.Header())
		}
	}
	expect("/v1/tracks/99/waveform", "track_not_found", http.StatusNotFound)
	expect("/v1/tracks/1/waveform", "audio_unavailable", http.StatusNotFound)
	if err := os.WriteFile(filepath.Join(lib, "song.mp3"), []byte("not audio"), 0600); err != nil {
		t.Fatal(err)
	}
	s.pcm.Close()
	expect("/v1/tracks/1/waveform", "pcm_unavailable", http.StatusServiceUnavailable)
}
