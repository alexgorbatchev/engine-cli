package api

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"mime"
	"net/http"
	"sort"
	"time"

	"github.com/alexgorbatchev/engine-cli/internal/artwork"
	"github.com/alexgorbatchev/engine-cli/internal/history"
	"github.com/alexgorbatchev/engine-cli/internal/progress"
	"github.com/alexgorbatchev/engine-cli/internal/state"
	"github.com/alexgorbatchev/engine-cli/internal/track"
)

type Job struct {
	CreatedAt         time.Time                      `json:"created_at"`
	StartedAt         *time.Time                     `json:"started_at,omitempty"`
	FinishedAt        *time.Time                     `json:"finished_at,omitempty"`
	Parameters        map[string]json.RawMessage     `json:"parameters"`
	ParametersOmitted []string                       `json:"parameters_omitted,omitempty"`
	ID                string                         `json:"id"`
	ActivityID        string                         `json:"activity_id,omitempty"`
	RequestID         string                         `json:"request_id,omitempty"`
	Operation         string                         `json:"operation"`
	State             string                         `json:"state"`
	StopRequested     bool                           `json:"stop_requested,omitempty"`
	Progress          progress.Event                 `json:"progress"`
	Result            any                            `json:"result,omitempty"`
	Error             *progress.Failure              `json:"error,omitempty"`
	HistoryID         string                         `json:"history_id,omitempty"`
	SmartlistRepair   *history.SmartlistRepairResult `json:"smartlist_repair,omitempty"`
}

type job struct {
	companionSession string
	view             Job
	events           []progress.Event
	changed          chan struct{}
	cancel           context.CancelFunc
	stop             func()
	terminal         *progress.Event
	reduceResult     func(any, json.RawMessage) any
	preview          bool
	requestID        *state.RequestID
}

func terminal(state string) bool {
	return state == "succeeded" || state == "failed" || state == "cancelled"
}

func (s *Server) catalog(w http.ResponseWriter, r *http.Request) {
	ops := make([]operation, 0, len(s.operations))
	for _, op := range s.operations {
		ops = append(ops, op)
	}
	sort.Slice(ops, func(i, j int) bool { return ops[i].Name < ops[j].Name })
	writeJSON(w, http.StatusOK, ops)
}

func (s *Server) submit(w http.ResponseWriter, r *http.Request) {
	op, run := s.bindSubmission(w, r)
	if run == nil {
		return
	}
	j, err := s.start(op, run)
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, "unavailable", err.Error())
		return
	}
	writeAcceptedJob(w, j)
}

func (s *Server) bindSubmission(w http.ResponseWriter, r *http.Request) (operation, *boundOperation) {
	name := r.PathValue("operation")
	session := companionSession(r.Context())
	op, ok := s.operations[name]
	allowed, fields := companionOperation(name, session.Access.AllowEdits)
	if !ok || (session.ID != "" && !allowed) {
		writeError(w, http.StatusNotFound, "unknown_operation", "operation not found")
		return operation{}, nil
	}
	media, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || media != "application/json" {
		writeError(w, http.StatusUnsupportedMediaType, "invalid_content_type", "use application/json")
		return operation{}, nil
	}
	limit := int64(maxRequestBytes)
	if name == "track.batch.update" || name == track.FileCoverOperation {
		limit += int64(base64.StdEncoding.EncodedLen(artwork.MaxUploadBytes))
	}
	raw, err := decodeRequest(http.MaxBytesReader(w, r.Body, limit))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return operation{}, nil
	}
	if session.ID != "" && fields != nil {
		if status, message := s.validateCompanionOperation(name, fields, raw, session.ID); status != 0 {
			writeError(w, status, "companion_operation_denied", message)
			return operation{}, nil
		}
	}
	run, err := op.bind(raw)
	if err != nil {
		writeError(w, http.StatusBadRequest, bindErrorCode(err), err.Error())
		return operation{}, nil
	}
	run.companionSession = session.ID
	return op, run
}

func writeAcceptedJob(w http.ResponseWriter, j Job) {
	w.Header().Set("Location", "/v1/jobs/"+j.ID)
	writeJSON(w, http.StatusAccepted, j)
}

