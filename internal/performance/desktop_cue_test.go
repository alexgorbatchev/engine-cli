package performance

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"math"
	"testing"

	"github.com/nateranda/djtools/engine"
)

// Real Engine DJ Desktop-written PerformanceData row (alteredPerformanceData fixture row 5, 44.1 kHz, 8 hot cues).
const (
	desktopFixtureBeatHex  = "0000008a789c7378dad1c000048e09810a209a910102988a1e86272ffaffe2c09fff10b0052493c0c02023fc92f14c5082e306984a244d14e863600000c9182719"
	desktopFixtureCuesHex  = "000000a9789c636000030e56e7d254054347018d394f1dbe74fdff72d9022c62e4e8257f526a3f77f9fff78d06601163c7c0471c374f35befabf2af40858c4c431322b71a2e1ea8fffcf195982454c1d2365ed7db2fee8ff6f3be60d1631738cdcde7cf547f496ff0ac70ac022e68e512ccbc02633ac580916b1704cd0b1badfbadbeabf68e12387db4aff81e00f038c01006b7f48ba"
	desktopFixtureLoopsHex = "080000000000000000000000000000f0bf000000000000f0bf00000000000000000000000000f0bf000000000000f0bf00000000000000000000000000f0bf000000000000f0bf00000000000000000000000000f0bf000000000000f0bf00000000000000000000000000f0bf000000000000f0bf00000000000000000000000000f0bf000000000000f0bf00000000000000000000000000f0bf000000000000f0bf00000000000000000000000000f0bf000000000000f0bf000000000000"
)

func decodeHexFixture(t *testing.T, encoded string) []byte {
	t.Helper()
	raw, err := hex.DecodeString(encoded)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func nativeSlotSampleBits(t *testing.T, compressed []byte, slot int) uint64 {
	t.Helper()
	payload, err := engine.QUncompress(compressed)
	if err != nil {
		t.Fatal(err)
	}
	offset := 8
	for range slot - 1 {
		offset += 1 + int(payload[offset]) + 12
	}
	sampleOffset := offset + 1 + int(payload[offset])
	return binary.BigEndian.Uint64(payload[sampleOffset : sampleOffset+8])
}

func TestDesktopFixtureRenameAndRecolorPreserveExactSampleBits(t *testing.T) {
	d, root := fixture(t)
	beat := decodeHexFixture(t, desktopFixtureBeatHex)
	cues := decodeHexFixture(t, desktopFixtureCuesHex)
	loops := decodeHexFixture(t, desktopFixtureLoopsHex)
	if _, err := d.Exec("UPDATE PerformanceData SET beatData=?,quickCues=?,loops=? WHERE trackId=1", beat, cues, loops); err != nil {
		t.Fatal(err)
	}

	// Capture every Desktop-written slot's exact 64-bit sample value before any edit.
	originalSamples := make(map[int]uint64, 8)
	for slot := 1; slot <= 8; slot++ {
		originalSamples[slot] = nativeSlotSampleBits(t, cues, slot)
	}

	// Simulate the real HTTP/JSON round-trip: Inspect -> JSON -> track.cue.set with inspected position.
	initial := inspect(t, d, root)
	if len(initial.Cues) != 8 {
		t.Fatalf("expected 8 Desktop cues, got %d", len(initial.Cues))
	}
	rawJSON, err := json.Marshal(initial)
	if err != nil {
		t.Fatal(err)
	}
	var roundTripped Saved
	if err := json.Unmarshal(rawJSON, &roundTripped); err != nil {
		t.Fatal(err)
	}

	// A no-op write with the inspected position, name, and color must report changed=false and keep exact bytes.
	noopCue := roundTripped.Cues[3] // Slot 4 drifts by 1 ULP under naive (sample/44100)*44100.
	noopResult, err := prepare(t, d, root, Edit{
		Slot:     noopCue.Slot,
		Position: noopCue.Position,
		Name:     noopCue.Name,
		Color:    noopCue.Color,
	}).Apply(context.Background(), d)
	if err != nil || noopResult.Changed {
		t.Fatalf("no-op edit on Desktop slot %d changed=%v err=%v", noopCue.Slot, noopResult.Changed, err)
	}

	// Rename and recolor every slot using the JSON-round-tripped inspected position: every slot's exact 64-bit
	// sample bits must remain identical to the Desktop-written fixture.
	palette := []string{"#FF007F", "#FF0000", "#FFA500", "#FFFF00", "#00FF00", "#25FDE9", "#0000FF", "#660099"}
	for idx, cue := range roundTripped.Cues {
		newName := "Renamed " + cue.Name
		newColor := palette[idx]
		result, err := prepare(t, d, root, Edit{
			Slot:     cue.Slot,
			Position: cue.Position,
			Name:     newName,
			Color:    newColor,
		}).Apply(context.Background(), d)
		if err != nil || !result.Changed {
			t.Fatalf("slot %d rename/recolor result=%+v err=%v", cue.Slot, result, err)
		}
		var savedBeat, savedCues, savedLoops []byte
		if err := d.QueryRow("SELECT beatData,quickCues,loops FROM PerformanceData WHERE trackId=1").Scan(&savedBeat, &savedCues, &savedLoops); err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(savedBeat, beat) || !bytes.Equal(savedLoops, loops) {
			t.Fatalf("slot %d edit altered beatData or loops", cue.Slot)
		}
		for checkSlot := 1; checkSlot <= 8; checkSlot++ {
			gotBits := nativeSlotSampleBits(t, savedCues, checkSlot)
			if gotBits != originalSamples[checkSlot] {
				t.Fatalf(
					"slot %d sample drifted after editing slot %d: before=%x (%.17g) after=%x (%.17g)",
					checkSlot,
					cue.Slot,
					originalSamples[checkSlot],
					math.Float64frombits(originalSamples[checkSlot]),
					gotBits,
					math.Float64frombits(gotBits),
				)
			}
		}
		after := inspect(t, d, root)
		if after.Cues[idx].Name != newName || after.Cues[idx].Color != newColor || after.Cues[idx].Position != cue.Position {
			t.Fatalf("slot %d inspect after edit: %+v", cue.Slot, after.Cues[idx])
		}
	}
}
