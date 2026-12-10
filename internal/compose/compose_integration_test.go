//go:build integration

package compose

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kychongdev/kaze/internal/docker"
	"github.com/kychongdev/kaze/internal/fleet"
	"github.com/kychongdev/kaze/internal/secret"
	"github.com/kychongdev/kaze/internal/store"
	"github.com/kychongdev/kaze/internal/testdb"
	"github.com/kychongdev/kaze/internal/tunnel"
)

// database is the PostgreSQL container shared by the tests of this package.
var database *testdb.Server

func TestMain(m *testing.M) {
	os.Exit(runTests(m))
}

func runTests(m *testing.M) int {
	server, err := testdb.Start(context.Background())
	if err != nil {
		fmt.Fprintln(os.Stderr, "starting test database:", err)

		return 1
	}

	defer func() {
		if err := server.Stop(); err != nil {
			fmt.Fprintln(os.Stderr, "stopping test database:", err)
		}
	}()

	database = server

	return m.Run()
}

// received is one command the fake agent got.
type received struct {
	header tunnel.CommandHeader
	files  map[string]string
}

// fakeAgent stands in for the agents of servers. It records each command,
// prints a line and exits with the code set for the command; a command
// set to hang waits until release is closed and then ends without an
// exit frame, as when the connection is lost.
type fakeAgent struct {
	mu       sync.Mutex
	commands []received
	codes    map[tunnel.CommandName]int32
	hang     chan struct{}
	release  chan struct{}
	refusal  error
	// protocol is the version the agent speaks. From
	// tunnel.ProtocolKeepsShells on it says when the files are written.
	protocol int
	// cannotWrite makes it fail to write the files, as on a full disk.
	cannotWrite bool
}

func newFakeAgent() *fakeAgent {
	return &fakeAgent{codes: map[tunnel.CommandName]int32{}, protocol: tunnel.ProtocolVersion}
}

func (a *fakeAgent) Protocol(uuid.UUID) (int, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()

	return a.protocol, true
}

func (a *fakeAgent) OpenCommand(_ context.Context, _ uuid.UUID, header tunnel.CommandHeader) (net.Conn, error) {
	if a.refusal != nil {
		return nil, a.refusal
	}

	if err := header.Validate(); err != nil {
		return nil, err
	}

	kaze, agent := net.Pipe()

	go a.serve(agent, header)

	return kaze, nil
}

func (a *fakeAgent) serve(conn net.Conn, header tunnel.CommandHeader) {
	defer func() { _ = conn.Close() }()

	files := map[string]string{}

	for _, file := range header.Files {
		content := make([]byte, file.Size)
		if _, err := io.ReadFull(conn, content); err != nil {
			return
		}

		files[file.Name] = string(content)
	}

	a.mu.Lock()
	a.commands = append(a.commands, received{header: header, files: files})
	code := a.codes[header.Name]
	hang, release := a.hang, a.release
	saysInstalled := a.protocol >= tunnel.ProtocolKeepsShells && header.Name != tunnel.CommandComposeDown
	cannotWrite := a.cannotWrite
	a.mu.Unlock()

	if cannotWrite {
		_ = tunnel.WriteOutput(conn, tunnel.OutputStderr, []byte("kaze-agent: the project's files could not be written\n"))
		_ = tunnel.WriteOutputExit(conn, -1)

		return
	}

	if saysInstalled {
		_ = tunnel.WriteOutputInstalled(conn)
	}

	_ = tunnel.WriteOutput(conn, tunnel.OutputStderr, []byte("running "+string(header.Name)+"\n"))

	if hang != nil {
		close(hang)
		<-release

		return
	}

	_ = tunnel.WriteOutputExit(conn, code)
}

func (a *fakeAgent) received() []received {
	a.mu.Lock()
	defer a.mu.Unlock()

	return append([]received(nil), a.commands...)
}

// fakeDocker lists the containers set for it.
type fakeDocker struct {
	mu         sync.Mutex
	containers []docker.Container
	err        error
}

func (d *fakeDocker) ListContainers(context.Context, uuid.UUID, bool) ([]docker.Container, error) {
	d.mu.Lock()
	defer d.mu.Unlock()

	return d.containers, d.err
}

