// Package compose manages Docker Compose projects on servers.
//
// Kaze keeps each project's Compose file and .env file, encrypted, as
// numbered versions. Deploying a version sends both files to the server's
// agent, which writes them to the project's directory and runs docker
// compose there. What a project runs right now is read from Docker, by the
// label Compose puts on every container, so projects started by hand show
// up too: read-only, until their file is imported.
package compose

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"sort"
	"sync"
	"time"

	"github.com/kychongdev/kaze/internal/clamp"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/kychongdev/kaze/internal/docker"
	"github.com/kychongdev/kaze/internal/fleet"
	"github.com/kychongdev/kaze/internal/secret"
	"github.com/kychongdev/kaze/internal/serverjob"
	"github.com/kychongdev/kaze/internal/store"
	"github.com/kychongdev/kaze/internal/tunnel"
)

// keptVersions is how many versions of a project are kept.
const keptVersions = 20

// Labels Docker Compose puts on the containers of a project.
const (
	labelProject    = "com.docker.compose.project"
	labelService    = "com.docker.compose.service"
	labelWorkingDir = "com.docker.compose.project.working_dir"
)

// Where a version came from.
const (
	SourceDeploy   = "deploy"
	SourceRollback = "rollback"
	SourceImport   = "import"
)

// Errors returned by this package. Callers match them with errors.Is.
var (
	// ErrNotFound is returned for a project that is neither stored nor
	// running, and for a version that does not exist.
	ErrNotFound = errors.New("compose: not found")
	// ErrNotManaged is returned for an action on a project that runs on
	// the server but whose file Kaze does not have.
	ErrNotManaged = errors.New("compose: project is not managed by kaze")
	// ErrAlreadyManaged is returned when importing a project Kaze already
	// has the file of.
	ErrAlreadyManaged = errors.New("compose: project is already managed by kaze")
	// ErrInvalidName is returned for a name Compose would not accept.
	ErrInvalidName = errors.New("compose: invalid project name")
	// ErrBusy is returned while another action runs for the same project.
	ErrBusy = errors.New("compose: another action is running for this project")
	// ErrCleaning is returned while a cleanup runs on the server.
	ErrCleaning = errors.New("compose: a cleanup is running on the server")
	// ErrContainersStopped is returned while a backup or restore keeps
	// containers of the server stopped.
	ErrContainersStopped = errors.New("compose: a backup or restore keeps containers stopped")
	// ErrConnectionLost is returned when the agent went away before the
	// command ended. The command may still be running on the server.
	ErrConnectionLost = errors.New("compose: connection to the agent was lost")
)

// CommandError is returned when docker compose ran and failed.
type CommandError struct {
	Command  tunnel.CommandName
	ExitCode int32
}

func (e *CommandError) Error() string {
	return fmt.Sprintf("compose: %s exited with code %d", e.Command, e.ExitCode)
}

// Runner opens command streams to a server's agent. The hub of connected
// agents is the one in production.
type Runner interface {
	OpenCommand(ctx context.Context, serverID uuid.UUID, header tunnel.CommandHeader) (net.Conn, error)
	// Protocol returns the tunnel.ProtocolVersion of the server's agent.
	Protocol(serverID uuid.UUID) (version int, isConnected bool)
}

// ContainerLister lists the containers of a server.
type ContainerLister interface {
	ListContainers(ctx context.Context, serverID uuid.UUID, all bool) ([]docker.Container, error)
}

// LoginSource gives the registry logins of a group, in the clear.
type LoginSource interface {
	GroupCredentials(ctx context.Context, groupID uuid.UUID) ([]fleet.Credentials, error)
}

// Target is the server a project is on.
type Target struct {
	ServerID uuid.UUID
	// GroupID is the server's group, whose registry logins Compose may use.
	GroupID uuid.UUID
}

// Files are the files of one version.
type Files struct {
	Compose string
	// Env is the .env file. Empty means the project has none.
	Env string
}

// Version describes one stored version, without its files.
type Version struct {
	ID     uuid.UUID
	Number int
	Source string
	// RestoredFrom is the version a rollback copied.
	RestoredFrom   *int
	CreatedBy      *uuid.UUID
	CreatedByEmail *string
	CreatedAt      time.Time
	// DeployedAt and ExitCode say how the version's deploy ended. Both are
	// nil for an import and for a deploy that did not end.
	DeployedAt *time.Time
	ExitCode   *int
}

