package libraryops

import "github.com/alexgorbatchev/engine-cli/internal/undocoverage"

// undoCoverage states what one Undo of the reviewed plan does, from what each action
// records in history:
//   - aggregate registers each copy it creates and records each move, so Undo deletes
//     the copies, moves moved files back, puts back a source whose identical copy was
//     already in place, and restores the stored paths from the collection snapshot;
//   - move records the library relocation, so Undo moves the library folder back and
//     restores the stored paths it rewrote;
//   - delete snapshots the library's databases and preserves each deleted artwork and
//     media file, so Undo brings the library and those files back.
func (p *Plan) undoCoverage() undocoverage.Coverage {
	created, moved, deleted, paths := 0, 0, 0, 0
	for _, f := range p.Files {
		switch p.Action {
		case "aggregate":
			if f.Action == "keep" {
				continue
			}
			paths += len(f.IDs)
			switch {
			case f.Action == "copy" && !f.present:
				created++
			case f.Action == "move" && !f.present:
				moved++
			case f.Action == "move":
				deleted++
			}
		case "move":
			if f.Action == "move" {
				paths += len(f.IDs)
			}
		case "delete":
			if f.Action != "keep" && f.Action != "database" {
				deleted++
			}
		}
	}
	switch p.Action {
	case "move":
		return undocoverage.Of(
			undocoverage.Effect{Kind: undocoverage.KindMovesFilesBack, Count: 1, Unit: undocoverage.UnitLibrary},
			undocoverage.RestoresValues(paths, undocoverage.UnitPath),
		)
	case "delete":
		return undocoverage.Of(
			undocoverage.RestoresRemoved(1, undocoverage.UnitLibrary),
			undocoverage.RestoresDeletedFiles(deleted),
		)
	}
	return undocoverage.Of(
		undocoverage.DeletesCreatedFiles(created),
		undocoverage.MovesFilesBack(moved),
		undocoverage.RestoresDeletedFiles(deleted),
		undocoverage.RestoresValues(paths, undocoverage.UnitPath),
	)
}
