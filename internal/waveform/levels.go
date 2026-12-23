// Package waveform measures the band levels Engine DJ's own waveform is drawn from.
package waveform

import "math"

const (
	// SampleRate is the rate audio is measured at. Engine's high band reaches 11.8 kHz.
	SampleRate = 44100
	// BlockFrames is how many frames one block covers: 105 blocks a second.
	BlockFrames = SampleRate / 105
	// Bands is the number of levels in a block, low to high.
	Bands = 3
)

var bands = [Bands]struct{ centre, octaves float32 }{{65, 3}, {519.8, 3}, {5881.29, 2}}

type biquad struct{ b0, a1, a2, x1, x2, y1, y2 float32 }

// Builder takes interleaved stereo at SampleRate and measures each block's RMS level in three bands, as Engine DJ
// 5.1.0's WaveformBuilder does, in single precision. Every product is converted explicitly so the compiler never
// fuses it with a sum, because Engine's build does not.
type Builder struct {
	filters [Bands]biquad
	power   [Bands]float32
	frames  int
	levels  []float32
}

// NewBuilder returns a builder at the start of a track.
func NewBuilder() *Builder {
	b := &Builder{}
	const rate = float32(SampleRate)
	for i, band := range bands {
		omega := float32(band.centre*float32(6.2831855)) / rate
		sine, cosine := float32(math.Sin(float64(omega))), float32(math.Cos(float64(omega)))
		width := float32(float32(float32(band.octaves*float32(0.3465736))*omega) / sine)
		alpha := float32(float32(math.Sinh(float64(width))) * sine)
		a0 := alpha + 1
		b.filters[i] = biquad{b0: alpha / a0, a1: float32(cosine*-2) / a0, a2: (1 - alpha) / a0}
	}
	return b
}

// Add measures interleaved left and right samples.
func (b *Builder) Add(samples []float32) {
	for i := 0; i+1 < len(samples); i += 2 {
		mono := samples[i] + samples[i+1]
		for band := range b.filters {
			f := &b.filters[band]
			y := float32(f.b0*(mono-f.x2)) - float32(f.a1*f.y1) - float32(f.a2*f.y2)
			f.x2, f.x1 = f.x1, mono
			f.y2, f.y1 = f.y1, y
			b.power[band] += float32(y * y)
		}
		if b.frames++; b.frames%BlockFrames == 0 {
			b.finishBlock()
		}
	}
}

func (b *Builder) finishBlock() {
	const gain = float32(1) / float32(4*BlockFrames)
	var levels [Bands]float32
	for band, power := range b.power {
		level := float32(math.Sqrt(float64(float32(power * gain))))
		// Engine drops a whole block when any band is over full scale. NaN fails the same comparison.
		if !(level <= 1) {
			levels = [Bands]float32{}
			break
		}
		levels[band] = level
	}
	b.power = [Bands]float32{}
	b.levels = append(b.levels, levels[:]...)
}

// Levels returns low, mid and high for every complete block. Like Engine, a final partial block is not measured.
func (b *Builder) Levels() []float32 { return b.levels }

// Frames returns how many frames were added.
func (b *Builder) Frames() int { return b.frames }
