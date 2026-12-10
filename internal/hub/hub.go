// Package hub keeps the live tunnel of every connected agent and reaches
// the Docker daemon of a server through it.
//
// Which agents are connected is known only here, in memory. That is why
// Kaze runs as a single instance: a second one would not know about the
// agents connected to the first.
package hub

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/moby/moby/client"

	"github.com/kychongdev/kaze/internal/docker"
	"github.com/kychongdev/kaze/internal/tunnel"
)

// tunnelHost is the address the Docker client is given for a server behind
// a tunnel. Nothing is ever dialled there: every connection is a tunnel
// stream. The unix scheme keeps the client from using an HTTP proxy.
const tunnelHost = "unix:///kaze/agent-tunnel"

// Status says whether a server can be reached.
type Status int

// The states of a server. The zero value is not a valid state.
const (
	StatusUnknown Status = iota
	// StatusOnline means the server's agent is connected.
	StatusOnline
	// StatusOffline means no agent is connected.
	StatusOffline
	// StatusOutdated means the agent tried to connect but speaks a
	// protocol version Kaze does not, so it must be replaced first.
	StatusOutdated
)

// ErrShutdown is returned by Serve after Close.
var ErrShutdown = errors.New("hub: shutting down")

// Hub is the set of connected agents. Create one with New. It is safe for
// use by several goroutines.
type Hub struct {
	logger *slog.Logger

	// metrics, when set, is given the metrics streams agents open.
	metrics MetricsFunc

	// local serves one server without an agent, in development.
	local   docker.Connector
	localID uuid.UUID

	mu       sync.Mutex
	isClosed bool
	// sessions holds the one live session of each connected server.
	sessions map[uuid.UUID]*session
	// outdated remembers servers whose agent was turned away for its
	// protocol version, until an agent of theirs connects properly.
	outdated map[uuid.UUID]bool
	// serving counts the Serve calls that have not returned.
	serving sync.WaitGroup
}

// session is one connected agent.
type session struct {
	tunnel *tunnel.Session
	docker *client.Client
	// protocol is the tunnel.ProtocolVersion the agent speaks.
	protocol int
	// connectedAt is when this connection of the agent began.
	connectedAt time.Time
	// hasMetrics is true while a metrics stream of this agent is served.
	hasMetrics atomic.Bool
}

// The compiler checks that a Hub can be used as a docker.Connector.
var _ docker.Connector = (*Hub)(nil)

// Option changes how a Hub behaves.
type Option func(*Hub)

// WithLocal makes the hub reach one server through connector instead of an
// agent. It exists for development, where Kaze controls the Docker daemon
// of its own machine directly.
func WithLocal(serverID uuid.UUID, connector docker.Connector) Option {
	return func(h *Hub) {
		h.local = connector
		h.localID = serverID
	}
}

// ReasonOneMetricsStream is what an agent is told that opens a second
// metrics stream while its first is still open.
const ReasonOneMetricsStream = "This agent already has a metrics stream open."

// MetricsFunc reads the samples an agent sends on its metrics stream until
// the stream ends. A nil return means the agent ended it.
type MetricsFunc func(ctx context.Context, serverID uuid.UUID, stream net.Conn) error

// WithMetrics hands the metrics streams agents open to ingest. Without it
// they are refused, and the agents stop asking until they reconnect.
func WithMetrics(ingest MetricsFunc) Option {
	return func(h *Hub) {
		h.metrics = ingest
	}
}

// New returns a Hub with no agents connected.
func New(logger *slog.Logger, opts ...Option) *Hub {
	h := &Hub{
		logger:   logger,
		sessions: map[uuid.UUID]*session{},
		outdated: map[uuid.UUID]bool{},
	}

	for _, opt := range opts {
		opt(h)
	}

	return h
}