func newJobID() (string, error) {
	var idBytes [16]byte
	if _, err := rand.Read(idBytes[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(idBytes[:]), nil
}

func (s *Server) start(op operation, run *boundOperation) (Job, error) {
	id, err := newJobID()
	if err != nil {
		return Job{}, err
	}
	return s.startJob(op, run, id, nil)
}

func (s *Server) startJob(op operation, run *boundOperation, id string, requestID *state.RequestID) (Job, error) {
	ctx, cancel := context.WithCancel(context.Background())
	started := false
	defer func() {
		if !started {
			cancel()
		}
	}()
	parameters, omitted := jobParameters(op, run.parameters)
	j := &job{view: Job{ID: id, Operation: op.Name, State: "queued", CreatedAt: time.Now().UTC(), Parameters: parameters, ParametersOmitted: omitted}, changed: make(chan struct{}), cancel: cancel, stop: cancel, reduceResult: op.reduceResult, preview: run.preview, companionSession: run.companionSession}
	effect := scheduledEffect(op, run)
	if !run.preview && (effect == "collection" || effect == "filesystem") {
		// The observation ID cannot be used to fetch or cancel the job.
		sum := sha256.Sum256([]byte(id))
		j.view.ActivityID = hex.EncodeToString(sum[:])
	}
	if requestID != nil {
		j.requestID = requestID
		j.view.RequestID = requestID.String()
	}
	ctx = progress.WithJobReporter(ctx, id, func(e progress.Event) { s.record(j, e) })
	// Initialize the event stream before publishing the job to request handlers.
	queued := progress.Event{Type: "queued", Phase: op.Name}
	if (op.Name == "track.tags.edit" || op.Name == track.FileCoverOperation) && !run.preview {
		ctx, j.stop = track.WithTagEditStop(ctx, cancel)
		queued.FilesWritten = new(0)
	}
	progress.Emit(ctx, queued)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return Job{}, fmt.Errorf("server is shutting down")
	}
	if len(s.jobs) >= maxJobs && !s.evictFinished() {
		return Job{}, fmt.Errorf("job capacity reached; retry later")
	}
	s.jobs[id] = j
	s.order = append(s.order, id)
	accepted := j.view
	s.workers.Add(1)
	started = true
	go s.work(ctx, j, op, run)
	return accepted, nil
}

// evictFinished frees one slot under s.mu, oldest first. Finished dry runs go
// before every other finished job: a client replaces a preview with a fresh
// one, while a finished write's result is what it reports to the person.
func (s *Server) evictFinished() bool {
	victim := -1
	for i, id := range s.order {
		j := s.jobs[id]
		if !terminal(j.view.State) {
			continue
		}
		if j.preview {
			victim = i
			break
		}
		if victim < 0 {
			victim = i
		}
	}
	if victim < 0 {
		return false
	}
	delete(s.jobs, s.order[victim])
	s.order = append(s.order[:victim], s.order[victim+1:]...)
	return true
}

func (j *job) append(event progress.Event) {
	// Child tool and terminal events do not replace the file-tag batch counts.
	if previous := j.view.Progress; previous.FilesWritten != nil && event.FilesWritten == nil {
		event.FilesWritten = previous.FilesWritten
		event.Processed = previous.Processed
		event.Total = previous.Total
	}
	j.view.Progress = event
	if len(j.events) == maxEvents {
		copy(j.events, j.events[1:])
		j.events = j.events[:maxEvents-1]
	}
	j.events = append(j.events, event)
	close(j.changed)
	j.changed = make(chan struct{})
}

func (s *Server) record(j *job, e progress.Event) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if e.Type == "complete" || e.Type == "error" || e.Type == "cancelled" {
		j.terminal = &e
		return
	}
	if e.Type == "result" && j.reduceResult != nil {
		j.view.Result = j.reduceResult(j.view.Result, e.Result)
	}
	if e.Type == "smartlist_repair" {
		var repair history.SmartlistRepairResult
		if err := json.Unmarshal(e.Result, &repair); err == nil && repair.Applied {
			j.view.SmartlistRepair = &repair
		}
	}
	j.append(e)
}

