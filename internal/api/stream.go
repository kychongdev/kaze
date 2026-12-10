package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"time"
)

const (
	// streamOpenDelay is how long a stream may stay silent before its
	// headers are sent anyway. Until then a failure (a container that does
	// not exist, say) can still be answered with a normal error response.
	streamOpenDelay = time.Second
	// streamPingInterval keeps proxies from closing a quiet stream and lets
	// Kaze notice a client that went away.
	streamPingInterval = 15 * time.Second
)

// Names of the messages every event stream can end with.
const (
	eventEnd   = "end"
	eventError = "error"
)

// errCancelled is what the audit log records for work that stopped because
// the client closed the connection.
var errCancelled = newProblem(http.StatusRequestTimeout, "The request was cancelled before it finished.")

// sendFunc sends one message of an event stream: an event name and a value
// that is sent as JSON.
type sendFunc func(event string, payload any) error

// streamResponse is the response of an operation that answers with
// server-sent events. The generated code calls one of its Visit methods to
// write the response; they all do the same.
type streamResponse struct {
	serve func(w http.ResponseWriter) error
}

// VisitStreamDockerEventsResponse implements the generated response type.
func (r streamResponse) VisitStreamDockerEventsResponse(w http.ResponseWriter) error {
	return r.serve(w)
}

// VisitStreamContainerLogsResponse implements the generated response type.
func (r streamResponse) VisitStreamContainerLogsResponse(w http.ResponseWriter) error {
	return r.serve(w)
}

// VisitStreamContainerStatsResponse implements the generated response type.
func (r streamResponse) VisitStreamContainerStatsResponse(w http.ResponseWriter) error {
	return r.serve(w)
}

// VisitStreamServerMetricsResponse implements the generated response type.
func (r streamResponse) VisitStreamServerMetricsResponse(w http.ResponseWriter) error {
	return r.serve(w)
}

// VisitDeployComposeProjectResponse implements the generated response type.
func (r streamResponse) VisitDeployComposeProjectResponse(w http.ResponseWriter) error {
	return r.serve(w)
}

// VisitDeleteComposeProjectResponse implements the generated response type.
func (r streamResponse) VisitDeleteComposeProjectResponse(w http.ResponseWriter) error {
	return r.serve(w)
}

// VisitRollbackComposeProjectResponse implements the generated response type.
func (r streamResponse) VisitRollbackComposeProjectResponse(w http.ResponseWriter) error {
	return r.serve(w)
}

// VisitPullComposeProjectResponse implements the generated response type.
func (r streamResponse) VisitPullComposeProjectResponse(w http.ResponseWriter) error {
	return r.serve(w)
}

// VisitRestartComposeProjectResponse implements the generated response type.
func (r streamResponse) VisitRestartComposeProjectResponse(w http.ResponseWriter) error {
	return r.serve(w)
}

// VisitDownComposeProjectResponse implements the generated response type.
func (r streamResponse) VisitDownComposeProjectResponse(w http.ResponseWriter) error {
	return r.serve(w)
}

// VisitPullImageResponse implements the generated response type.
func (r streamResponse) VisitPullImageResponse(w http.ResponseWriter) error {
	return r.serve(w)
}

// VisitInstallAgentOverSSHResponse implements the generated response type.
func (r streamResponse) VisitInstallAgentOverSSHResponse(w http.ResponseWriter) error {
	return r.serve(w)
}

// VisitRepairAgentOverSSHResponse implements the generated response type.
func (r streamResponse) VisitRepairAgentOverSSHResponse(w http.ResponseWriter) error {
	return r.serve(w)
}

// VisitUpgradeAllAgentsResponse implements the generated response type.
func (r streamResponse) VisitUpgradeAllAgentsResponse(w http.ResponseWriter) error {
	return r.serve(w)
}

// stream returns the response for an event stream. run produces the
// messages and returns when the stream is over.
//
// An error from run before anything was sent becomes a normal error
// response. After that the status line is gone, so the error is sent as a
// last "error" message instead.
//
// For an audited operation the audit entry is written when the stream ends,
// not when it starts, so the entry says whether the work succeeded.
func (s *Server) stream(ctx context.Context, run func(send sendFunc) error) streamResponse {
	return s.streamWith(ctx, run, false)
}

// streamToEnd is stream for work that goes on when the client leaves, such
// as a deploy. The audit entry then records how the work really ended,
// not that it was cancelled.
func (s *Server) streamToEnd(ctx context.Context, run func(send sendFunc) error) streamResponse {
	return s.streamWith(ctx, run, true)
}

func (s *Server) streamWith(ctx context.Context, run func(send sendFunc) error, runsToEnd bool) streamResponse {
	finishAudit := s.deferAudit(ctx)

	return streamResponse{serve: func(w http.ResponseWriter) error {
		out := &eventWriter{w: w, controller: http.NewResponseController(w)}

		stopPings := out.startPings()
		err := run(out.send)

		stopPings()

		// A client that closed the stream gets no answer. The audit log
		// still says that the work was cut short.
		if ctx.Err() != nil || out.isClientGone() {
			if err != nil && !runsToEnd {
				err = errCancelled
			}

			finishAudit(err)

			return nil
		}

		finishAudit(err)

		if err == nil || !out.hasStarted() {
			return err
		}

		status, detail, isKnown := problemFor(err)
		if !isKnown {
			s.logger.ErrorContext(ctx, "stream failed", "error", err)
		}

		problem := problemBody{Type: "about:blank", Title: http.StatusText(status), Status: status, Detail: detail}
		if sendErr := out.send(eventError, problem); sendErr != nil {
			s.logger.DebugContext(ctx, "stream error was not delivered", "error", sendErr)
		}

		return nil
	}}
}

