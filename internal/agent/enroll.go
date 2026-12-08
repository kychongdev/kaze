package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"

	"github.com/google/uuid"
)

const (
	enrollPath  = "/api/v1/agent/enroll"
	connectPath = "/api/v1/agent/connect"

	// maxResponseBytes caps what is read of an answer from Kaze.
	maxResponseBytes = 64 << 10
)

// RefusedError is returned when Kaze answered a request with an error.
// Detail is Kaze's own explanation, written for people.
type RefusedError struct {
	Status int
	Detail string
}

func (e *RefusedError) Error() string {
	if e.Detail == "" {
		return fmt.Sprintf("agent: kaze answered %d %s", e.Status, http.StatusText(e.Status))
	}

	return "agent: kaze refused: " + e.Detail
}

// EnrollParams describes how to join Kaze.
type EnrollParams struct {
	// ServerURL is the address of Kaze, such as https://kaze.example.com.
	ServerURL string
	// Token is the one-time enrollment token.
	Token string
	// ConfigPath is where the agent's config file is written.
	ConfigPath string
	// CAFile and DockerHost are stored in the config file as they are.
	CAFile     string
	DockerHost string
	// ShellUser and NoTerminal are the host terminal's settings, stored in
	// the config file as they are.
	ShellUser  string
	NoTerminal bool
	// Force replaces an existing config file, for a server that enrolls
	// again after its credential was taken away.
	Force bool
	// Version is the version of this binary.
	Version string
}

// Enrolled says what Enroll did.
type Enrolled struct {
	ServerID   uuid.UUID
	ServerName string
	ConfigPath string
}

// Enroll trades an enrollment token for a credential and writes the
// agent's config file. The token works once: after a successful Enroll it
// is used up.
//
// It returns ErrAlreadyEnrolled when the config file exists and Force is
// not set, ErrInvalidConfig for a bad address, and a *RefusedError when
// Kaze turned the token down.
func Enroll(ctx context.Context, params EnrollParams) (Enrolled, error) {
	serverURL, err := parseServerURL(params.ServerURL)
	if err != nil {
		return Enrolled{}, err
	}

	if params.Token == "" {
		return Enrolled{}, fmt.Errorf("%w: the enrollment token is missing", ErrInvalidConfig)
	}

	cfg := Config{
		ServerURL:  serverURL.String(),
		CAFile:     params.CAFile,
		DockerHost: params.DockerHost,
		ShellUser:  params.ShellUser,
		NoTerminal: params.NoTerminal,
	}
	if _, _, err := cfg.dockerAddress(); err != nil {
		return Enrolled{}, err
	}

	if !shellUserPattern.MatchString(cfg.shellUser()) {
		return Enrolled{}, fmt.Errorf("%w: the shell user must be the name of an account on this server", ErrInvalidConfig)
	}

	// Checked before the token is spent: a token is good for one try.
	if _, err := os.Stat(params.ConfigPath); err == nil && !params.Force {
		return Enrolled{}, fmt.Errorf("%w: %s exists", ErrAlreadyEnrolled, params.ConfigPath)
	} else if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return Enrolled{}, fmt.Errorf("checking agent config: %w", err)
	}

	client, err := newHTTPClient(params.CAFile)
	if err != nil {
		return Enrolled{}, err
	}

	defer client.CloseIdleConnections()

	answer, err := requestEnrollment(ctx, client, cfg.ServerURL, params)
	if err != nil {
		return Enrolled{}, err
	}

	cfg.ServerID = answer.ServerID
	cfg.Credential = answer.Credential

	if err := cfg.validate(); err != nil {
		return Enrolled{}, fmt.Errorf("kaze sent an unusable answer: %w", err)
	}

	if err := cfg.save(params.ConfigPath); err != nil {
		return Enrolled{}, err
	}

	return Enrolled{ServerID: answer.ServerID, ServerName: answer.ServerName, ConfigPath: params.ConfigPath}, nil
}

// enrollRequest and enrollAnswer are the bodies of POST /agent/enroll.
type enrollRequest struct {
	Token        string `json:"token"`
	Hostname     string `json:"hostname,omitempty"`
	OS           string `json:"os,omitempty"`
	Arch         string `json:"arch,omitempty"`
	Kernel       string `json:"kernel,omitempty"`
	AgentVersion string `json:"agent_version,omitempty"`
}

type enrollAnswer struct {
	ServerID   uuid.UUID `json:"server_id"`
	ServerName string    `json:"server_name"`
	Credential string    `json:"credential"` // #nosec G117 -- read from Kaze's answer and written to the root-only config file
}

func requestEnrollment(ctx context.Context, client *http.Client, serverURL string, params EnrollParams) (enrollAnswer, error) {
	facts := readHostFacts()

	body, err := json.Marshal(enrollRequest{
		Token:        params.Token,
		Hostname:     facts.hostname,
		OS:           facts.os,
		Arch:         facts.arch,
		Kernel:       facts.kernel,
		AgentVersion: params.Version,
	})
	if err != nil {
		return enrollAnswer{}, fmt.Errorf("encoding enrollment request: %w", err)
	}

	ctx, cancel := context.WithTimeout(ctx, handshakeTimeout)
	defer cancel()

	request, err := http.NewRequestWithContext(ctx, http.MethodPost, serverURL+enrollPath, bytes.NewReader(body))
	if err != nil {
		return enrollAnswer{}, fmt.Errorf("building enrollment request: %w", err)
	}

	request.Header.Set("Content-Type", "application/json")

	response, err := client.Do(request) // #nosec G704 -- the address is the one the operator gave and parseServerURL checked
	if err != nil {
		return enrollAnswer{}, fmt.Errorf("reaching kaze: %w", err)
	}

	defer func() { _ = response.Body.Close() }()

	raw, err := io.ReadAll(io.LimitReader(response.Body, maxResponseBytes))
	if err != nil {
		return enrollAnswer{}, fmt.Errorf("reading kaze's answer: %w", err)
	}

	if response.StatusCode != http.StatusCreated {
		return enrollAnswer{}, refusal(response.StatusCode, raw)
	}

	var answer enrollAnswer
	if err := json.Unmarshal(raw, &answer); err != nil {
		// The decode error is not kept: it can quote the credential.
		return enrollAnswer{}, errors.New("agent: kaze sent an answer that is not valid json")
	}

	return answer, nil
}

// refusal builds a RefusedError from an error answer. Kaze answers with
// problem details; anything else (a proxy's error page) gives no detail.
func refusal(status int, body []byte) *RefusedError {
	var problem struct {
		Detail string `json:"detail"`
	}

	// A body that is not a problem document simply leaves Detail empty.
	_ = json.Unmarshal(body, &problem)

	return &RefusedError{Status: status, Detail: problem.Detail}
}
