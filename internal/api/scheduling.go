package api

import "context"

// Readers take one token; collection writers take them all. Unlike an RWMutex,
// the weighted semaphore lets cancelled queued jobs and shutdown return promptly.
const collectionCapacity int64 = maxJobs * maxOpenLibraries

func scheduledEffect(op operation, bound *boundOperation) string {
	effect := bound.effect
	if effect == "" {
		effect = op.Effect
	}
	return effect
}

func scheduledWrite(op operation, bound *boundOperation) bool {
	// Backup/export write output files but deliberately have read effects in
	// the catalog: neither modifies the source collection or creates history.
	return scheduledEffect(op, bound) != "read" || bound.installsTools || op.Name == "library.backup" || op.Name == "library.fixture.capture" || ((op.Name == "migrate.export" || op.Name == "playlist.export") && !bound.preview)
}

func (s *Server) acquireOperation(ctx context.Context, op operation, bound *boundOperation) (func(), error) {
	writes := scheduledWrite(op, bound)
	if writes {
		select {
		case s.gate <- struct{}{}:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	weight := int64(1)
	// Raw file paths can resolve to collection media during execution. Reserve
	// exclusive access before that resolution, snapshots, or plan validation.
	effect := scheduledEffect(op, bound)
	if effect == "collection" || effect == "filesystem" {
		weight = collectionCapacity
	}
	if err := s.collection.Acquire(ctx, weight); err != nil {
		if writes {
			<-s.gate
		}
		return nil, err
	}
	return func() {
		s.collection.Release(weight)
		if writes {
			<-s.gate
		}
	}, nil
}
