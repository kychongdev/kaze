package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"

	"github.com/kychongdev/kaze/internal/access"
	"github.com/kychongdev/kaze/internal/identity"
)

// problemError is an error a handler returns to produce a specific RFC 9457
// problem response. detail is shown to the user, so it is a full sentence
// and never contains technical details.
type problemError struct {
	status int
	detail string
}

func (e *problemError) Error() string {
	return "api: http " + strconv.Itoa(e.status)
}

func newProblem(status int, detail string) *problemError {
	return &problemError{status: status, detail: detail}
}

// knownProblems maps the errors of the feature packages to what the user is
// told. An error that is not listed is a server fault: it is logged in full
// and the user gets a plain 500.
var knownProblems = []struct {
	err    error
	status int
	detail string
}{
	{err: identity.ErrNotFound, status: http.StatusNotFound, detail: "No such user."},
	{err: identity.ErrEmailTaken, status: http.StatusConflict, detail: "Another user already has this email."},
	{err: identity.ErrInvalidEmail, status: http.StatusBadRequest, detail: "The email address is not valid."},
	{err: identity.ErrInvalidName, status: http.StatusBadRequest, detail: "The name must be 1 to 100 characters."},
	{err: identity.ErrPasswordLength, status: http.StatusBadRequest, detail: "The password must be 12 to 128 characters."},
	{err: identity.ErrInvalidCredentials, status: http.StatusUnauthorized, detail: "Wrong email or password."},
	{err: identity.ErrInvalidCode, status: http.StatusUnauthorized, detail: "Wrong code. Wait for a new one and try again."},
	{err: identity.ErrTooManyAttempts, status: http.StatusTooManyRequests, detail: "Too many failed attempts. Try again in 15 minutes."},
	{err: identity.ErrSetupLinkInvalid, status: http.StatusNotFound, detail: "This setup link is not valid or has expired."},
	{err: identity.ErrLastSuperadmin, status: http.StatusConflict, detail: "This is the last active superadmin. Make another one first."},
	{err: identity.ErrSessionInvalid, status: http.StatusUnauthorized, detail: "Log in first."},
	{err: access.ErrRoleNotFound, status: http.StatusNotFound, detail: "No such role."},
	{err: access.ErrGroupNotFound, status: http.StatusNotFound, detail: "No such group."},
	{err: access.ErrNameTaken, status: http.StatusConflict, detail: "This name is already in use."},
	{err: access.ErrInvalidName, status: http.StatusBadRequest, detail: "The name must be 1 to 64 characters."},
	{err: access.ErrInvalidDescription, status: http.StatusBadRequest, detail: "The description must be at most 500 characters."},
	{err: access.ErrUnknownPermission, status: http.StatusBadRequest, detail: "One of the permissions does not exist."},
	{err: access.ErrUnknownRole, status: http.StatusBadRequest, detail: "One of the roles does not exist."},
	{err: access.ErrUnknownGroup, status: http.StatusBadRequest, detail: "One of the groups does not exist."},
	{err: access.ErrTooManyGrants, status: http.StatusBadRequest, detail: "Too many roles and permissions for one user."},
}

// problemFor returns the response for an error a handler returned. isKnown
// is false for unexpected errors.
func problemFor(err error) (status int, detail string, isKnown bool) {
	if problem, ok := errors.AsType[*problemError](err); ok {
		return problem.status, problem.detail, true
	}

	if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
		return http.StatusRequestEntityTooLarge, "The request body is too large.", true
	}

	for _, known := range knownProblems {
		if errors.Is(err, known.err) {
			return known.status, known.detail, true
		}
	}

	return http.StatusInternalServerError, "", false
}

// problemBody is the JSON form of an RFC 9457 problem.
type problemBody struct {
	Type   string `json:"type"`
	Title  string `json:"title"`
	Status int    `json:"status"`
	Detail string `json:"detail,omitempty"`
}

// writeProblem sends a problem response.
func (s *Server) writeProblem(w http.ResponseWriter, r *http.Request, status int, detail string) {
	body, err := json.Marshal(problemBody{
		Type:   "about:blank",
		Title:  http.StatusText(status),
		Status: status,
		Detail: detail,
	})
	if err != nil {
		s.logger.ErrorContext(r.Context(), "encoding problem response", "error", err)
		w.WriteHeader(http.StatusInternalServerError)

		return
	}

	w.Header().Set("Content-Type", "application/problem+json")
	w.WriteHeader(status)
	s.write(w, r, body)
}

// write sends a response body. A failure here means the client went away,
// which is not an error on our side, so it is only noted at debug level.
func (s *Server) write(w http.ResponseWriter, r *http.Request, body []byte) {
	if _, err := w.Write(body); err != nil {
		s.logger.DebugContext(r.Context(), "response was not fully written", "error", err)
	}
}