// fakeLogins has one login for every group.
type fakeLogins struct{}

func (fakeLogins) GroupCredentials(context.Context, uuid.UUID) ([]fleet.Credentials, error) {
	return []fleet.Credentials{{Host: "ghcr.io", Username: "ann", Password: "s3cret"}}, nil
}

type fixture struct {
	pool    *pgxpool.Pool
	service *Service
	agent   *fakeAgent
	docker  *fakeDocker
	target  Target
	user    uuid.UUID
}

func newFixture(t *testing.T) *fixture {
	t.Helper()

	pool := database.NewPool(t)
	queries := store.New(pool)

	group, err := queries.CreateGroup(t.Context(), store.CreateGroupParams{ID: uuid.New(), Name: "g-" + uuid.NewString()})
	require.NoError(t, err)

	server, err := queries.CreateServer(t.Context(), store.CreateServerParams{
		ID: uuid.New(), GroupID: group.ID, Name: "s-" + uuid.NewString(),
	})
	require.NoError(t, err)

	user, err := queries.CreateUser(t.Context(), store.CreateUserParams{
		ID: uuid.New(), Email: "ann-" + uuid.NewString() + "@example.com", Name: "Ann",
	})
	require.NoError(t, err)

	sealer, err := secret.NewSealer(bytes.Repeat([]byte{7}, secret.KeySize))
	require.NoError(t, err)

	agent := newFakeAgent()
	fakeDockerAPI := &fakeDocker{}

	return &fixture{
		pool:    pool,
		service: New(pool, sealer, agent, fakeDockerAPI, fakeLogins{}, slog.New(slog.DiscardHandler)),
		agent:   agent,
		docker:  fakeDockerAPI,
		target:  Target{ServerID: server.ID, GroupID: group.ID},
		user:    user.ID,
	}
}

// collect gathers a command's output.
type collect struct {
	mu   sync.Mutex
	text strings.Builder
}

func (c *collect) add(output Output) error {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.text.WriteString(output.Text)

	return nil
}

func (c *collect) String() string {
	c.mu.Lock()
	defer c.mu.Unlock()

	return c.text.String()
}

func ignore(Output) error { return nil }

const (
	shopV1 = "services:\n  web:\n    image: nginx:1.27\n"
	shopV2 = "services:\n  web:\n    image: nginx:1.29\n"
)

func TestDeploy_CreatesTheProjectAndItsFirstVersion(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	output := &collect{}

	version, err := f.service.Deploy(t.Context(), f.target, "shop", Files{Compose: shopV1, Env: "TAG=1\n"}, &f.user, output.add)
	require.NoError(t, err)

	assert.Equal(t, 1, version.Number)
	assert.Equal(t, SourceDeploy, version.Source)
	require.NotNil(t, version.ExitCode)
	assert.Equal(t, 0, *version.ExitCode)
	assert.NotNil(t, version.DeployedAt)
	assert.Equal(t, "running compose_up\n", output.String())

	commands := f.agent.received()
	require.Len(t, commands, 1)
	assert.Equal(t, tunnel.CommandComposeUp, commands[0].header.Name)
	assert.Equal(t, "shop", commands[0].header.Project)
	assert.Equal(t, map[string]string{tunnel.FileCompose: shopV1, tunnel.FileEnv: "TAG=1\n"}, commands[0].files)
	assert.Equal(t, []tunnel.RegistryLogin{{Host: "ghcr.io", Username: "ann", Password: "s3cret"}}, commands[0].header.Logins)

	// The files are stored encrypted, and come back as they were sent.
	var composeEnc []byte

	err = f.pool.QueryRow(t.Context(), "SELECT compose_enc FROM project_versions WHERE id = $1", version.ID).Scan(&composeEnc)
	require.NoError(t, err)
	assert.NotContains(t, string(composeEnc), "nginx")

	files, current, err := f.service.Files(t.Context(), f.target.ServerID, "shop", 0)
	require.NoError(t, err)
	assert.Equal(t, Files{Compose: shopV1, Env: "TAG=1\n"}, files)
	assert.Equal(t, 1, current.Number)

	project, err := f.service.Get(t.Context(), f.target.ServerID, "shop")
	require.NoError(t, err)
	assert.True(t, project.IsManaged)
	require.NotNil(t, project.Current)
	assert.Equal(t, 1, project.Current.Number)
}