func (s *Server) work(ctx context.Context, j *job, op operation, run *boundOperation) {
	defer s.workers.Done()
	defer j.cancel()
	result, historyID, err := s.runOperation(ctx, j, op, run)
	s.mu.Lock()
	end := state.RequestEnd{HistoryID: historyID, State: state.RequestSucceeded}
	if result != nil {
		j.view.Result = result
	}
	j.view.HistoryID = historyID
	j.view.FinishedAt = new(time.Now().UTC())
	j.view.StopRequested = false
	j.view.State = "succeeded"
	if err != nil {
		j.view.State = "failed"
		end.State = state.RequestFailed
		if ctx.Err() != nil {
			j.view.State = "cancelled"
			end.State = state.RequestCancelled
		}
		j.view.Error = &progress.Failure{Code: j.terminal.ErrorCode, Message: j.terminal.Error}
		end.ErrorCode = j.terminal.ErrorCode
	}
	j.append(*j.terminal)
	s.mu.Unlock()
	if j.requestID != nil {
		persistCtx, cancel := context.WithTimeout(context.Background(), requestCleanupTimeout)
		defer cancel()
		_, _ = s.state.FinishRequest(persistCtx, *j.requestID, j.view.ID, end)
	}
}

func (s *Server) runOperation(ctx context.Context, j *job, op operation, run *boundOperation) (result any, historyID string, err error) {
	defer func() {
		if err == nil && !run.preview {
			s.resumeRelocatedIntake(op.Name, result)
		}
	}()
	if op.Name == "intake.import" {
		// Final receipt reconciliation must observe completed History, after
		// both native and API collection owners have been released.
		defer s.intake.wake(s.config.LibraryDir)
	}
	if run.prepare != nil {
		s.markJobRunning(j)
	}
	return s.executeOwned(ctx, op, run, func(ctx context.Context) (func() error, error) {
		resume, err := s.replacementIntake(ctx, op, run)
		var release func()
		if err == nil {
			release, err = s.acquireOperation(ctx, op, run)
		}
		finish := func() error {
			// A resumed worker can need the scheduler, so release it first.
			if release != nil {
				release()
			}
			if resume != nil {
				return resume()
			}
			return nil
		}
		if err == nil {
			s.markJobRunning(j)
		}
		return finish, err
	})
}

func (s *Server) markJobRunning(j *job) {
	if j == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if j.view.StartedAt == nil {
		j.view.State = "running"
		j.view.StartedAt = new(time.Now().UTC())
	}
}

// Active library writes are visible to observers even while they hold the
// collection barrier. The response contains no job IDs, parameters or results.
type activeLibraryWrite struct {
	ActivityID string     `json:"activity_id"`
	Operation  string     `json:"operation"`
	State      string     `json:"state"`
	CreatedAt  time.Time  `json:"created_at"`
	StartedAt  *time.Time `json:"started_at,omitempty"`
}

func (s *Server) activeLibraryWrites(w http.ResponseWriter, _ *http.Request) {
	s.mu.Lock()
	writes := make([]activeLibraryWrite, 0)
	for _, id := range s.order {
		view := s.jobs[id].view
		if view.ActivityID != "" && !terminal(view.State) {
			writes = append(writes, activeLibraryWrite{
				ActivityID: view.ActivityID,
				Operation:  view.Operation,
				State:      view.State,
				CreatedAt:  view.CreatedAt,
				StartedAt:  view.StartedAt,
			})
		}
	}
	s.mu.Unlock()
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, writes)
}

func (s *Server) status(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	j, ok := s.requestJob(r)
	var view Job
	if ok {
		view = j.view
	}
	s.mu.Unlock()
	if !ok {
		writeError(w, http.StatusNotFound, "unknown_job", "job not found or expired")
		return
	}
	writeJSON(w, http.StatusOK, view)
}

func (s *Server) cancel(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	j, ok := s.requestJob(r)
	var view Job
	if ok {
		j.stop()
		j.view.StopRequested = j.view.Progress.FilesWritten != nil && !terminal(j.view.State)
		view = j.view
	}
	s.mu.Unlock()
	if !ok {
		writeError(w, http.StatusNotFound, "unknown_job", "job not found or expired")
		return
	}
	writeJSON(w, http.StatusAccepted, view)
}

// requestJob is called with s.mu held.
func (s *Server) requestJob(r *http.Request) (*job, bool) {
	j, ok := s.jobs[r.PathValue("id")]
	return j, ok && j.companionSession == companionSessionID(r.Context())
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	data, err := json.Marshal(value)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "invalid_response", "response encoding failed")
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(append(data, '\n')) // A disconnected client cannot receive a second error response.
}

func writeError(w http.ResponseWriter, status int, code, message string) {
	writeJSON(w, status, map[string]any{"error": progress.Failure{Code: code, Message: message}})
}
