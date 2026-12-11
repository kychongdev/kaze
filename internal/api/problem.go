package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"

	"github.com/kychongdev/kaze/internal/access"
	"github.com/kychongdev/kaze/internal/alerts"
	"github.com/kychongdev/kaze/internal/backup"
	"github.com/kychongdev/kaze/internal/cleanup"
	"github.com/kychongdev/kaze/internal/compose"
	"github.com/kychongdev/kaze/internal/docker"
	"github.com/kychongdev/kaze/internal/fleet"
	"github.com/kychongdev/kaze/internal/hub"
	"github.com/kychongdev/kaze/internal/identity"
	"github.com/kychongdev/kaze/internal/metrics"
	"github.com/kychongdev/kaze/internal/preview"
	"github.com/kychongdev/kaze/internal/reboot"
	"github.com/kychongdev/kaze/internal/sshinstall"
	"github.com/kychongdev/kaze/internal/terminal"
	"github.com/kychongdev/kaze/internal/tunnel"
	"github.com/kychongdev/kaze/internal/upgrade"
	"github.com/kychongdev/kaze/internal/uptime"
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

// What a request for something hidden is told. The words are the same
// whether the thing does not exist or the user may not know that it does.
const (
	detailNoGroup  = "No such group."
	detailNoServer = "No such server."
)

// detailBadAgentCredential is what an agent is told when its credential is
// unknown or was taken away. Which of the two it is, is not said.
const detailBadAgentCredential = "The agent credential is not valid. Enroll the server again." // #nosec G101 -- a message, not a credential

func newProblem(status int, detail string) *problemError {
	return &problemError{status: status, detail: detail}
}

