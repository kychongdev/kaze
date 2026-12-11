package agent

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/rand/v2"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/moby/moby/client"

	"github.com/kychongdev/kaze/internal/tunnel"
)

const (
	// The agent waits between connection attempts: one second after the
	// first failure, twice as long after each further one, up to a minute.
	defaultMinBackoff = time.Second
	defaultMaxBackoff = time.Minute
	backoffFactor     = 2
	// jitterShare is the part of a wait that is random. Without it every
	// agent would come back at the same moment after Kaze restarts.
	jitterShare = 0.5

	// dockerDialTimeout bounds connecting to the Docker daemon.
	dockerDialTimeout = 10 * time.Second
)

// Reasons Kaze turns an agent away for good. Trying again quickly cannot
// help, so the agent waits the longest time between attempts.
var (
	errCredentialRefused = errors.New("agent: kaze does not accept this agent's credential; " +
		"enroll the server again with `kaze agent enroll --force`")
	errOutdated     = errors.New("agent: this agent is too old for kaze; replace its binary with kaze's")
	errKazeOutdated = errors.New("agent: this agent is newer than kaze; upgrade kaze, " +
		"or replace the agent's binary with kaze's")
)

// Agent keeps this server connected to Kaze. Create one with New.
type Agent struct {
	cfg        Config
	version    string
	logger     *slog.Logger
	httpClient *http.Client
	connectURL string
	// serverURL is Kaze's address without a trailing slash.
	serverURL string
	// executable is the agent's own binary, which an upgrade replaces.
	executable string
	// gate keeps upgrades and Compose commands apart.
	gate upgradeGate
	// requestRestart ends Run with ErrRestart. Run sets it.
	requestRestart func()

	dockerNetwork string
	dockerAddress string
	// docker is for the agent's own questions to Docker.
	docker *client.Client

	minBackoff time.Duration
	maxBackoff time.Duration

	// samples holds what was measured and not yet sent to Kaze.
	samples        *sampleBuffer
	sampleInterval time.Duration
	// measureHook replaces measuring the real machine, in tests.
	measureHook func(ctx context.Context) (tunnel.MetricsSample, error)

	// projectsDir holds the files of Compose projects.
	projectsDir string
	// dockerCLI is the docker command line tool Compose commands run.
	dockerCLI    string
	projectLocks projectLocks
	// lifetime is the context of Run. A Compose command runs on it, not on
	// the context of the connection it was asked through: it must outlive
	// a lost connection and end only with the agent.
	lifetime context.Context //nolint:containedctx // set once by Run; see above
	// commands counts the Compose commands that are running.
	commands sync.WaitGroup

	// shells holds the shells kept between streams.
	shells *shellKeeper

	// rebootCommand reboots the server: systemctl reboot, or a stand-in
	// in tests.
	rebootCommand []string
}

// Option changes how an Agent behaves.
type Option func(*Agent)

// WithBackoff sets the shortest and longest wait between connection
// attempts. Tests use it so that a reconnect does not take seconds.
func WithBackoff(shortest, longest time.Duration) Option {
	return func(a *Agent) {
		a.minBackoff = shortest
		a.maxBackoff = longest
	}
}

// WithSampleInterval sets how often the agent measures its server. Tests
// use it so that they need not wait 5 seconds for a sample.
func WithSampleInterval(interval time.Duration) Option {
	return func(a *Agent) {
		a.sampleInterval = interval
	}
}

// WithDockerCLI sets the docker command line tool the agent runs for
// Compose commands. Tests use it to put a stand-in in its place.
func WithDockerCLI(path string) Option {
	return func(a *Agent) {
		a.dockerCLI = path
	}
}

// New returns an Agent for the server described by cfg. version is the
// version of this binary, which Kaze shows next to the server. It returns
// ErrInvalidConfig when cfg cannot be used.
func New(cfg Config, version string, logger *slog.Logger, opts ...Option) (*Agent, error) {
	if err := cfg.validate(); err != nil {
		return nil, err
	}

	serverURL, err := parseServerURL(cfg.ServerURL)
	if err != nil {
		return nil, err
	}

	httpClient, err := newHTTPClient(cfg.CAFile)
	if err != nil {
		return nil, err
	}

	network, address, err := cfg.dockerAddress()
	if err != nil {
		return nil, err
	}

	docker, err := newDockerClient(network, address)
	if err != nil {
		return nil, err
	}

	a := &Agent{
		docker:        docker,
		cfg:           cfg,
		version:       version,
		logger:        logger,
		httpClient:    httpClient,
		connectURL:    serverURL.String() + connectPath,
		serverURL:     serverURL.String(),
		dockerNetwork: network,
		dockerAddress: address,
		minBackoff:    defaultMinBackoff,
		maxBackoff:    defaultMaxBackoff,

		sampleInterval: defaultSampleInterval,

		projectsDir: cfg.projectsDir(),
		dockerCLI:   defaultDockerCLI,

		shells: newShellKeeper(logger),

		rebootCommand: defaultRebootCommand,
	}

	if self, err := os.Executable(); err == nil {
		if resolved, err := filepath.EvalSymlinks(self); err == nil {
			a.executable = resolved
		}
	}

	a.requestRestart = func() {}

	for _, opt := range opts {
		opt(a)
	}

	a.samples = newSampleBuffer(int(bufferedTime / a.sampleInterval))

	return a, nil
}

