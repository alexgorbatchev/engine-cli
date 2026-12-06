package api

import (
	"context"
	"net/http"
	"time"

	"github.com/alexgorbatchev/engine-cli/internal/progress"
	"github.com/alexgorbatchev/engine-cli/internal/state"
)

const requestCleanupTimeout = 5 * time.Second

// The daemon owns the epoch and all library servers use it. The lifecycle
// lock serializes store transactions without holding the job mutex at SQLite.
func (s *Server) currentRequestEpoch(ctx context.Context) (state.RequestEpoch, bool) {
	owner := s.config.requestOwner
	owner.mu.Lock()
	epoch, closed := owner.requestEpoch, owner.closed
	owner.mu.Unlock()
	if closed || epoch != (state.RequestEpoch{}) {
		return epoch, !closed
	}
	return owner.ensureRequestEpoch(ctx, state.RequestEpoch{})
}

// A nonzero lost epoch comes only from a store transaction that confirmed its
// absence. If another handler already replaced it, keep the new epoch.
func (s *Server) ensureRequestEpoch(ctx context.Context, lost state.RequestEpoch) (state.RequestEpoch, bool) {
	s.requestEpochMu.Lock()
	defer s.requestEpochMu.Unlock()
	s.mu.Lock()
	epoch, closed := s.requestEpoch, s.closed
	if !closed && lost != (state.RequestEpoch{}) && epoch == lost {
		s.lostEpoch = lost
		epoch = state.RequestEpoch{}
		s.requestEpoch = epoch
	}
	s.mu.Unlock()
	if closed {
		return state.RequestEpoch{}, false
	}
	if epoch != (state.RequestEpoch{}) {
		return epoch, true
	}
	var err error
	if s.lostEpoch == (state.RequestEpoch{}) {
		epoch, err = s.state.StartEpoch(ctx, time.Now().UTC())
	} else {
		epoch, _, err = s.state.ReplaceEpoch(ctx, s.lostEpoch, time.Now().UTC())
	}
	if err != nil {
		return state.RequestEpoch{}, false
	}
	s.lostEpoch = state.RequestEpoch{}
	s.mu.Lock()
	if !s.closed {
		s.requestEpoch = epoch
		s.mu.Unlock()
		return epoch, true
	}
	s.mu.Unlock()
	// Close marked shutdown while the store transaction ran. This epoch was
	// never published, but it can still be sealed while we hold the store open.
	s.sealEpoch(epoch)
	return state.RequestEpoch{}, false
}

func (s *Server) sealRequestEpoch() {
	s.requestEpochMu.Lock()
	defer s.requestEpochMu.Unlock()
	s.mu.Lock()
	epoch := s.requestEpoch
	s.requestEpoch = state.RequestEpoch{}
	s.mu.Unlock()
	if epoch != (state.RequestEpoch{}) {
		s.sealEpoch(epoch)
	}
}

func (s *Server) sealEpoch(epoch state.RequestEpoch) {
	ctx, cancel := context.WithTimeout(context.Background(), requestCleanupTimeout)
	defer cancel()
	_, _ = s.state.SealEpoch(ctx, epoch, time.Now().UTC())
}

type requestRecord struct {
	ID        string `json:"id"`
	Status    string `json:"status"`
	JobID     string `json:"job_id,omitempty"`
	HistoryID string `json:"history_id,omitempty"`
	ErrorCode string `json:"error_code,omitempty"`
}

func (s *Server) requestRecord(req state.Request, r *http.Request) requestRecord {
	record := requestRecord{ID: req.ID.String(), JobID: req.JobID, HistoryID: req.HistoryID, ErrorCode: req.ErrorCode}
	switch req.State {
	case state.RequestClosed:
		record.Status = "closed"
	case state.RequestSucceeded:
		record.Status = "succeeded"
	case state.RequestFailed:
		record.Status = "failed"
	case state.RequestCancelled:
		record.Status = "cancelled"
	case state.RequestAdmitted:
		record.Status = "unknown"
		s.mu.Lock()
		j := s.jobs[req.JobID]
		if j != nil && j.view.RequestID == record.ID && j.companionSession == companionSession(r.Context()).ID {
			record.Status = "active"
		}
		s.mu.Unlock()
	}
	return record
}

func parseRequestID(w http.ResponseWriter, value string) (state.RequestID, bool) {
	id, ok := state.ParseRequestID(value)
	if !ok {
		writeError(w, http.StatusBadRequest, "invalid_request_id", "request ID must be 48 lowercase hex characters")
	}
	return id, ok
}

func requestStoreUnavailable(w http.ResponseWriter) {
	writeError(w, http.StatusServiceUnavailable, "request_store_unavailable", "the request store is unavailable")
}

func requestStoreFull(w http.ResponseWriter) {
	writeError(w, http.StatusServiceUnavailable, "request_store_full", "the request store is full")
}