// Project is a Compose project on a server: one Kaze has the file of, one
// that runs there, or both.
type Project struct {
	Name string
	// IsManaged says whether Kaze has the project's file. A project that
	// was started by hand is not, until its file is imported.
	IsManaged bool
	// Current is the version deployed last; nil when not managed.
	Current *Version
	// WorkingDir is where Compose ran for the project, as its containers
	// say. For a hand-started project it is where its file is.
	WorkingDir string
	// Containers are the project's containers. When the server could not
	// be asked they are unknown and ContainersKnown is false.
	Containers      []docker.Container
	ContainersKnown bool
	// CreatedAt is when Kaze started managing the project.
	CreatedAt *time.Time
}

// Running counts the project's running containers.
func (p Project) Running() int {
	running := 0

	for _, container := range p.Containers {
		if container.State == "running" {
			running++
		}
	}

	return running
}

// Services lists the project's services, in order, as its containers name
// them.
func (p Project) Services() []string {
	seen := map[string]bool{}
	services := []string{}

	for _, container := range p.Containers {
		service := container.Labels[labelService]
		if service != "" && !seen[service] {
			seen[service] = true
			services = append(services, service)
		}
	}

	sort.Strings(services)

	return services
}

// Output is one piece of what a command printed.
type Output struct {
	// IsStderr says the text came from standard error, where Compose
	// prints its progress.
	IsStderr bool
	Text     string
}

// OutputFunc receives a command's output as it is printed. It must not
// hold up the command for long. An error from it is ignored: the command
// runs to its end whether or not anyone is watching.
type OutputFunc func(Output) error

// Service stores, deploys and lists Compose projects. Create one with New.
// It is safe for use by several goroutines.
type Service struct {
	pool       *pgxpool.Pool
	queries    *store.Queries
	sealer     *secret.Sealer
	runner     Runner
	containers ContainerLister
	logins     LoginSource
	notifier   Notifier
	jobs       *serverjob.Locks
	logger     *slog.Logger

	// wake carries the projects a hook was called for to Run.
	wake chan uuid.UUID
	// calls counts the calls of each hook, for its limit.
	calls callCounter
	// askers remembers which hooks asked for each waiting run.
	askers askers
	// notifying counts the messages about failed runs that are being sent.
	notifying sync.WaitGroup

	mu sync.Mutex
	// busy holds the projects an action runs for, by server and name. The
	// channel is closed when the action ends.
	busy map[projectKey]chan struct{}
}

// Option changes how a Service behaves.
type Option func(*Service)

// WithNotifier sets what tells alert channels that a hook's run failed.
// Without one, nobody is told.
func WithNotifier(notifier Notifier) Option {
	return func(s *Service) {
		s.notifier = notifier
	}
}

// WithJobs sets what keeps actions apart from a cleanup of the same
// server.
func WithJobs(jobs *serverjob.Locks) Option {
	return func(s *Service) {
		s.jobs = jobs
	}
}

type projectKey struct {
	serverID uuid.UUID
	name     string
}

// New returns a Service.
func New(
	pool *pgxpool.Pool,
	sealer *secret.Sealer,
	runner Runner,
	containers ContainerLister,
	logins LoginSource,
	logger *slog.Logger,
	opts ...Option,
) *Service {
	s := &Service{
		pool:       pool,
		queries:    store.New(pool),
		sealer:     sealer,
		runner:     runner,
		containers: containers,
		logins:     logins,
		logger:     logger,
		wake:       make(chan uuid.UUID, wakeQueue),
		calls:      callCounter{counts: map[uuid.UUID]callWindow{}},
		busy:       map[projectKey]chan struct{}{},
	}

	for _, opt := range opts {
		opt(s)
	}

	return s
}

// List returns the projects of a server: the ones Kaze manages and the
// ones that run there, ordered by name. When the server cannot be asked,
// the managed projects come back with their containers unknown.
func (s *Service) List(ctx context.Context, serverID uuid.UUID) ([]Project, error) {
	rows, err := s.queries.ListProjects(ctx, serverID)
	if err != nil {
		return nil, fmt.Errorf("listing projects: %w", err)
	}

	byName := map[string]*Project{}

	for _, row := range rows {
		byName[row.Project.Name] = managedProject(row)
	}

	containers, err := s.containers.ListContainers(ctx, serverID, true)

	switch {
	case errors.Is(err, docker.ErrOffline):
		// What Kaze stored is still worth showing.
	case err != nil:
		return nil, fmt.Errorf("listing containers: %w", err)
	default:
		for _, project := range byName {
			project.ContainersKnown = true
		}

		for _, container := range containers {
			name := container.Labels[labelProject]
			if name == "" {
				continue
			}

			project := byName[name]
			if project == nil {
				project = &Project{Name: name, ContainersKnown: true}
				byName[name] = project
			}

			project.Containers = append(project.Containers, container)

			if dir := container.Labels[labelWorkingDir]; dir != "" {
				project.WorkingDir = dir
			}
		}
	}

	projects := make([]Project, 0, len(byName))
	for _, project := range byName {
		sortContainers(project.Containers)
		projects = append(projects, *project)
	}

	sort.Slice(projects, func(i, j int) bool { return projects[i].Name < projects[j].Name })

	return projects, nil
}

