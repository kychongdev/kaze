// Package docker runs Docker operations on the servers Kaze manages.
//
// Every operation names a server by ID. A Connector turns that ID into a
// Docker client, so the same code works whether the daemon is behind an
// agent tunnel (package hub) or on this machine (development).
//
// The package trusts its caller: who may do what is decided in the HTTP
// layer, before a method here is called.
package docker

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	cerrdefs "github.com/containerd/errdefs"
	"github.com/google/uuid"
	"github.com/moby/moby/client"
)

const (
	// callTimeout bounds one ordinary Docker call, such as a list or a stop.
	callTimeout = 30 * time.Second
	// slowTimeout bounds the calls that can take minutes: pruning, and the
	// steps of recreating a container.
	slowTimeout = 10 * time.Minute

	daemonPrefix = "Error response from daemon: "
)

// ErrOffline is returned by a Connector when the server cannot be reached.
var ErrOffline = errors.New("docker: server is offline")

// ErrorKind says why Docker refused an operation.
type ErrorKind int

// Kinds of Error. The zero value is not a valid kind.
const (
	KindUnknown ErrorKind = iota
	// KindNotFound means the container, image, volume or network does not
	// exist.
	KindNotFound
	// KindConflict means the operation does not fit the current state, such
	// as removing a running container or reusing a name.
	KindConflict
	// KindInvalid means Docker rejected the input.
	KindInvalid
	// KindUnavailable means the Docker daemon did not answer.
	KindUnavailable
	// KindFailed means the daemon accepted the request and then could not
	// carry it out, such as starting a container on a port that is taken.
	KindFailed
	// KindDenied means a registry refused a login, or wanted one it did not
	// get.
	KindDenied
)

// Error is a refusal from Docker that the user can act on. Message is
// Docker's own explanation; it names objects but holds no secrets.
type Error struct {
	Kind    ErrorKind
	Message string
	err     error
}

func (e *Error) Error() string {
	return "docker: " + e.Message
}

// Unwrap returns the error the Docker client reported.
func (e *Error) Unwrap() error {
	return e.err
}

// Connector gives access to the Docker daemon of a server.
type Connector interface {
	// Client returns a Docker client for the server. The client is shared:
	// callers must not close it. It returns ErrOffline when the server
	// cannot be reached.
	Client(ctx context.Context, serverID uuid.UUID) (*client.Client, error)
}

// Service runs Docker operations. Create one with New.
type Service struct {
	connector Connector
}

// New returns a Service that reaches servers through connector.
func New(connector Connector) *Service {
	return &Service{connector: connector}
}

// classify turns an error from the Docker client into an *Error when the
// user can act on it. Anything else is wrapped with what was being done.
func classify(err error, doing string) error {
	if err == nil {
		return nil
	}

	kind := KindUnknown

	switch {
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return fmt.Errorf("%s: %w", doing, err)
	case client.IsErrConnectionFailed(err):
		return &Error{Kind: KindUnavailable, Message: "the Docker daemon did not answer", err: err}
	case cerrdefs.IsNotFound(err):
		kind = KindNotFound
	case cerrdefs.IsConflict(err), cerrdefs.IsAlreadyExists(err):
		kind = KindConflict
	case cerrdefs.IsInvalidArgument(err):
		kind = KindInvalid
	case cerrdefs.IsInternal(err), cerrdefs.IsUnavailable(err), cerrdefs.IsNotImplemented(err):
		// The daemon's own words ("port is already allocated") are the only
		// useful thing to tell the user here.
		kind = KindFailed
	}

	if kind == KindUnknown {
		return fmt.Errorf("%s: %w", doing, err)
	}

	return &Error{Kind: kind, Message: strings.TrimPrefix(err.Error(), daemonPrefix), err: err}
}

// invalid returns an Error for input Kaze itself rejects before asking Docker.
func invalid(message string) *Error {
	return &Error{Kind: KindInvalid, Message: message}
}