func requestEpochMismatch(w http.ResponseWriter, epoch state.RequestEpoch) {
	writeJSON(w, http.StatusConflict, map[string]any{
		"error": progress.Failure{Code: "request_epoch_mismatch", Message: "the request ID belongs to another epoch"},
		"epoch": epoch.String(),
	})
}

func (s *Server) requestCapability(w http.ResponseWriter, r *http.Request) {
	epoch, ok := s.currentRequestEpoch(r.Context())
	if !ok {
		requestStoreUnavailable(w)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"version": 1, "epoch": epoch.String(), "track_upload": true})
}

func (s *Server) liveRequestID(w http.ResponseWriter, ctx context.Context, value string) (state.RequestID, state.RequestEpoch, bool) {
	id, ok := parseRequestID(w, value)
	if !ok {
		return id, state.RequestEpoch{}, false
	}
	epoch, ok := s.currentRequestEpoch(ctx)
	if !ok {
		requestStoreUnavailable(w)
		return id, epoch, false
	}
	if id.Epoch() != epoch {
		requestEpochMismatch(w, epoch)
		return id, epoch, false
	}
	return id, epoch, true
}

func (s *Server) submitKeyed(w http.ResponseWriter, r *http.Request) {
	id, epoch, ok := s.liveRequestID(w, r.Context(), r.PathValue("id"))
	if !ok {
		return
	}
	op, run := s.bindSubmission(w, r)
	if run == nil {
		return
	}
	if !scheduledWrite(op, run) {
		writeError(w, http.StatusBadRequest, "request_not_a_write", "only scheduled writes accept a request ID")
		return
	}
	s.admitJob(w, r, id, epoch, op, run)
}

func (s *Server) admitJob(w http.ResponseWriter, r *http.Request, id state.RequestID, epoch state.RequestEpoch, op operation, run *boundOperation) {
	ctx := r.Context()
	jobID, err := newJobID()
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, "unavailable", "could not allocate a job")
		return
	}
	result, err := s.state.Admit(context.WithoutCancel(ctx), state.Admission{ID: id, Epoch: epoch, JobID: jobID, Now: time.Now().UTC()})
	if err != nil {
		requestStoreUnavailable(w)
		return
	}
	switch result.Outcome {
	case state.AdmitGranted:
		job, err := s.startJob(op, run, jobID, &id)
		if err != nil {
			cleanup, cancel := context.WithTimeout(context.Background(), requestCleanupTimeout)
			defer cancel()
			_, _ = s.state.AbandonAdmission(cleanup, id, jobID)
			writeError(w, http.StatusServiceUnavailable, "unavailable", err.Error())
			return
		}
		writeAcceptedJob(w, job)
	case state.AdmitExists:
		s.conflictingRequest(w, r, result.Existing)
	case state.AdmitEpochLost:
		epoch, ok := s.config.requestOwner.ensureRequestEpoch(ctx, epoch)
		if !ok {
			requestStoreUnavailable(w)
			return
		}
		requestEpochMismatch(w, epoch)
	case state.AdmitEpochMismatch:
		requestEpochMismatch(w, epoch)
	case state.AdmitEpochSealed:
		writeError(w, http.StatusServiceUnavailable, "unavailable", "server is shutting down")
	case state.AdmitFull:
		requestStoreFull(w)
	}
}

func (s *Server) conflictingRequest(w http.ResponseWriter, r *http.Request, existing state.Request) {
	failure := progress.Failure{Code: "request_already_admitted", Message: "the request was already admitted"}
	if existing.State == state.RequestClosed {
		failure = progress.Failure{Code: "request_closed", Message: "the request was already closed"}
	}
	writeJSON(w, http.StatusConflict, map[string]any{"error": failure, "record": s.requestRecord(existing, r)})
}

func (s *Server) closeRequest(w http.ResponseWriter, r *http.Request) {
	id, ok := parseRequestID(w, r.PathValue("id"))
	if !ok {
		return
	}
	ctx := r.Context()
	epoch, live := s.currentRequestEpoch(ctx)
	if !live {
		epoch = state.RequestEpoch{}
	}
	result, err := s.state.CloseRequest(ctx, epoch, id, time.Now().UTC())
	if err != nil {
		requestStoreUnavailable(w)
		return
	}
	switch result.Outcome {
	case state.CloseExists:
		writeJSON(w, http.StatusOK, s.requestRecord(result.Existing, r))
	case state.CloseInserted, state.CloseSealed:
		writeJSON(w, http.StatusOK, requestRecord{ID: id.String(), Status: "closed"})
	case state.CloseFull:
		requestStoreFull(w)
	case state.CloseUnverifiable:
		if result.EpochLost {
			_, _ = s.config.requestOwner.ensureRequestEpoch(ctx, epoch)
		}
		writeError(w, http.StatusConflict, "request_unverifiable", "the request could not be verified")
	}
}