// deferAudit takes the audit entry of the current request out of the normal
// flow, which writes it as soon as the handler returns. The returned
// function writes it instead, with the outcome of work that finishes later.
// For an operation that is not audited it does nothing.
func (s *Server) deferAudit(ctx context.Context) func(err error) {
	draft, isAudited := ctx.Value(keyAudit).(*auditDraft)
	if !isAudited {
		return func(error) {}
	}

	draft.isSkipped = true

	return func(err error) {
		if err != nil {
			markFailed(draft, err)
		}

		s.audit.Record(ctx, draft.entry)
	}
}

// eventWriter writes server-sent events. It is safe for concurrent use,
// because pings are written from their own goroutine.
type eventWriter struct {
	mu         sync.Mutex
	w          http.ResponseWriter
	controller *http.ResponseController
	isStarted  bool
	// isBroken is set when a write failed, which means the client left.
	isBroken bool
}

// send writes one message and flushes it to the client.
func (e *eventWriter) send(event string, payload any) error {
	data, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("encoding stream message: %w", err)
	}

	e.mu.Lock()
	defer e.mu.Unlock()

	e.start()

	if _, err := fmt.Fprintf(e.w, "event: %s\ndata: %s\n\n", event, data); err != nil {
		e.isBroken = true

		return fmt.Errorf("writing stream message: %w", err)
	}

	return e.flush()
}

// ping writes a comment line, which clients ignore.
func (e *eventWriter) ping() error {
	e.mu.Lock()
	defer e.mu.Unlock()

	e.start()

	if _, err := e.w.Write([]byte(": ping\n\n")); err != nil {
		e.isBroken = true

		return fmt.Errorf("writing stream ping: %w", err)
	}

	return e.flush()
}

// isClientGone reports whether a write to the client has failed.
func (e *eventWriter) isClientGone() bool {
	e.mu.Lock()
	defer e.mu.Unlock()

	return e.isBroken
}

func (e *eventWriter) hasStarted() bool {
	e.mu.Lock()
	defer e.mu.Unlock()

	return e.isStarted
}

// start sends the response headers. The caller holds the lock.
func (e *eventWriter) start() {
	if e.isStarted {
		return
	}

	e.isStarted = true

	// The server's read and write timeouts are meant for short requests and
	// would cut a stream off after a minute. Not every ResponseWriter can
	// change them (test recorders cannot), which is fine.
	_ = e.controller.SetWriteDeadline(time.Time{})
	_ = e.controller.SetReadDeadline(time.Time{})

	header := e.w.Header()
	header.Set("Content-Type", "text/event-stream")
	// Tells nginx-style proxies not to hold messages back.
	header.Set("X-Accel-Buffering", "no")
	e.w.WriteHeader(http.StatusOK)
}

func (e *eventWriter) flush() error {
	if err := e.controller.Flush(); err != nil && !errors.Is(err, http.ErrNotSupported) {
		e.isBroken = true

		return fmt.Errorf("flushing stream: %w", err)
	}

	return nil
}

// startPings sends a first ping after streamOpenDelay, which opens the
// stream for the client, and then one every streamPingInterval. The
// returned function stops the pings and waits until they have stopped.
func (e *eventWriter) startPings() (stop func()) {
	done := make(chan struct{})

	var pinger sync.WaitGroup

	pinger.Go(func() {
		timer := time.NewTimer(streamOpenDelay)
		defer timer.Stop()

		for {
			select {
			case <-done:
				return
			case <-timer.C:
				if err := e.ping(); err != nil {
					// The client is gone. The work notices through its
					// context; there is nothing more to send.
					return
				}

				timer.Reset(streamPingInterval)
			}
		}
	})

	return func() {
		close(done)
		pinger.Wait()
	}
}

// rawJSONResponse sends JSON that Docker produced, byte for byte. Decoding
// it into Go values first would round the large numbers in it.
type rawJSONResponse struct {
	body json.RawMessage
}

func (r rawJSONResponse) write(w http.ResponseWriter) error {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)

	if _, err := w.Write(r.body); err != nil {
		return fmt.Errorf("writing response: %w", err)
	}

	return nil
}

// VisitGetDockerInfoResponse implements the generated response type.
func (r rawJSONResponse) VisitGetDockerInfoResponse(w http.ResponseWriter) error {
	return r.write(w)
}

// VisitGetDockerVersionResponse implements the generated response type.
func (r rawJSONResponse) VisitGetDockerVersionResponse(w http.ResponseWriter) error {
	return r.write(w)
}

// VisitInspectContainerResponse implements the generated response type.
func (r rawJSONResponse) VisitInspectContainerResponse(w http.ResponseWriter) error {
	return r.write(w)
}

// VisitInspectImageResponse implements the generated response type.
func (r rawJSONResponse) VisitInspectImageResponse(w http.ResponseWriter) error {
	return r.write(w)
}

// VisitInspectNetworkResponse implements the generated response type.
func (r rawJSONResponse) VisitInspectNetworkResponse(w http.ResponseWriter) error {
	return r.write(w)
}
