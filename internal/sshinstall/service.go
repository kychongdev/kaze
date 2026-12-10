package sshinstall

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/kychongdev/kaze/internal/fleet"
	"github.com/kychongdev/kaze/internal/upgrade"
)

const (
	// runTimeout is how long one install or repair may take in all.
	runTimeout = 10 * time.Minute

	// connectWait is how long Kaze waits for a new or repaired agent to
	// connect.
	connectWait = 90 * time.Second

	// pollEvery is how often Kaze looks whether the agent connected.
	pollEvery = time.Second

	// setupTimeout is how long a setup script may run. Upgrading every
	// package of a server that was not upgraded for a while is slow.
	setupTimeout = 15 * time.Minute
)

// Step names one part of a run, as the dashboard lists them.
type Step string

// The steps, in the order they run.
const (
	StepConnect Step = "connect"
	StepCheck   Step = "check"
	StepSetup   Step = "setup"
	StepCopy    Step = "copy"
	StepEnroll  Step = "enroll"
	StepStart   Step = "start"
	StepWait    Step = "wait"
)

// Progress is one change in a run: a step started or ended.
type Progress struct {
	Step Step
	// IsDone is false when the step starts and true when it ended well.
	IsDone bool
	// Detail says what was found or done, such as the server's platform.
	Detail string
	// Output is a piece of what the setup script printed, when it is not
	// empty. It is not a change of the step, and can end mid-line.
	Output string
}

// Report receives each change of a run.
type Report func(Progress)

// Binaries hands out the agent binaries. The upgrade service is one.
type Binaries interface {
	Version() string
	Binary(goos, goarch string) (upgrade.Binary, error)
}

// Fleet makes enrollment tokens and finds servers. The fleet service is one.
type Fleet interface {
	NewEnrollmentToken(ctx context.Context, params fleet.TokenParams) (fleet.EnrollmentToken, error)
	ServerByName(ctx context.Context, name string) (fleet.Server, error)
	GetServer(ctx context.Context, id uuid.UUID) (fleet.Server, error)
}

// Agents says which agents are connected. The hub is one.
type Agents interface {
	Protocol(serverID uuid.UUID) (version int, isConnected bool)
}

// Service installs and repairs agents over SSH.
type Service struct {
	kazeURL  string
	binaries Binaries
	fleet    Fleet
	agents   Agents
	logger   *slog.Logger
	layout   Layout
	wait     time.Duration
	poll     time.Duration
	// setupLimit is how long a setup script may run.
	setupLimit time.Duration
}

// Option changes how a Service behaves.
type Option func(*Service)

// WithLayout puts the agent elsewhere on the server. Tests use it.
func WithLayout(layout Layout) Option {
	return func(s *Service) { s.layout = layout }
}

// WithWait changes how long Kaze waits for the agent to connect, and how
// often it looks. Tests use it.
func WithWait(wait, poll time.Duration) Option {
	return func(s *Service) {
		s.wait = wait
		s.poll = poll
	}
}

// WithSetupLimit changes how long a setup script may run. Tests use it.
func WithSetupLimit(limit time.Duration) Option {
	return func(s *Service) { s.setupLimit = limit }
}

// New returns a Service. kazeURL is the address agents dial, Kaze's public
// address.
func New(kazeURL string, binaries Binaries, fleet Fleet, agents Agents, logger *slog.Logger, opts ...Option) *Service {
	s := &Service{
		kazeURL:  kazeURL,
		binaries: binaries,
		fleet:    fleet,
		agents:   agents,
		logger:   logger,
		layout:   DefaultLayout,
		wait:     connectWait,
		poll:     pollEvery,

		setupLimit: setupTimeout,
	}

	for _, opt := range opts {
		opt(s)
	}

	return s
}

// Access is the SSH server and the login for one run.
type Access struct {
	Target Target
	Login  Login
	// Fingerprint is the host key fingerprint the user confirmed.
	Fingerprint string
}

// InstallParams describes a new server.
type InstallParams struct {
	Access
	GroupID    uuid.UUID
	ServerName string
	CreatedBy  *uuid.UUID
	// SetupScript, when it is not empty, runs as root before the agent is
	// installed, such as to install Docker.
	SetupScript string
}