func TestDeploy_FailureIsRecorded(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	f.agent.codes[tunnel.CommandComposeUp] = 3

	version, err := f.service.Deploy(t.Context(), f.target, "shop", Files{Compose: shopV1}, &f.user, ignore)

	failed, isFailed := err.(*CommandError) //nolint:errorlint // returned unwrapped
	require.True(t, isFailed, "got %v", err)
	assert.Equal(t, int32(3), failed.ExitCode)

	// The version is current all the same: the server has its files.
	require.NotNil(t, version.ExitCode)
	assert.Equal(t, 3, *version.ExitCode)

	project, err := f.service.Get(t.Context(), f.target.ServerID, "shop")
	require.NoError(t, err)
	assert.Equal(t, 3, *project.Current.ExitCode)
}

func TestDeploy_FilesThatCouldNotBeWrittenChangeNothing(t *testing.T) {
	t.Parallel()

	f := newFixture(t)

	_, err := f.service.Deploy(t.Context(), f.target, "shop", Files{Compose: shopV1}, &f.user, ignore)
	require.NoError(t, err)

	// The agent got the files but could not write them, as on a full
	// disk: the server still has version 1.
	f.agent.cannotWrite = true

	_, err = f.service.Deploy(t.Context(), f.target, "shop", Files{Compose: shopV2}, &f.user, ignore)
	require.Error(t, err)

	project, err := f.service.Get(t.Context(), f.target.ServerID, "shop")
	require.NoError(t, err)
	assert.Equal(t, 1, project.Current.Number, "what the server has is still version 1")

	// An agent too old to say when the files are written: they count as
	// written once sent, as before.
	f.agent.protocol = 1

	_, err = f.service.Deploy(t.Context(), f.target, "shop", Files{Compose: shopV2}, &f.user, ignore)
	require.Error(t, err)

	project, err = f.service.Get(t.Context(), f.target.ServerID, "shop")
	require.NoError(t, err)
	assert.Equal(t, 3, project.Current.Number)
}

func TestDeploy_LostConnectionLeavesTheVersionUnfinished(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	f.agent.hang = make(chan struct{})
	f.agent.release = make(chan struct{})
	close(f.agent.release)

	version, err := f.service.Deploy(t.Context(), f.target, "shop", Files{Compose: shopV1}, &f.user, ignore)
	require.ErrorIs(t, err, ErrConnectionLost)
	assert.Equal(t, 1, version.Number)
	assert.Nil(t, version.DeployedAt)
	assert.Nil(t, version.ExitCode)
}

func TestDeploy_ThatNeverReachedTheServerChangesNothing(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	refusal := &tunnel.RefusedError{Reason: "Docker Compose is not installed on this server."}

	// A first deploy the agent refuses leaves no project behind: there
	// would be nothing in it.
	f.agent.refusal = refusal

	_, err := f.service.Deploy(t.Context(), f.target, "shop", Files{Compose: shopV1}, &f.user, ignore)

	_, isRefused := err.(*tunnel.RefusedError) //nolint:errorlint // returned unwrapped
	require.True(t, isRefused, "got %v", err)

	_, err = f.service.Get(t.Context(), f.target.ServerID, "shop")
	require.ErrorIs(t, err, ErrNotFound)

	// A project that is deployed, and then a deploy the agent refuses: the
	// server still has the first version, so that is still the current one.
	f.agent.refusal = nil

	_, err = f.service.Deploy(t.Context(), f.target, "shop", Files{Compose: shopV1, Env: "A=1"}, &f.user, ignore)
	require.NoError(t, err)

	f.agent.refusal = refusal

	_, err = f.service.Deploy(t.Context(), f.target, "shop", Files{Compose: shopV2}, &f.user, ignore)
	require.Error(t, err)

	project, err := f.service.Get(t.Context(), f.target.ServerID, "shop")
	require.NoError(t, err)
	require.NotNil(t, project.Current)
	assert.Equal(t, 1, project.Current.Number, "what the server has is still version 1")

	files, _, err := f.service.Files(t.Context(), f.target.ServerID, "shop", 0)
	require.NoError(t, err)
	assert.Equal(t, Files{Compose: shopV1, Env: "A=1"}, files, "pull and restart keep using what the server has")

	// The attempt stays in the history, as a version that was not deployed.
	versions, err := f.service.Versions(t.Context(), f.target.ServerID, "shop")
	require.NoError(t, err)
	require.Len(t, versions, 2)
	assert.Equal(t, 2, versions[0].Number)
	assert.Nil(t, versions[0].DeployedAt)

	// The next deploy that works is version 3 and the current one.
	f.agent.refusal = nil

	third, err := f.service.Deploy(t.Context(), f.target, "shop", Files{Compose: shopV2}, &f.user, ignore)
	require.NoError(t, err)
	assert.Equal(t, 3, third.Number)

	project, err = f.service.Get(t.Context(), f.target.ServerID, "shop")
	require.NoError(t, err)
	assert.Equal(t, 3, project.Current.Number)
}