// Get returns one project of a server. It returns ErrNotFound when Kaze
// does not manage it and nothing of it runs there.
func (s *Service) Get(ctx context.Context, serverID uuid.UUID, name string) (Project, error) {
	if !tunnel.IsProjectName(name) {
		return Project{}, ErrNotFound
	}

	projects, err := s.List(ctx, serverID)
	if err != nil {
		return Project{}, err
	}

	for _, project := range projects {
		if project.Name == name {
			return project, nil
		}
	}

	return Project{}, ErrNotFound
}

// Versions returns the stored versions of a managed project, newest first.
func (s *Service) Versions(ctx context.Context, serverID uuid.UUID, name string) ([]Version, error) {
	project, err := s.stored(ctx, serverID, name)
	if err != nil {
		return nil, err
	}

	rows, err := s.queries.ListProjectVersions(ctx, project.ID)
	if err != nil {
		return nil, fmt.Errorf("listing project versions: %w", err)
	}

	versions := make([]Version, 0, len(rows))
	for _, row := range rows {
		versions = append(versions, Version{
			ID:             row.ID,
			Number:         int(row.Version),
			Source:         row.Source,
			RestoredFrom:   intPointer(row.RestoredFrom),
			CreatedBy:      row.CreatedBy,
			CreatedByEmail: row.CreatedByEmail,
			CreatedAt:      row.CreatedAt,
			DeployedAt:     row.DeployedAt,
			ExitCode:       intPointer(row.ExitCode),
		})
	}

	return versions, nil
}

// Files returns the files of one version of a managed project, and the
// version. number 0 means the current version.
func (s *Service) Files(ctx context.Context, serverID uuid.UUID, name string, number int) (Files, Version, error) {
	project, err := s.stored(ctx, serverID, name)
	if err != nil {
		return Files{}, Version{}, err
	}

	row, err := s.version(ctx, project, number)
	if err != nil {
		return Files{}, Version{}, err
	}

	files, err := s.open(row)
	if err != nil {
		return Files{}, Version{}, err
	}

	return files, toVersion(row), nil
}

// stored returns the row of a managed project. It returns ErrNotManaged
// for a project that runs but whose file Kaze does not have, and
// ErrNotFound for one that does not exist at all.
func (s *Service) stored(ctx context.Context, serverID uuid.UUID, name string) (store.Project, error) {
	if !tunnel.IsProjectName(name) {
		return store.Project{}, ErrNotFound
	}

	project, err := s.queries.GetProjectByName(ctx, store.GetProjectByNameParams{ServerID: serverID, Name: name})
	if store.IsNotFound(err) {
		if _, getErr := s.Get(ctx, serverID, name); getErr == nil {
			return store.Project{}, ErrNotManaged
		}

		return store.Project{}, ErrNotFound
	}

	if err != nil {
		return store.Project{}, fmt.Errorf("getting project: %w", err)
	}

	return project, nil
}

// version returns a stored version of a project; number 0 is the current.
func (s *Service) version(ctx context.Context, project store.Project, number int) (store.ProjectVersion, error) {
	var (
		row store.ProjectVersion
		err error
	)

	switch {
	case number == 0 && project.CurrentVersionID == nil:
		return store.ProjectVersion{}, ErrNotFound
	case number == 0:
		row, err = s.queries.GetProjectVersionByID(ctx, *project.CurrentVersionID)
	case number < 0 || number > maxVersionNumber:
		return store.ProjectVersion{}, ErrNotFound
	default:
		row, err = s.queries.GetProjectVersion(ctx, store.GetProjectVersionParams{
			ProjectID: project.ID,
			Version:   clamp.Int32(int64(number)),
		})
	}

	if store.IsNotFound(err) {
		return store.ProjectVersion{}, ErrNotFound
	}

	if err != nil {
		return store.ProjectVersion{}, fmt.Errorf("getting project version: %w", err)
	}

	return row, nil
}

// maxVersionNumber is the largest version number that fits the column.
const maxVersionNumber = 1<<31 - 1