// sshStatus is the status of each kind of SSH install failure. A refused
// login is not 401: that would read as the user's own session ending.
var sshStatus = map[sshinstall.Kind]int{
	sshinstall.KindUnreachable: http.StatusBadGateway,
	sshinstall.KindHostKey:     http.StatusConflict,
	sshinstall.KindLogin:       http.StatusUnprocessableEntity,
	sshinstall.KindMachine:     http.StatusConflict,
	sshinstall.KindFailed:      http.StatusBadGateway,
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
	{err: access.ErrUserNotFound, status: http.StatusNotFound, detail: "No such user."},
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
	{err: identity.ErrLoginStale, status: http.StatusUnauthorized, detail: "Start again with your email and password."},
	{err: access.ErrRoleNotFound, status: http.StatusNotFound, detail: "No such role."},
	{err: access.ErrGroupNotFound, status: http.StatusNotFound, detail: detailNoGroup},
	{err: access.ErrNameTaken, status: http.StatusConflict, detail: "This name is already in use."},
	{err: access.ErrInvalidName, status: http.StatusBadRequest, detail: "The name must be 1 to 64 characters."},
	{err: access.ErrInvalidDescription, status: http.StatusBadRequest, detail: "The description must be at most 500 characters."},
	{err: access.ErrUnknownPermission, status: http.StatusBadRequest, detail: "One of the permissions does not exist."},
	{err: access.ErrUnknownRole, status: http.StatusBadRequest, detail: "One of the roles does not exist."},
	{err: access.ErrUnknownGroup, status: http.StatusBadRequest, detail: "One of the groups does not exist."},
	{err: access.ErrTooManyGrants, status: http.StatusBadRequest, detail: "Too many roles and permissions for one user."},
	{err: access.ErrGroupInUse, status: http.StatusConflict, detail: "This group still has servers, uptime checks or backup destinations. Remove or move them first."},
	{err: fleet.ErrServerNotFound, status: http.StatusNotFound, detail: detailNoServer},
	{err: fleet.ErrRegistryNotFound, status: http.StatusNotFound, detail: "No such registry login."},
	{err: fleet.ErrNameTaken, status: http.StatusConflict, detail: "Another server already has this name."},
	{err: fleet.ErrInvalidName, status: http.StatusBadRequest, detail: "The name must be 1 to 64 characters."},
	{err: fleet.ErrUnknownGroup, status: http.StatusNotFound, detail: detailNoGroup},
	{err: fleet.ErrRegistryExists, status: http.StatusConflict, detail: "This group already has a login for that registry."},
	{err: fleet.ErrInvalidHost, status: http.StatusBadRequest, detail: "The registry host must be a host name, such as ghcr.io."},
	{err: fleet.ErrInvalidCredentials, status: http.StatusBadRequest, detail: "The registry username or password is not valid."},
	{err: fleet.ErrEnrollmentTokenInvalid, status: http.StatusUnauthorized, detail: "This enrollment token is not valid or has expired."},
	{err: fleet.ErrAgentCredentialInvalid, status: http.StatusUnauthorized, detail: detailBadAgentCredential},
	{err: docker.ErrOffline, status: http.StatusServiceUnavailable, detail: "The server is offline."},
	{err: metrics.ErrBadRange, status: http.StatusBadRequest, detail: "The time range must end after it starts and be at most 400 days long."},
	{err: preview.ErrDisabled, status: http.StatusConflict, detail: "Previews are not set up on this Kaze: KAZE_PREVIEW_DOMAIN is not set."},
	{err: preview.ErrNotFound, status: http.StatusNotFound, detail: detailNoPreview},
	{err: preview.ErrInvalidPort, status: http.StatusBadRequest, detail: "The port must be between 1 and 65535."},
	{err: preview.ErrInvalidContainer, status: http.StatusBadRequest, detail: "This container's name cannot be used for a preview."},
	{err: alerts.ErrNotFound, status: http.StatusNotFound, detail: "No such alert rule or channel."},
	{err: alerts.ErrNameTaken, status: http.StatusConflict, detail: "Another channel already has this name."},
	{err: alerts.ErrEmailOff, status: http.StatusConflict, detail: "Kaze has no mail server set up, so it cannot send email. Set KAZE_SMTP_HOST and KAZE_SMTP_FROM, then restart Kaze."},
	{err: cleanup.ErrNotFound, status: http.StatusNotFound, detail: "No such cleanup plan or run."},
	{err: cleanup.ErrChanged, status: http.StatusConflict, detail: "Someone changed this plan since you opened it. Close the form and open it again to see their change."},
	{err: cleanup.ErrChangedSincePreview, status: http.StatusConflict, detail: "The plan was changed. Look at the preview again."},
	{err: cleanup.ErrStarted, status: http.StatusConflict, detail: "This run has started already, so it cannot be cancelled."},
	{err: uptime.ErrNotFound, status: http.StatusNotFound, detail: detailNoCheck},
	{err: uptime.ErrChanged, status: http.StatusConflict, detail: "Someone changed this check since you opened it. Close the form and open it again to see their change."},
	{err: backup.ErrNotFound, status: http.StatusNotFound, detail: "No such backup plan, destination, run, backup or restore."},
	{err: backup.ErrInUse, status: http.StatusConflict, detail: "Backup plans use this destination. Change or delete them first."},
	{err: compose.ErrNotFound, status: http.StatusNotFound, detail: "No such Compose project or version on this server."},
	{err: compose.ErrNotManaged, status: http.StatusConflict, detail: "Kaze does not have this project's file: it was started by hand. Import its file first."},
	{err: compose.ErrAlreadyManaged, status: http.StatusConflict, detail: "Kaze already has this project's file."},
	{err: compose.ErrInvalidName, status: http.StatusBadRequest, detail: "A project name is lower-case letters, digits, dashes and underscores, starting with a letter or a digit, at most 63 characters."},
	{err: compose.ErrBusy, status: http.StatusConflict, detail: "Another action is running for this project. Try again when it is done."},
	{err: compose.ErrCleaning, status: http.StatusConflict, detail: "A cleanup is running on this server. Try again when it is done."},
	{err: backup.ErrChanged, status: http.StatusConflict, detail: "Someone changed this since you opened it. Close the form and open it again to see their change."},
	{err: compose.ErrContainersStopped, status: http.StatusConflict, detail: "A backup or restore has stopped containers on this server. Try again when it is done."},
	{err: compose.ErrConnectionLost, status: http.StatusBadGateway, detail: "The connection to the server's agent was lost before the command ended. It may still be running on the server."},
	{err: compose.ErrHookNotFound, status: http.StatusNotFound, detail: "No such hook."},
	{err: compose.ErrHookNameTaken, status: http.StatusConflict, detail: "Another hook of this project already has this name."},
	{err: compose.ErrInvalidHookName, status: http.StatusBadRequest, detail: "A hook's name is 1 to 64 characters."},
	{err: compose.ErrUnknownChannel, status: http.StatusBadRequest, detail: "One of the alert channels does not exist, or there are more than 20."},
	{err: compose.ErrTooManyCalls, status: http.StatusTooManyRequests, detail: "This hook was called too often. Wait a minute and try again."},
	{err: compose.ErrRunNotFound, status: http.StatusNotFound, detail: "No such run of this project."},
	{err: upgrade.ErrNoBinary, status: http.StatusConflict, detail: "Kaze has no agent binary to hand out. Put builds named kaze-linux-amd64 and kaze-linux-arm64 in the folder KAZE_AGENT_DIR names; the container image has them."},
	{err: upgrade.ErrCurrent, status: http.StatusConflict, detail: "The agent runs the version of this Kaze already."},
	{err: upgrade.ErrBusy, status: http.StatusConflict, detail: "This agent is being upgraded already."},
	{err: upgrade.ErrTooOld, status: http.StatusConflict, detail: "This agent is from before Kaze could upgrade agents. Upgrade it by hand once; later upgrades work from here."},
	{err: reboot.ErrOffline, status: http.StatusServiceUnavailable, detail: "The server is offline, so its agent cannot reboot it."},
	{err: reboot.ErrTooOld, status: http.StatusConflict, detail: "This agent is from before Kaze could reboot servers. Upgrade the agent first."},
	{err: hub.ErrNoAgent, status: http.StatusConflict, detail: "This server is reached without an agent, so it cannot run Compose projects or open a host terminal."},
	{err: terminal.ErrInvalidSize, status: http.StatusBadRequest, detail: "The terminal size is out of range."},
	{err: terminal.ErrTooManyShells, status: http.StatusConflict, detail: "Close one of your open terminals on this server first."},
	{err: terminal.ErrNotFound, status: http.StatusNotFound, detail: "This terminal has ended."},
	{err: terminal.ErrNotKept, status: http.StatusConflict, detail: "This server's agent does not keep terminals open. Upgrade the agent to keep terminals open across reloads."},
}

