package api

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"math"
	"net/http"
	"os"
	"strconv"

	"github.com/alexgorbatchev/engine-cli/internal/waveform"
)

// waveformRevision changes when the same file would measure differently.
const waveformRevision = 1

// trackWaveform measures a track's three band levels, so a browser on a slow connection can draw the waveform
// without downloading the audio. It writes nothing.
func (s *Server) trackWaveform(w http.ResponseWriter, r *http.Request) {
	release, ok := s.beginCollectionRead(w, r.Context())
	if !ok {
		return
	}
	file := s.openTrackPCM(w, r)
	release()
	if file == nil {
		return
	}
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() {
		_ = file.Close() // Never read from.
		writeError(w, http.StatusNotFound, "audio_unavailable", "The audio source is not a regular file.")
		return
	}
	header := w.Header()
	header.Set("ETag", waveformETag(info))
	header.Set("Cache-Control", "private, no-cache")
	if r.Method == http.MethodHead {
		_ = file.Close() // Never read from.
		header.Set("Content-Type", "application/octet-stream")
		w.WriteHeader(http.StatusOK)
		return
	}
	builder := waveform.NewBuilder()
	name := file.Name()
	if err := s.pcm.Stream(r.Context(), file, waveform.SampleRate, builder.Add); err != nil {
		header.Del("ETag")
		writePCMError(w, err)
		return
	}
	// A file replaced while it was measured must not be remembered under either version.
	if after, err := os.Stat(name); err != nil || waveformETag(after) != waveformETag(info) {
		header.Del("ETag")
	}
	levels := builder.Levels()
	data := make([]byte, 0, len(levels)*4)
	for _, level := range levels {
		data = binary.LittleEndian.AppendUint32(data, math.Float32bits(level))
	}
	header.Set("Content-Type", "application/octet-stream")
	header.Set("Content-Length", strconv.Itoa(len(data)))
	header.Set("X-Waveform-Sample-Rate", strconv.Itoa(waveform.SampleRate))
	header.Set("X-Waveform-Block-Frames", strconv.Itoa(waveform.BlockFrames))
	header.Set("X-Waveform-Frames", strconv.Itoa(builder.Frames()))
	_, _ = w.Write(data) // The client left; there is nobody to tell.
}

func waveformETag(info os.FileInfo) string {
	sum := sha256.Sum256(fmt.Appendf(nil, "%d:%d:%d", waveformRevision, info.Size(), info.ModTime().UnixNano()))
	return `"` + hex.EncodeToString(sum[:16]) + `"`
}