// open decrypts the files of a version.
func (s *Service) open(row store.ProjectVersion) (Files, error) {
	composeFile, err := s.sealer.Open(row.ComposeEnc)
	if err != nil {
		return Files{}, fmt.Errorf("opening compose file of version %d: %w", row.Version, err)
	}

	files := Files{Compose: string(composeFile)}

	if row.EnvEnc != nil {
		env, err := s.sealer.Open(row.EnvEnc)
		if err != nil {
			return Files{}, fmt.Errorf("opening env file of version %d: %w", row.Version, err)
		}

		files.Env = string(env)
	}

	return files, nil
}

// seal encrypts the files of a version.
func (s *Service) seal(files Files) (composeEnc, envEnc []byte, err error) {
	composeEnc, err = s.sealer.Seal([]byte(files.Compose))
	if err != nil {
		return nil, nil, fmt.Errorf("sealing compose file: %w", err)
	}

	if files.Env == "" {
		return composeEnc, nil, nil
	}

	envEnc, err = s.sealer.Seal([]byte(files.Env))
	if err != nil {
		return nil, nil, fmt.Errorf("sealing env file: %w", err)
	}

	return composeEnc, envEnc, nil
}

// lock marks a project busy for the length of one action. It returns
// ErrBusy when another action runs for it, ErrCleaning while a cleanup
// runs on the server, and ErrContainersStopped while a backup or restore
// keeps containers of the server stopped.
func (s *Service) lock(serverID uuid.UUID, name string) (unlock func(), err error) {
	unlockProject, err := s.lockProject(serverID, name)
	if err != nil {
		return nil, err
	}

	done, isStarted := s.jobs.Start(serverID)
	if !isStarted {
		unlockProject()

		if s.jobs.HeldBy(serverID) == serverjob.Stopping {
			return nil, ErrContainersStopped
		}

		return nil, ErrCleaning
	}

	return func() {
		done()
		unlockProject()
	}, nil
}

func (s *Service) lockProject(serverID uuid.UUID, name string) (unlock func(), err error) {
	key := projectKey{serverID: serverID, name: name}

	s.mu.Lock()
	defer s.mu.Unlock()

	if _, isBusy := s.busy[key]; isBusy {
		return nil, ErrBusy
	}

	released := make(chan struct{})
	s.busy[key] = released

	return func() {
		s.mu.Lock()
		delete(s.busy, key)
		s.mu.Unlock()
		close(released)
	}, nil
}

// waitLock marks a project busy as lock does, waiting for an action that
// runs for it, and a cleanup of the server, to end first. It returns
// ctx's error when ctx ends first.
func (s *Service) waitLock(ctx context.Context, serverID uuid.UUID, name string) (unlock func(), err error) {
	key := projectKey{serverID: serverID, name: name}

	for {
		unlockProject, err := s.lockProject(serverID, name)
		if err == nil {
			done, err := s.jobs.WaitStart(ctx, serverID)
			if err != nil {
				unlockProject()

				return nil, err
			}

			return func() {
				done()
				unlockProject()
			}, nil
		}

		s.mu.Lock()
		released, isBusy := s.busy[key]
		s.mu.Unlock()

		if !isBusy {
			continue
		}

		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-released:
		}
	}
}

func managedProject(row store.ListProjectsRow) *Project {
	createdAt := row.Project.CreatedAt
	project := &Project{Name: row.Project.Name, IsManaged: true, CreatedAt: &createdAt}

	if row.Project.CurrentVersionID != nil && row.CurrentVersion != nil {
		project.Current = &Version{
			ID:         *row.Project.CurrentVersionID,
			Number:     int(*row.CurrentVersion),
			Source:     derefString(row.CurrentSource),
			CreatedAt:  derefTime(row.CurrentCreatedAt),
			DeployedAt: row.CurrentDeployedAt,
			ExitCode:   intPointer(row.CurrentExitCode),
		}
	}

	return project
}

func toVersion(row store.ProjectVersion) Version {
	return Version{
		ID:           row.ID,
		Number:       int(row.Version),
		Source:       row.Source,
		RestoredFrom: intPointer(row.RestoredFrom),
		CreatedBy:    row.CreatedBy,
		CreatedAt:    row.CreatedAt,
		DeployedAt:   row.DeployedAt,
		ExitCode:     intPointer(row.ExitCode),
	}
}

func sortContainers(containers []docker.Container) {
	sort.Slice(containers, func(i, j int) bool { return containers[i].Name < containers[j].Name })
}

func intPointer(value *int32) *int {
	if value == nil {
		return nil
	}

	converted := int(*value)

	return &converted
}

func derefString(value *string) string {
	if value == nil {
		return ""
	}

	return *value
}

func derefTime(value *time.Time) time.Time {
	if value == nil {
		return time.Time{}
	}

	return *value
}