func TestDeploy_ChecksBeforeSaving(t *testing.T) {
	t.Parallel()

	f := newFixture(t)

	_, err := f.service.Deploy(t.Context(), f.target, "Shop", Files{Compose: shopV1}, &f.user, ignore)
	require.ErrorIs(t, err, ErrInvalidName)

	_, err = f.service.Deploy(t.Context(), f.target, "shop", Files{Compose: "services:\n  api:\n    build: .\n"}, &f.user, ignore)
	require.ErrorIs(t, err, ErrInvalidFile)

	_, err = f.service.Get(t.Context(), f.target.ServerID, "shop")
	require.ErrorIs(t, err, ErrNotFound)
	assert.Empty(t, f.agent.received())
}

func TestRollback_DeploysACopyOfAnEarlierVersion(t *testing.T) {
	t.Parallel()

	f := newFixture(t)

	_, err := f.service.Deploy(t.Context(), f.target, "shop", Files{Compose: shopV1, Env: "A=1"}, &f.user, ignore)
	require.NoError(t, err)
	_, err = f.service.Deploy(t.Context(), f.target, "shop", Files{Compose: shopV2}, &f.user, ignore)
	require.NoError(t, err)

	version, err := f.service.Rollback(t.Context(), f.target, "shop", 1, &f.user, ignore)
	require.NoError(t, err)

	assert.Equal(t, 3, version.Number)
	assert.Equal(t, SourceRollback, version.Source)
	require.NotNil(t, version.RestoredFrom)
	assert.Equal(t, 1, *version.RestoredFrom)

	commands := f.agent.received()
	assert.Equal(t, map[string]string{tunnel.FileCompose: shopV1, tunnel.FileEnv: "A=1"}, commands[len(commands)-1].files)

	versions, err := f.service.Versions(t.Context(), f.target.ServerID, "shop")
	require.NoError(t, err)
	require.Len(t, versions, 3)
	assert.Equal(t, []int{3, 2, 1}, []int{versions[0].Number, versions[1].Number, versions[2].Number})
	require.NotNil(t, versions[0].CreatedByEmail)
	assert.Contains(t, *versions[0].CreatedByEmail, "@example.com")

	_, err = f.service.Rollback(t.Context(), f.target, "shop", 9, &f.user, ignore)
	require.ErrorIs(t, err, ErrNotFound)

	_, err = f.service.Rollback(t.Context(), f.target, "shop", 0, &f.user, ignore)
	require.ErrorIs(t, err, ErrNotFound)
}

func TestDeploy_KeepsTheNewestVersions(t *testing.T) {
	t.Parallel()

	f := newFixture(t)

	for i := range keptVersions + 3 {
		files := Files{Compose: fmt.Sprintf("services:\n  web:\n    image: nginx:1.%d\n", i)}
		_, err := f.service.Deploy(t.Context(), f.target, "shop", files, &f.user, ignore)
		require.NoError(t, err)
	}

	versions, err := f.service.Versions(t.Context(), f.target.ServerID, "shop")
	require.NoError(t, err)
	require.Len(t, versions, keptVersions)
	assert.Equal(t, keptVersions+3, versions[0].Number)
	assert.Equal(t, 4, versions[len(versions)-1].Number)

	_, _, err = f.service.Files(t.Context(), f.target.ServerID, "shop", 3)
	require.ErrorIs(t, err, ErrNotFound)
}

