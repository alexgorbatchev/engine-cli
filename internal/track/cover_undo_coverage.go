package track

import "github.com/alexgorbatchev/engine-cli/internal/undocoverage"

// coverUndoCoverage states what one Undo does to the library covers a write sets:
// a replaced cover comes back, and a cover given to a track that had none is removed.
func coverUndoCoverage(replaced, added int) undocoverage.Coverage {
	return undocoverage.Of(coverUndoEffects(replaced, added)...)
}

func coverUndoEffects(replaced, added int) []undocoverage.Effect {
	return []undocoverage.Effect{
		undocoverage.RestoresValues(replaced, undocoverage.UnitCover),
		undocoverage.RemovesAdded(added, undocoverage.UnitCover),
	}
}
