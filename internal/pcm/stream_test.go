package pcm

import (
	"context"
	"encoding/binary"
	"errors"
	"math"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

func TestInt16SamplesRoundAndClip(t *testing.T) {
	var data []byte
	for _, sample := range []float64{0, 1, -1, 1.5, -1.5, 0.25, math.NaN(), math.Inf(1)} {
		data = binary.LittleEndian.AppendUint32(data, math.Float32bits(float32(sample)))
	}
	var got []int16
	for rounded := int16Samples(data); len(rounded) > 0; rounded = rounded[2:] {
		got = append(got, int16(binary.LittleEndian.Uint16(rounded)))
	}
	if want := []int16{0, 32767, -32767, 32767, -32767, 8192, 0, 32767}; !slices.Equal(got, want) {
		t.Fatalf("samples=%v, want %v", got, want)
	}
}

func openSource(t *testing.T) *os.File {
	t.Helper()
	path := filepath.Join(t.TempDir(), "source")
	if err := os.WriteFile(path, []byte("source"), 0600); err != nil {
		t.Fatal(err)
	}
	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	return file
}

// helperStore decodes with the test binary itself, which writes 9 bytes, fails, or waits.
func helperStore(t *testing.T, mode string) *Store {
	t.Helper()
	program, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("PCM_HELPER_MODE", mode)
	s := New(program)
	t.Cleanup(s.Close)
	return s
}

func TestStreamReportsDecoderFailures(t *testing.T) {
	for _, mode := range []string{"output", "error"} {
		t.Run(mode, func(t *testing.T) {
			s, file := helperStore(t, mode), openSource(t)
			if err := s.Stream(t.Context(), file, 44100, func([]float32) {}); !errors.Is(err, ErrDecode) {
				t.Fatalf("stream: %v", err)
			}
			assertFileClosed(t, file)
		})
	}
	s := New(filepath.Join(t.TempDir(), "missing"))
	t.Cleanup(s.Close)
	if err := s.Stream(t.Context(), openSource(t), 44100, func([]float32) {}); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("missing decoder: %v", err)
	}
}

func TestStreamsRunOneAtATimeBesidePlaybackAndEndWithTheStore(t *testing.T) {
	started := filepath.Join(t.TempDir(), "started")
	t.Setenv("PCM_HELPER_STARTED", started)
	s := helperStore(t, "wait")
	first := make(chan error, 1)
	go func() { first <- s.Stream(t.Context(), openSource(t), 44100, func([]float32) {}) }()
	waitForChild(t, started)
	s.mu.Lock()
	active := s.active
	s.mu.Unlock()
	if active != 0 {
		t.Fatalf("a stream took %d playback decoders", active)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	waiting := openSource(t)
	if err := s.Stream(ctx, waiting, 44100, func([]float32) {}); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("second stream: %v", err)
	}
	assertFileClosed(t, waiting)
	s.Close()
	if err := <-first; err == nil {
		t.Fatal("the store closed around a running stream")
	}
	if err := s.Stream(t.Context(), openSource(t), 44100, func([]float32) {}); !errors.Is(err, ErrClosed) {
		t.Fatalf("closed store: %v", err)
	}
}
