package docker

import (
	"context"
	"fmt"

	"github.com/google/uuid"
	"github.com/moby/moby/client"
)

// ExecParams describes a command to run inside a container with a terminal.
type ExecParams struct {
	// Command is the program and its arguments, such as ["/bin/sh"].
	Command []string
	// User runs the command as this user; empty means the container's own.
	User string
	// Cols and Rows are the size of the terminal the user sees.
	Cols uint
	Rows uint
}

// ExecSession is a running command inside a container, with its terminal.
// Read gives what the command prints, Write sends what the user types.
// Close must be called when done.
type ExecSession struct {
	docker   *client.Client
	id       string
	attached client.HijackedResponse
}

// Exec starts a command inside a running container and attaches a terminal
// to it.
func (s *Service) Exec(
	ctx context.Context,
	serverID uuid.UUID,
	containerID string,
	params ExecParams,
) (*ExecSession, error) {
	if len(params.Command) == 0 {
		return nil, invalid("a command is required")
	}

	docker, err := s.connector.Client(ctx, serverID)
	if err != nil {
		return nil, err
	}

	size := client.ConsoleSize{Height: params.Rows, Width: params.Cols}

	setupCtx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()

	created, err := docker.ExecCreate(setupCtx, containerID, client.ExecCreateOptions{
		User:         params.User,
		TTY:          true,
		ConsoleSize:  size,
		AttachStdin:  true,
		AttachStdout: true,
		AttachStderr: true,
		Cmd:          params.Command,
	})
	if err != nil {
		return nil, classify(err, "creating exec")
	}

	attached, err := docker.ExecAttach(setupCtx, created.ID, client.ExecAttachOptions{TTY: true, ConsoleSize: size})
	if err != nil {
		return nil, classify(err, "attaching to exec")
	}

	return &ExecSession{docker: docker, id: created.ID, attached: attached.HijackedResponse}, nil
}

// Read reads what the command printed. It returns io.EOF when the command
// has ended.
func (e *ExecSession) Read(buffer []byte) (int, error) {
	// io.EOF must pass through unchanged, so the error is not wrapped.
	return e.attached.Reader.Read(buffer)
}

// Write sends input to the command, as if typed.
func (e *ExecSession) Write(data []byte) (int, error) {
	return e.attached.Conn.Write(data)
}

// Resize tells the command its terminal has a new size.
func (e *ExecSession) Resize(ctx context.Context, cols, rows uint) error {
	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()

	_, err := e.docker.ExecResize(ctx, e.id, client.ExecResizeOptions{Height: rows, Width: cols})

	return classify(err, "resizing exec terminal")
}

// ExitCode returns the command's exit code. Call it after Read returned
// io.EOF.
func (e *ExecSession) ExitCode(ctx context.Context) (int, error) {
	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()

	result, err := e.docker.ExecInspect(ctx, e.id, client.ExecInspectOptions{})
	if err != nil {
		return 0, classify(err, "inspecting exec")
	}

	return result.ExitCode, nil
}

// Close ends the session. A command that is still running loses its
// terminal, which makes a shell exit.
func (e *ExecSession) Close() error {
	if err := e.attached.Conn.Close(); err != nil {
		return fmt.Errorf("closing exec connection: %w", err)
	}

	return nil
}