// Install puts an agent on a server that has none, enrolls it as a new
// server of the group and waits for it to connect.
func (s *Service) Install(ctx context.Context, params InstallParams, report Report) (fleet.Server, error) {
	timeout := runTimeout
	if params.SetupScript != "" {
		timeout += s.setupWait()
	}

	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	conn, machine, err := s.connect(ctx, params.Access, report)
	if err != nil {
		return fleet.Server{}, err
	}
	defer func() { _ = conn.Close() }()

	if err := s.refuseInstall(machine, params.SetupScript != ""); err != nil {
		return fleet.Server{}, err
	}

	binary, err := s.binaryFor(machine)
	if err != nil {
		return fleet.Server{}, err
	}

	// The token is made before anything is copied, so a name that is
	// taken stops the run while nothing has changed yet.
	token, err := s.fleet.NewEnrollmentToken(ctx, fleet.TokenParams{
		GroupID:    params.GroupID,
		ServerName: params.ServerName,
		CreatedBy:  params.CreatedBy,
	})
	if err != nil {
		return fleet.Server{}, err
	}

	report(Progress{Step: StepCheck, IsDone: true, Detail: machineText(machine)})

	if params.SetupScript != "" {
		if err := s.setup(ctx, conn, params.SetupScript, report); err != nil {
			return fleet.Server{}, err
		}
	}

	if err := s.copy(ctx, conn, binary, report); err != nil {
		return fleet.Server{}, err
	}

	report(Progress{Step: StepEnroll})

	if err := conn.Enroll(ctx, s.layout, s.kazeURL, token.Token); err != nil {
		return fleet.Server{}, err
	}

	report(Progress{Step: StepEnroll, IsDone: true})
	report(Progress{Step: StepStart})

	if err := conn.InstallService(ctx, s.layout); err != nil {
		return fleet.Server{}, err
	}

	report(Progress{Step: StepStart, IsDone: true})
	report(Progress{Step: StepWait})

	server, err := s.awaitNew(ctx, token.ServerName)
	if err != nil {
		return fleet.Server{}, err
	}

	report(Progress{Step: StepWait, IsDone: true})
	s.logger.InfoContext(ctx, "agent installed over ssh", "server", server.Name, "server_id", server.ID)

	return server, nil
}

// refuseInstall says why an agent is not installed on the machine, or nil.
func (s *Service) refuseInstall(machine Machine, hasSetupScript bool) error {
	// Checked before a setup script changes anything.
	if machine.HasAgent {
		return newError(KindMachine,
			"The server already has a Kaze agent. If it is in Kaze, use Repair over SSH on its page. "+
				"Otherwise remove "+s.layout.ConfigPath+" on the server first.")
	}

	// Without a setup script, a server without Docker is refused now.
	// With one, after the script, which may install it.
	if !hasSetupScript {
		if problem := machine.readiness(); problem != "" {
			return newError(KindMachine, problem)
		}
	}

	return nil
}

// awaitNew waits for the agent of a new server to connect.
func (s *Service) awaitNew(ctx context.Context, serverName string) (fleet.Server, error) {
	return s.awaitAgent(ctx, func(ctx context.Context) (fleet.Server, bool, error) {
		server, err := s.fleet.ServerByName(ctx, serverName)
		if errors.Is(err, fleet.ErrServerNotFound) {
			return fleet.Server{}, false, nil
		}

		if err != nil {
			return fleet.Server{}, false, err
		}

		_, isConnected := s.agents.Protocol(server.ID)

		return server, isConnected, nil
	})
}

// RepairParams describes a server whose agent is to be replaced.
type RepairParams struct {
	Access
	Server fleet.Server
}

// Repair replaces the agent binary of a server Kaze knows with this Kaze's
// version and restarts it. Its config file and credential stay.
func (s *Service) Repair(ctx context.Context, params RepairParams, report Report) error {
	ctx, cancel := context.WithTimeout(ctx, runTimeout)
	defer cancel()

	conn, machine, err := s.connect(ctx, params.Access, report)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()

	// A typo in the address must not replace the agent of another server.
	if params.Server.Hostname != "" && machine.Hostname != params.Server.Hostname {
		return newError(KindMachine, fmt.Sprintf(
			"This is %s, not %s, the host name %s last reported. Check the address.",
			machine.Hostname, params.Server.Hostname, params.Server.Name))
	}

	if problem := machine.readiness(); problem != "" {
		return newError(KindMachine, problem)
	}

	if !machine.HasAgent {
		return newError(KindMachine,
			"The server has no agent config file at "+s.layout.ConfigPath+". "+
				"Remove the server from Kaze and add it again.")
	}

	binary, err := s.binaryFor(machine)
	if err != nil {
		return err
	}

	report(Progress{Step: StepCheck, IsDone: true, Detail: machineText(machine)})

	if err := s.copy(ctx, conn, binary, report); err != nil {
		return err
	}

	report(Progress{Step: StepStart})

	if err := conn.RestartService(ctx, s.layout); err != nil {
		return err
	}

	report(Progress{Step: StepStart, IsDone: true})
	report(Progress{Step: StepWait})

	version := s.binaries.Version()

	_, err = s.awaitAgent(ctx, func(ctx context.Context) (fleet.Server, bool, error) {
		server, err := s.fleet.GetServer(ctx, params.Server.ID)
		if err != nil {
			return fleet.Server{}, false, err
		}

		_, isConnected := s.agents.Protocol(server.ID)

		return server, isConnected && server.AgentVersion == version, nil
	})
	if err != nil {
		return err
	}

	report(Progress{Step: StepWait, IsDone: true})
	s.logger.InfoContext(ctx, "agent repaired over ssh", "server", params.Server.Name, "server_id", params.Server.ID)

	return nil
}

