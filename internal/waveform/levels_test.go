package waveform

import (
	"encoding/binary"
	"hash/fnv"
	"math"
	"testing"
)

// syntheticTrack is one second of integer noise over a square wave, with a passage loud enough for Engine to drop. It
// uses no trigonometry, so every language builds the same samples.
func syntheticTrack() []float32 {
	seed := uint32(1)
	noise := func() int { seed = seed*1103515245 + 12345; return int(seed>>16) - 32768 }
	samples := make([]float32, 0, 2*SampleRate)
	for i := range SampleRate {
		square, gain := -8192, 1
		if i/300%2 == 1 {
			square = 8192
		}
		if i >= 21000 && i < 23100 {
			gain = 8
		}
		samples = append(samples, float32((noise()>>2+square)*gain)/32768, float32((noise()>>3+square)*gain)/32768)
	}
	return samples
}

// The expected levels come from Engine UI's EngineWaveformBuilder, which is verified against Engine DJ itself. The
// browser joins these levels with ones it measured, so they must agree to the bit.
func TestLevelsMatchTheBrowsersBuilder(t *testing.T) {
	builder := NewBuilder()
	samples := syntheticTrack()
	// Feed uneven pieces: a decoder's reads do not line up with blocks.
	for size := 2; len(samples) > 0; size += 2 {
		size = min(size, len(samples))
		builder.Add(samples[:size])
		samples = samples[size:]
	}
	levels := builder.Levels()
	if builder.Frames() != SampleRate || len(levels) != 105*Bands {
		t.Fatalf("frames=%d levels=%d", builder.Frames(), len(levels))
	}
	for _, want := range goldenBlocks {
		for band, bits := range want.levels {
			if got := math.Float32bits(levels[want.block*Bands+band]); got != bits {
				t.Errorf("block %d band %d = %#x, want %#x", want.block, band, got, bits)
			}
		}
	}
	hash := fnv.New32a()
	if err := binary.Write(hash, binary.LittleEndian, levels); err != nil {
		t.Fatal(err)
	}
	if got := hash.Sum32(); got != goldenHash {
		t.Errorf("all levels hash to %d, want %d", got, uint32(goldenHash))
	}
}

func TestPartialFinalBlockIsNotMeasured(t *testing.T) {
	builder := NewBuilder()
	builder.Add(make([]float32, 2*(BlockFrames+BlockFrames-1)))
	if len(builder.Levels()) != Bands || builder.Frames() != 2*BlockFrames-1 {
		t.Fatalf("levels=%d frames=%d", len(builder.Levels()), builder.Frames())
	}
}

func TestInvalidSamplesDropOnlyTheirBlocks(t *testing.T) {
	builder := NewBuilder()
	block := make([]float32, 2*BlockFrames)
	block[0] = float32(math.NaN())
	builder.Add(block)
	for _, level := range builder.Levels() {
		if level != 0 {
			t.Fatalf("level=%v", level)
		}
	}
}

const goldenHash = 2238257153

var goldenBlocks = []struct {
	block  int
	levels [Bands]uint32
}{
	{0, [Bands]uint32{0x3e44ae54, 0x3de12b3a, 0x3d7872c4}},
	{1, [Bands]uint32{0x3e7e68e4, 0x3dd569c4, 0x3d6c4861}},
	{30, [Bands]uint32{0x3e65d051, 0x3e12695f, 0x3d781c04}},
	{49, [Bands]uint32{0x3e65b7ec, 0x3dccbb47, 0x3d58eaa6}},
	{50, [Bands]uint32{0, 0, 0}},
	{54, [Bands]uint32{0, 0, 0}},
	{55, [Bands]uint32{0x3f2ed285, 0x3ef220ea, 0x3e010f76}},
	{104, [Bands]uint32{0x3e67b586, 0x3dc94b4b, 0x3d684475}},
}
