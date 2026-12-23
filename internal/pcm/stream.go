package pcm

import (
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"math"
	"os"
	"slices"
)

// Stream decodes a whole file once as interleaved stereo float samples, in order. It takes ownership of file. One
// stream runs at a time and the next waits: it never takes a playback decoder's place, so audio that is playing is
// not refused because a waveform is being measured.
func (s *Store) Stream(ctx context.Context, file *os.File, rate int, feed func([]float32)) error {
	defer func() { _ = file.Close() }() // Only read from.
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return ErrClosed
	}
	s.workers.Add(1)
	s.mu.Unlock()
	defer s.workers.Done()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	select {
	case s.streaming <- struct{}{}:
		defer func() { <-s.streaming }()
	case <-ctx.Done():
		return ctx.Err()
	case <-s.stop:
		return ErrClosed
	}
	go func() {
		select {
		case <-s.stop:
			cancel()
		case <-ctx.Done():
		}
	}()
	// A damaged frame costs its own blocks, not the whole waveform; playback decodes strictly.
	args := slices.DeleteFunc(decoderArgs(0), func(arg string) bool { return arg == "-xerror" })
	args = append(args, "-af", resampleFilter(rate, 0), "-c:a", "pcm_f32le", "-f", "f32le", "pipe:1")
	return s.decode(ctx, file, args, func(stdout io.Reader) error { return feedSamples(stdout, feed) })
}

func feedSamples(r io.Reader, feed func([]float32)) error {
	block := make([]byte, 64<<10)
	samples := make([]float32, len(block)/4)
	for {
		n, err := io.ReadFull(r, block)
		if err != nil && err != io.EOF && err != io.ErrUnexpectedEOF {
			return fmt.Errorf("%w: %w", ErrDecode, err)
		}
		if n%BytesPerFrame != 0 {
			return ErrDecode
		}
		for i := range n / 4 {
			samples[i] = math.Float32frombits(binary.LittleEndian.Uint32(block[4*i:]))
		}
		feed(samples[:n/4])
		if err != nil {
			return nil
		}
	}
}