// Serve runs the tunnel of one server over conn and returns when it ends:
// the agent went away, another connection of the same server took over,
// Disconnect or Close was called, or ctx was cancelled. The hub owns conn
// from here on and closes it.
//
// A server has one session. A new connection replaces the old one, so an
// agent that reconnects after a network break is never locked out by its
// own dead connection.
//
// protocol is the tunnel.ProtocolVersion the agent speaks; Protocol
// reports it while the session lasts.
//
// onReady, if not nil, is called once the server can be reached. Its
// context ends with the session, and Serve waits for it before returning.
func (h *Hub) Serve(
	ctx context.Context,
	serverID uuid.UUID,
	protocol int,
	conn io.ReadWriteCloser,
	onReady func(ctx context.Context),
) error {
	current, err := h.attach(serverID, protocol, conn)
	if err != nil {
		return err
	}
	defer h.serving.Done()

	ctx, cancel := context.WithCancel(ctx)

	var ready sync.WaitGroup

	if onReady != nil {
		ready.Go(func() { onReady(ctx) })
	}

	err = current.tunnel.Serve(ctx, func(streamCtx context.Context, stream *tunnel.Incoming) {
		h.serveAgentStream(streamCtx, serverID, current, stream)
	})

	// The server counts as offline from this moment, not from when the
	// last bit of clean-up is done.
	h.detach(serverID, current)
	cancel()
	ready.Wait()

	return err
}

// serveAgentStream serves a stream the agent opened. Agents open only
// metrics streams.
func (h *Hub) serveAgentStream(ctx context.Context, serverID uuid.UUID, current *session, stream *tunnel.Incoming) {
	if stream.Type != tunnel.StreamMetrics || h.metrics == nil {
		_ = stream.Refuse("Kaze does not accept " + stream.Type.String() + " streams from agents.")

		return
	}

	// An agent needs one metrics stream. More of them are an agent that is
	// broken or was broken into, and each would cost memory here.
	if !current.hasMetrics.CompareAndSwap(false, true) {
		_ = stream.Refuse(ReasonOneMetricsStream)

		return
	}

	defer current.hasMetrics.Store(false)

	conn, err := stream.Accept()
	if err != nil {
		return
	}

	err = h.metrics(ctx, serverID, conn)
	if err != nil && ctx.Err() == nil {
		// The agent sent something that is not a sample. It will open the
		// stream again after a while; the rest of the tunnel is fine.
		h.logger.WarnContext(ctx, "metrics stream of an agent ended",
			slog.String("server_id", serverID.String()), slog.Any("error", err))
	}
}

// attach registers a new session for the server and ends the one it
// replaces.
func (h *Hub) attach(serverID uuid.UUID, protocol int, conn io.ReadWriteCloser) (*session, error) {
	tunnelSession, err := tunnel.NewServer(conn, h.logger)
	if err != nil {
		_ = conn.Close()

		return nil, fmt.Errorf("serving agent of server %s: %w", serverID, err)
	}

	dockerClient, err := newDockerClient(tunnelSession)
	if err != nil {
		_ = tunnelSession.Close()

		return nil, err
	}

	current := &session{tunnel: tunnelSession, docker: dockerClient, protocol: protocol, connectedAt: time.Now()}

	h.mu.Lock()

	if h.isClosed {
		h.mu.Unlock()
		current.close()

		return nil, ErrShutdown
	}

	previous := h.sessions[serverID]
	h.sessions[serverID] = current
	delete(h.outdated, serverID)
	h.serving.Add(1)
	h.mu.Unlock()

	if previous != nil {
		h.logger.Info("agent session replaced by a new connection", slog.String("server_id", serverID.String()))
		previous.close()
	}

	return current, nil
}

// detach forgets a session that has ended, unless a newer one has already
// taken its place.
func (h *Hub) detach(serverID uuid.UUID, ended *session) {
	h.mu.Lock()

	if h.sessions[serverID] == ended {
		delete(h.sessions, serverID)
	}

	h.mu.Unlock()

	ended.close()
}

// Client implements docker.Connector: it returns the Docker client that
// talks to the server through its agent. It returns docker.ErrOffline when
// no agent of the server is connected.
func (h *Hub) Client(ctx context.Context, serverID uuid.UUID) (*client.Client, error) {
	h.mu.Lock()
	current := h.sessions[serverID]
	h.mu.Unlock()

	if current != nil {
		return current.docker, nil
	}

	if h.local != nil && serverID == h.localID {
		return h.local.Client(ctx, serverID)
	}

	return nil, docker.ErrOffline
}

// ErrNoAgent is returned by OpenTerminal, OpenTCP and OpenCommand for the
// development server, which Kaze reaches without an agent.
var ErrNoAgent = errors.New("hub: this server has no agent")