func TestHandStartedProjects(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	f.docker.containers = []docker.Container{
		{ID: "1", Name: "legacy-web-1", State: "running", Labels: map[string]string{
			labelProject: "legacy", labelService: "web", labelWorkingDir: "/opt/legacy",
		}},
		{ID: "2", Name: "legacy-db-1", State: "exited", Labels: map[string]string{labelProject: "legacy", labelService: "db"}},
		{ID: "3", Name: "lonely", State: "running", Labels: map[string]string{}},
	}

	projects, err := f.service.List(t.Context(), f.target.ServerID)
	require.NoError(t, err)
	require.Len(t, projects, 1)

	legacy := projects[0]
	assert.Equal(t, "legacy", legacy.Name)
	assert.False(t, legacy.IsManaged)
	assert.Equal(t, "/opt/legacy", legacy.WorkingDir)
	assert.Equal(t, 1, legacy.Running())
	assert.Equal(t, []string{"db", "web"}, legacy.Services())

	// Actions need the file first.
	_, err = f.service.Deploy(t.Context(), f.target, "legacy", Files{Compose: shopV1}, &f.user, ignore)
	require.ErrorIs(t, err, ErrNotManaged)
	require.ErrorIs(t, f.service.Restart(t.Context(), f.target, "legacy", nil, ignore), ErrNotManaged)

	_, err = f.service.Versions(t.Context(), f.target.ServerID, "legacy")
	require.ErrorIs(t, err, ErrNotManaged)

	// Importing makes it managed without running anything.
	version, err := f.service.Import(t.Context(), f.target.ServerID, "legacy", Files{Compose: shopV1}, &f.user)
	require.NoError(t, err)
	assert.Equal(t, SourceImport, version.Source)
	assert.Nil(t, version.DeployedAt)
	assert.Empty(t, f.agent.received())

	project, err := f.service.Get(t.Context(), f.target.ServerID, "legacy")
	require.NoError(t, err)
	assert.True(t, project.IsManaged)
	assert.Len(t, project.Containers, 2)

	_, err = f.service.Import(t.Context(), f.target.ServerID, "legacy", Files{Compose: shopV1}, &f.user)
	require.ErrorIs(t, err, ErrAlreadyManaged)

	// There is nothing to import for a project that does not run.
	_, err = f.service.Import(t.Context(), f.target.ServerID, "ghost", Files{Compose: shopV1}, &f.user)
	require.ErrorIs(t, err, ErrNotFound)

	require.NoError(t, f.service.Restart(t.Context(), f.target, "legacy", nil, ignore))
}

func TestList_WhileTheServerIsOffline(t *testing.T) {
	t.Parallel()

	f := newFixture(t)

	_, err := f.service.Deploy(t.Context(), f.target, "shop", Files{Compose: shopV1}, &f.user, ignore)
	require.NoError(t, err)

	f.docker.err = docker.ErrOffline

	projects, err := f.service.List(t.Context(), f.target.ServerID)
	require.NoError(t, err)
	require.Len(t, projects, 1)
	assert.True(t, projects[0].IsManaged)
	assert.False(t, projects[0].ContainersKnown)
}

func TestPullRestartAndDown(t *testing.T) {
	t.Parallel()

	f := newFixture(t)

	_, err := f.service.Deploy(t.Context(), f.target, "shop", Files{Compose: shopV1}, &f.user, ignore)
	require.NoError(t, err)

	require.NoError(t, f.service.Pull(t.Context(), f.target, "shop", nil, ignore))
	require.NoError(t, f.service.Restart(t.Context(), f.target, "shop", nil, ignore))
	require.NoError(t, f.service.Down(t.Context(), f.target, "shop", true, nil, ignore))

	commands := f.agent.received()
	require.Len(t, commands, 4)

	assert.Equal(t, tunnel.CommandComposePull, commands[1].header.Name)
	assert.Equal(t, shopV1, commands[1].files[tunnel.FileCompose])
	assert.Equal(t, tunnel.CommandComposeRestart, commands[2].header.Name)

	down := commands[3].header
	assert.Equal(t, tunnel.CommandComposeDown, down.Name)
	assert.True(t, down.RemoveVolumes)
	assert.False(t, down.RemoveFiles)
	assert.Empty(t, down.Logins)

	// Down keeps the project.
	_, err = f.service.Versions(t.Context(), f.target.ServerID, "shop")
	require.NoError(t, err)

	f.agent.codes[tunnel.CommandComposePull] = 1

	err = f.service.Pull(t.Context(), f.target, "shop", nil, ignore)
	failed, isFailed := err.(*CommandError) //nolint:errorlint // returned unwrapped
	require.True(t, isFailed, "got %v", err)
	assert.Equal(t, tunnel.CommandComposePull, failed.Command)

	require.ErrorIs(t, f.service.Pull(t.Context(), f.target, "nope", nil, ignore), ErrNotFound)
}