// dockerStatus maps the reason Docker refused something to an HTTP status.
var dockerStatus = map[docker.ErrorKind]int{
	docker.KindNotFound:    http.StatusNotFound,
	docker.KindConflict:    http.StatusConflict,
	docker.KindInvalid:     http.StatusBadRequest,
	docker.KindUnavailable: http.StatusServiceUnavailable,
	// Kaze passed the request on and Docker failed at it.
	docker.KindFailed: http.StatusBadGateway,
	// A registry refused: the login is what to fix, not Kaze or Docker.
	docker.KindDenied: http.StatusUnprocessableEntity,
}

// invalidReason says what is wrong with settings a feature refused.
func invalidReason(err error) (string, bool) {
	if invalid, ok := errors.AsType[*alerts.InvalidError](err); ok {
		return invalid.Reason, true
	}

	if invalid, ok := errors.AsType[*cleanup.InvalidError](err); ok {
		return invalid.Reason, true
	}

	if invalid, ok := errors.AsType[*uptime.InvalidError](err); ok {
		return invalid.Reason, true
	}

	if invalid, ok := errors.AsType[*backup.InvalidError](err); ok {
		return invalid.Reason, true
	}

	return "", false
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

	if reason, ok := invalidReason(err); ok {
		return http.StatusBadRequest, reason, true
	}

	if fileErr, ok := errors.AsType[*compose.FileError](err); ok {
		return http.StatusBadRequest, fileErr.Reason, true
	}

	if failed, ok := errors.AsType[*compose.CommandError](err); ok {
		return http.StatusBadGateway, fmt.Sprintf("docker compose failed with exit code %d. Its output says why.", failed.ExitCode), true
	}

	if sshErr, ok := errors.AsType[*sshinstall.Error](err); ok {
		return sshStatus[sshErr.Kind], sshErr.Message, true
	}

	if status, detail, isAgents := agentProblem(err); isAgents {
		return status, detail, true
	}

	if dockerErr, ok := errors.AsType[*docker.Error](err); ok {
		if status, hasStatus := dockerStatus[dockerErr.Kind]; hasStatus {
			// Docker's own message says what is wrong ("container name
			// already in use"); it names objects but holds no secrets.
			return status, "Docker: " + dockerErr.Message + ".", true
		}
	}

	for _, known := range knownProblems {
		if errors.Is(err, known.err) {
			return known.status, known.detail, true
		}
	}

	return http.StatusInternalServerError, "", false
}

// agentProblem answers the errors that carry an agent's own words about
// why it did not do something. They hold no secrets.
func agentProblem(err error) (status int, detail string, isAgents bool) {
	if failed, ok := errors.AsType[*upgrade.FailedError](err); ok {
		return http.StatusBadGateway, "The agent could not upgrade: " + failed.Reason + ".", true
	}

	if failed, ok := errors.AsType[*reboot.FailedError](err); ok {
		return http.StatusBadGateway, "The server did not reboot: " + failed.Reason + ".", true
	}

	// An agent says in words why it will not do something.
	if refused, ok := errors.AsType[*tunnel.RefusedError](err); ok {
		return http.StatusConflict, refused.Reason, true
	}

	return 0, "", false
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