// OpenTerminal starts a shell on the server itself and returns the stream
// that carries it, as terminal frames (see tunnel.ReadFrame). The caller
// closes the stream, which ends the shell.
//
// It returns docker.ErrOffline when no agent of the server is connected,
// ErrNoAgent for the development server, and a *tunnel.RefusedError when
// the agent will not open a shell, with the agent's reason.
func (h *Hub) OpenTerminal(ctx context.Context, serverID uuid.UUID, size tunnel.TerminalHeader) (net.Conn, error) {
	return h.open(ctx, serverID, tunnel.StreamTerminal, size)
}

// OpenTCP connects to a port of a container on the server and returns the
// connection. The agent finds the container's address itself.
//
// The errors are those of OpenTerminal. A *tunnel.RefusedError says why the
// port could not be reached: no such container, not running, nothing
// listening.
func (h *Hub) OpenTCP(ctx context.Context, serverID uuid.UUID, target tunnel.TCPHeader) (net.Conn, error) {
	return h.open(ctx, serverID, tunnel.StreamTCP, target)
}

// OpenCommand starts one Compose command on the server and returns the
// stream that carries it. The caller sends the files the header lists and
// reads the output (see tunnel.ReadOutput).
//
// The errors are those of OpenTerminal. A *tunnel.RefusedError says why
// the agent will not run the command: Compose is not installed, another
// command runs for the project, or the agent is too old.
func (h *Hub) OpenCommand(ctx context.Context, serverID uuid.UUID, header tunnel.CommandHeader) (net.Conn, error) {
	return h.open(ctx, serverID, tunnel.StreamCommand, header)
}

// OpenUpgrade asks the agent to replace itself with the version the header
// names. The agent answers on the stream once the new binary is in place
// (see tunnel.ReadUpgradeResult), then restarts.
//
// The errors are those of OpenTerminal.
func (h *Hub) OpenUpgrade(ctx context.Context, serverID uuid.UUID, header tunnel.UpgradeHeader) (net.Conn, error) {
	return h.open(ctx, serverID, tunnel.StreamUpgrade, header)
}

// OpenShell opens a shell stream: it opens, attaches to, ends or lists the
// shells the agent keeps (see tunnel.ShellHeader). Only an agent of
// tunnel.ProtocolKeepsShells or later serves it; check Protocol first.
//
// The errors are those of OpenTerminal.
func (h *Hub) OpenShell(ctx context.Context, serverID uuid.UUID, header tunnel.ShellHeader) (net.Conn, error) {
	return h.open(ctx, serverID, tunnel.StreamShell, header)
}

// OpenReboot asks the agent to reboot its server. The agent answers on
// the stream once the reboot is under way (see tunnel.ReadRebootResult).
// Only an agent of tunnel.ProtocolReboots or later serves it; check
// Protocol first.
//
// The errors are those of OpenTerminal.
func (h *Hub) OpenReboot(ctx context.Context, serverID uuid.UUID) (net.Conn, error) {
	return h.open(ctx, serverID, tunnel.StreamReboot, nil)
}

// OpenBackup asks the agent to copy volumes to storage. The agent answers
// on the stream once every volume is done (see tunnel.ReadBackupResult);
// closing the stream before that cancels the backup. Only an agent of
// tunnel.ProtocolBackups or later serves it; check Protocol first.
//
// The header holds storage keys: it must not be logged. The errors are
// those of OpenTerminal.
func (h *Hub) OpenBackup(ctx context.Context, serverID uuid.UUID, header tunnel.BackupHeader) (net.Conn, error) {
	return h.open(ctx, serverID, tunnel.StreamBackup, header)
}

// OpenRestore asks the agent to copy a backup into a volume. The agent
// answers on the stream once it is done (see tunnel.ReadRestoreResult).
// Only an agent of tunnel.ProtocolBackups or later serves it; check
// Protocol first.
//
// The header holds storage keys and the backup's key: it must not be
// logged. The errors are those of OpenTerminal.
func (h *Hub) OpenRestore(ctx context.Context, serverID uuid.UUID, header tunnel.RestoreHeader) (net.Conn, error) {
	return h.open(ctx, serverID, tunnel.StreamRestore, header)
}