// Run keeps the agent connected until ctx is cancelled, and then returns
// nil. Whenever the connection is lost it connects again, waiting longer
// after each failure. After an upgrade it returns ErrRestart: call Restart.
func (a *Agent) Run(parent context.Context) error {
	ctx, stop := context.WithCancelCause(parent)
	defer stop(nil)

	a.requestRestart = func() { stop(ErrRestart) }

	err := a.run(ctx)
	if errors.Is(context.Cause(ctx), ErrRestart) {
		return ErrRestart
	}

	return err
}

func (a *Agent) run(ctx context.Context) error {
	defer a.httpClient.CloseIdleConnections()
	defer func() { _ = a.docker.Close() }()

	a.lifetime = ctx
	// When the agent stops, running commands are interrupted through
	// lifetime and get their grace period to end.
	defer a.commands.Wait()
	// Shells outlive a lost connection to Kaze, but not the agent: an
	// upgrade, which restarts it, ends them too.
	defer a.shells.closeAll()

	a.logger.InfoContext(ctx, "agent started",
		slog.String("server", a.cfg.ServerURL),
		slog.String("server_id", a.cfg.ServerID.String()),
		slog.String("version", a.version),
	)

	// A backup or restore cut short by the agent dying left containers
	// stopped; they start again before anything else.
	a.cleanUpAfterBackups(ctx)

	// The server is measured whether Kaze is reachable or not: what is
	// measured while it is not is sent once it is.
	var sampling sync.WaitGroup

	samplerCtx, stopSampler := context.WithCancel(ctx)

	sampling.Go(func() { a.runSampler(samplerCtx) })

	defer func() {
		stopSampler()
		sampling.Wait()
	}()

	failures := 0

	for {
		wasConnected, err := a.connect(ctx)
		if ctx.Err() != nil {
			a.logger.InfoContext(ctx, "agent stopped")

			return nil
		}

		if wasConnected {
			// A connection that worked means the way to Kaze is fine, so
			// the next attempt starts from the shortest wait again.
			failures = 0
		}

		wait := a.backoff(failures)
		failures++

		isFinal := errors.Is(err, errCredentialRefused) || errors.Is(err, errOutdated) || errors.Is(err, errKazeOutdated)
		if isFinal {
			wait = a.maxBackoff
		}

		a.logger.WarnContext(ctx, "not connected to kaze",
			slog.Any("error", err),
			slog.Duration("retry_in", wait.Round(time.Millisecond)),
		)

		timer := time.NewTimer(wait)

		select {
		case <-ctx.Done():
			timer.Stop()
			a.logger.InfoContext(ctx, "agent stopped")

			return nil
		case <-timer.C:
		}
	}
}

// backoff returns how long to wait after the given number of failed
// attempts in a row.
func (a *Agent) backoff(failures int) time.Duration {
	wait := a.minBackoff

	for range failures {
		wait *= backoffFactor
		if wait >= a.maxBackoff {
			wait = a.maxBackoff

			break
		}
	}

	// Jitter is not a secret, so the fast generator is the right one.
	jitter := time.Duration(rand.Float64() * jitterShare * float64(wait)) // #nosec G404 -- see above

	return wait - jitter
}

// connect opens the tunnel and serves it until it ends. wasConnected says
// whether the tunnel was up at all.
func (a *Agent) connect(ctx context.Context) (wasConnected bool, err error) {
	conn, err := a.dial(ctx)
	if err != nil {
		return false, err
	}

	// CloseNow is a no-op once the tunnel has closed the connection.
	defer func() { _ = conn.CloseNow() }()

	session, err := tunnel.NewClient(websocket.NetConn(ctx, conn, websocket.MessageBinary), a.logger)
	if err != nil {
		return false, fmt.Errorf("starting tunnel: %w", err)
	}

	a.logger.InfoContext(ctx, "connected to kaze")

	// Serve closes the session when it returns, which ends the sender.
	var sender sync.WaitGroup

	sender.Go(func() { a.sendMetrics(ctx, session) })

	err = session.Serve(ctx, a.handleStream)

	sender.Wait()

	return true, err
}