// setup runs the setup script, passing on what it prints, and checks
// again that the server can run an agent.
func (s *Service) setup(ctx context.Context, conn *Conn, script string, report Report) error {
	report(Progress{Step: StepSetup})

	// The server stops the script at its limit; Kaze waits a little longer,
	// for that to happen and be said.
	scriptCtx, cancel := context.WithTimeout(ctx, s.setupWait())
	defer cancel()

	needsReboot, err := conn.RunScript(scriptCtx, script, s.setupLimit, &reportWriter{report: report})
	if err != nil {
		return err
	}

	machine, err := conn.Inspect(ctx, s.layout)
	if err != nil {
		return err
	}

	if problem := machine.readiness(); problem != "" {
		return newError(KindMachine, "After the setup script: "+problem)
	}

	detail := "Ran as root."
	if needsReboot {
		detail = "Ran as root. The server asks for a reboot; Kaze does not reboot it, do it when it suits you."
	}

	report(Progress{Step: StepSetup, IsDone: true, Detail: detail})

	return nil
}

// setupWait is how long Kaze waits for a setup script: its limit, the
// grace before it is killed, and a little more.
func (s *Service) setupWait() time.Duration {
	return s.setupLimit + killGrace + 15*time.Second
}

// reportWriter passes what a command prints on as Progress. The SSH
// session writes stdout and stderr from two goroutines.
type reportWriter struct {
	mu     sync.Mutex
	report Report
}

func (w *reportWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()

	w.report(Progress{Step: StepSetup, Output: string(p)})

	return len(p), nil
}

// connect logs in and inspects the server, reporting both steps. Whether
// the server can run an agent is for the caller to check.
func (s *Service) connect(ctx context.Context, access Access, report Report) (*Conn, Machine, error) {
	report(Progress{Step: StepConnect})

	conn, err := Dial(ctx, access.Target, access.Login, access.Fingerprint)
	if err != nil {
		return nil, Machine{}, err
	}

	report(Progress{Step: StepConnect, IsDone: true, Detail: access.Login.User + "@" + access.Target.address()})
	report(Progress{Step: StepCheck})

	machine, err := conn.Inspect(ctx, s.layout)
	if err != nil {
		_ = conn.Close()

		return nil, Machine{}, err
	}

	return conn, machine, nil
}

func (s *Service) binaryFor(machine Machine) (upgrade.Binary, error) {
	binary, err := s.binaries.Binary(machine.OS, machine.Arch)
	if errors.Is(err, upgrade.ErrNoBinary) {
		return upgrade.Binary{}, newError(KindMachine, fmt.Sprintf(
			"Kaze has no agent for %s/%s. Its image carries one for each Linux platform; check KAZE_AGENT_DIR.",
			machine.OS, machine.Arch))
	}

	if err != nil {
		return upgrade.Binary{}, fmt.Errorf("finding agent binary: %w", err)
	}

	return binary, nil
}

func (s *Service) copy(ctx context.Context, conn *Conn, binary upgrade.Binary, report Report) error {
	report(Progress{Step: StepCopy})

	file, err := os.Open(binary.Path)
	if err != nil {
		return fmt.Errorf("opening agent binary: %w", err)
	}
	defer func() { _ = file.Close() }()

	if err := conn.PutBinary(ctx, s.layout, file, binary.SHA256); err != nil {
		return err
	}

	report(Progress{Step: StepCopy, IsDone: true, Detail: "version " + s.binaries.Version()})

	return nil
}

// awaitAgent asks check until it says the agent is there, or the wait is
// over.
func (s *Service) awaitAgent(
	ctx context.Context,
	check func(context.Context) (fleet.Server, bool, error),
) (fleet.Server, error) {
	parent := ctx

	ctx, cancel := context.WithTimeout(ctx, s.wait)
	defer cancel()

	ticker := time.NewTicker(s.poll)
	defer ticker.Stop()

	for {
		server, isThere, err := check(ctx)
		if err != nil && ctx.Err() == nil {
			return fleet.Server{}, err
		}

		if isThere {
			return server, nil
		}

		select {
		case <-ctx.Done():
			if err := parent.Err(); err != nil {
				return fleet.Server{}, err
			}

			return fleet.Server{}, newError(KindFailed,
				"The agent was installed but did not connect to Kaze within "+s.wait.String()+". "+
					"On the server, journalctl -u "+s.layout.Service+" says why. "+
					"It must be able to reach "+s.kazeURL+".")
		case <-ticker.C:
		}
	}
}

func machineText(m Machine) string {
	return fmt.Sprintf("%s, %s/%s", m.Hostname, m.OS, m.Arch)
}