// open starts a stream that only an agent can serve.
func (h *Hub) open(ctx context.Context, serverID uuid.UUID, kind tunnel.StreamType, header any) (net.Conn, error) {
	h.mu.Lock()
	current := h.sessions[serverID]
	h.mu.Unlock()

	if current == nil {
		if h.local != nil && serverID == h.localID {
			return nil, ErrNoAgent
		}

		return nil, docker.ErrOffline
	}

	stream, err := current.tunnel.Open(ctx, kind, header)
	if err != nil {
		if errors.Is(err, tunnel.ErrClosed) {
			// The agent went away between the lookup and the open.
			return nil, docker.ErrOffline
		}

		return nil, fmt.Errorf("opening %s stream to server %s: %w", kind, serverID, err)
	}

	return stream, nil
}

// Status reports whether a server can be reached right now.
func (h *Hub) Status(serverID uuid.UUID) Status {
	h.mu.Lock()
	defer h.mu.Unlock()

	switch {
	case h.sessions[serverID] != nil:
		return StatusOnline
	case h.local != nil && serverID == h.localID:
		return StatusOnline
	case h.outdated[serverID]:
		return StatusOutdated
	default:
		return StatusOffline
	}
}

// Protocol returns the tunnel.ProtocolVersion the server's agent speaks, so
// a feature that needs a newer one can keep the old behaviour with an older
// agent. isConnected is false when no agent of the server is connected,
// the development server's included.
func (h *Hub) Protocol(serverID uuid.UUID) (version int, isConnected bool) {
	h.mu.Lock()
	defer h.mu.Unlock()

	current := h.sessions[serverID]
	if current == nil {
		return 0, false
	}

	return current.protocol, true
}

// ConnectedSince returns when the current connection of the server's agent
// began. A new time means the agent connected again, such as after a
// reboot. isConnected is false when no agent of the server is connected.
func (h *Hub) ConnectedSince(serverID uuid.UUID) (since time.Time, isConnected bool) {
	h.mu.Lock()
	defer h.mu.Unlock()

	current := h.sessions[serverID]
	if current == nil {
		return time.Time{}, false
	}

	return current.connectedAt, true
}

// MarkOutdated records that the server's agent was turned away because it
// speaks a protocol version Kaze does not.
func (h *Hub) MarkOutdated(serverID uuid.UUID) {
	h.mu.Lock()
	defer h.mu.Unlock()

	if h.sessions[serverID] == nil {
		h.outdated[serverID] = true
	}
}

// Disconnect ends the session of a server, if it has one, and forgets what
// the hub knew about it. It is called when a server is removed or its
// credential is taken away.
func (h *Hub) Disconnect(serverID uuid.UUID) {
	h.mu.Lock()
	current := h.sessions[serverID]
	delete(h.sessions, serverID)
	delete(h.outdated, serverID)
	h.mu.Unlock()

	if current != nil {
		current.close()
	}
}

// Close ends every session, refuses new ones and waits until all Serve
// calls have returned.
func (h *Hub) Close() {
	h.mu.Lock()
	h.isClosed = true

	sessions := make([]*session, 0, len(h.sessions))
	for _, current := range h.sessions {
		sessions = append(sessions, current)
	}

	h.mu.Unlock()

	for _, current := range sessions {
		current.close()
	}

	h.serving.Wait()
}

func (s *session) close() {
	// Closing the tunnel ends every stream, so the Docker client's
	// connections are gone as well; closing it only frees its bookkeeping.
	_ = s.tunnel.Close()
	_ = s.docker.Close()
}

// newDockerClient returns a Docker client whose every connection is a
// docker stream of the tunnel. The agent on the other end pipes each stream
// to the Docker socket of its server.
func newDockerClient(session *tunnel.Session) (*client.Client, error) {
	dial := func(ctx context.Context, _, _ string) (net.Conn, error) {
		conn, err := session.Open(ctx, tunnel.StreamDocker, nil)
		if err != nil {
			// The Docker client recognises a failed dial by this shape and
			// reports "the daemon did not answer" instead of an internal
			// error.
			return nil, &net.OpError{Op: "dial", Net: "unix", Err: err}
		}

		return conn, nil
	}

	// The order matters: WithHost installs its own dialer, which
	// WithDialContext then replaces.
	dockerClient, err := client.New(client.WithHost(tunnelHost), client.WithDialContext(dial))
	if err != nil {
		return nil, fmt.Errorf("creating docker client for tunnel: %w", err)
	}

	return dockerClient, nil
}