func TestDelete(t *testing.T) {
	t.Parallel()

	f := newFixture(t)

	_, err := f.service.Deploy(t.Context(), f.target, "shop", Files{Compose: shopV1}, &f.user, ignore)
	require.NoError(t, err)

	// A failed down deletes nothing.
	f.agent.codes[tunnel.CommandComposeDown] = 1

	err = f.service.Delete(t.Context(), f.target, "shop", DeleteParams{}, ignore)
	_, isFailed := err.(*CommandError) //nolint:errorlint // returned unwrapped
	require.True(t, isFailed, "got %v", err)

	_, err = f.service.Versions(t.Context(), f.target.ServerID, "shop")
	require.NoError(t, err)

	f.agent.codes[tunnel.CommandComposeDown] = 0

	require.NoError(t, f.service.Delete(t.Context(), f.target, "shop", DeleteParams{RemoveVolumes: true}, ignore))

	commands := f.agent.received()
	down := commands[len(commands)-1].header
	assert.True(t, down.RemoveFiles)
	assert.True(t, down.RemoveVolumes)

	_, err = f.service.Get(t.Context(), f.target.ServerID, "shop")
	require.ErrorIs(t, err, ErrNotFound)

	// Forgetting leaves the server alone.
	_, err = f.service.Deploy(t.Context(), f.target, "blog", Files{Compose: shopV1}, &f.user, ignore)
	require.NoError(t, err)

	before := len(f.agent.received())

	f.agent.refusal = &tunnel.RefusedError{Reason: "gone"}
	require.NoError(t, f.service.Delete(t.Context(), f.target, "blog", DeleteParams{ForgetOnly: true}, ignore))
	assert.Len(t, f.agent.received(), before)

	_, err = f.service.Get(t.Context(), f.target.ServerID, "blog")
	require.ErrorIs(t, err, ErrNotFound)
}

func TestOneActionAtATimePerProject(t *testing.T) {
	t.Parallel()

	f := newFixture(t)

	_, err := f.service.Deploy(t.Context(), f.target, "shop", Files{Compose: shopV1}, &f.user, ignore)
	require.NoError(t, err)

	f.agent.mu.Lock()
	f.agent.hang = make(chan struct{})
	f.agent.release = make(chan struct{})
	hang := f.agent.hang
	f.agent.mu.Unlock()

	done := make(chan error, 1)

	go func() { done <- f.service.Pull(context.WithoutCancel(t.Context()), f.target, "shop", nil, ignore) }()

	select {
	case <-hang:
	case <-time.After(10 * time.Second):
		require.FailNow(t, "the pull did not start")
	}

	_, err = f.service.Deploy(t.Context(), f.target, "shop", Files{Compose: shopV2}, &f.user, ignore)
	require.ErrorIs(t, err, ErrBusy)
	require.ErrorIs(t, f.service.Delete(t.Context(), f.target, "shop", DeleteParams{ForgetOnly: true}, ignore), ErrBusy)

	close(f.agent.release)
	require.ErrorIs(t, <-done, ErrConnectionLost)

	f.agent.mu.Lock()
	f.agent.hang = nil
	f.agent.mu.Unlock()

	_, err = f.service.Deploy(t.Context(), f.target, "shop", Files{Compose: shopV2}, &f.user, ignore)
	require.NoError(t, err)
}