// dial makes the WebSocket connection to Kaze.
func (a *Agent) dial(ctx context.Context) (*websocket.Conn, error) {
	header := http.Header{}
	header.Set("Authorization", "Bearer "+a.cfg.Credential)
	header.Set(tunnel.HeaderProtocol, strconv.Itoa(tunnel.ProtocolVersion))
	header.Set(tunnel.HeaderAgentVersion, a.version)

	// The deadline is for the handshake only: the connection outlives it.
	dialCtx, cancel := context.WithTimeout(ctx, handshakeTimeout)
	defer cancel()

	//nolint:bodyclose // the library owns the body: it is the connection on success and closed on failure
	conn, response, err := websocket.Dial(dialCtx, a.connectURL, &websocket.DialOptions{
		HTTPClient: a.httpClient,
		HTTPHeader: header,
	})
	if err == nil {
		return conn, nil
	}

	if response == nil {
		return nil, fmt.Errorf("reaching kaze: %w", err)
	}

	switch {
	case response.StatusCode == http.StatusUnauthorized:
		return nil, errCredentialRefused
	case response.StatusCode == http.StatusUpgradeRequired && response.Header.Get(tunnel.HeaderProtocol) != "":
		kazeProtocol := response.Header.Get(tunnel.HeaderProtocol)

		reason := errOutdated
		if version, err := strconv.Atoi(kazeProtocol); err == nil && version < tunnel.ProtocolVersion {
			reason = errKazeOutdated
		}

		return nil, fmt.Errorf("%w (agent protocol %d, kaze protocol %s)", reason, tunnel.ProtocolVersion, kazeProtocol)
	default:
		// The answer may come from a proxy in between, so only its status
		// is worth repeating.
		return nil, &RefusedError{Status: response.StatusCode}
	}
}

// handleStream serves one stream Kaze opened.
func (a *Agent) handleStream(ctx context.Context, stream *tunnel.Incoming) {
	switch stream.Type {
	case tunnel.StreamDocker:
		a.serveDocker(ctx, stream)
	case tunnel.StreamTerminal:
		a.serveTerminal(ctx, stream)
	case tunnel.StreamTCP:
		a.serveTCP(ctx, stream)
	case tunnel.StreamCommand:
		a.serveCommand(ctx, stream)
	case tunnel.StreamMetrics:
		a.refuse(ctx, stream, "The agent opens metrics streams itself; Kaze does not.")
	case tunnel.StreamUpgrade:
		a.serveUpgrade(ctx, stream)
	case tunnel.StreamShell:
		a.serveShell(ctx, stream)
	case tunnel.StreamReboot:
		a.serveReboot(ctx, stream)
	case tunnel.StreamBackup:
		a.serveBackup(ctx, stream)
	case tunnel.StreamRestore:
		a.serveRestore(ctx, stream)
	default:
		a.refuse(ctx, stream, "This agent does not know this kind of stream. Upgrade the agent.")
	}
}

func (a *Agent) refuse(ctx context.Context, stream *tunnel.Incoming, reason string) {
	if err := stream.Refuse(reason); err != nil {
		a.logger.DebugContext(ctx, "refusing stream", slog.Any("error", err))
	}
}

// serveDocker connects one stream to the Docker daemon and copies bytes
// both ways until either side is done. Kaze's Docker client is on the
// other end, so the agent never looks at what goes through.
func (a *Agent) serveDocker(ctx context.Context, stream *tunnel.Incoming) {
	dialer := net.Dialer{Timeout: dockerDialTimeout}

	daemon, err := dialer.DialContext(ctx, a.dockerNetwork, a.dockerAddress)
	if err != nil {
		a.logger.WarnContext(ctx, "the docker daemon is not reachable", slog.Any("error", err))
		a.refuse(ctx, stream, "Docker is not reachable on this server. Is it running?")

		return
	}

	defer func() { _ = daemon.Close() }()

	kaze, err := stream.Accept()
	if err != nil {
		a.logger.DebugContext(ctx, "accepting docker stream", slog.Any("error", err))

		return
	}

	pipe(ctx, kaze, daemon)
}

// pipe copies bytes between two connections until one of them ends or ctx
// is cancelled, then closes both and waits for the copying to stop.
func pipe(ctx context.Context, left, right io.ReadWriteCloser) {
	closeBoth := sync.OnceFunc(func() {
		_ = left.Close()
		_ = right.Close()
	})

	stop := context.AfterFunc(ctx, closeBoth)
	defer stop()

	var copies sync.WaitGroup

	// When one direction ends the other has nothing left to wait for:
	// both ends speak HTTP, where a closed connection is a finished one.
	copies.Go(func() {
		_, _ = io.Copy(left, right)

		closeBoth()
	})
	copies.Go(func() {
		_, _ = io.Copy(right, left)

		closeBoth()
	})

	copies.Wait()
}
