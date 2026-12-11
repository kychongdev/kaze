//go:build integration

package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"os/user"
	"path"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	dockerclient "github.com/moby/moby/client"
	"github.com/pquerna/otp/totp"
	"github.com/stretchr/testify/require"

	"github.com/kychongdev/kaze/internal/access"
	"github.com/kychongdev/kaze/internal/agent"
	"github.com/kychongdev/kaze/internal/alerts"
	"github.com/kychongdev/kaze/internal/api/openapi"
	"github.com/kychongdev/kaze/internal/audit"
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
	"github.com/kychongdev/kaze/internal/secret"
	"github.com/kychongdev/kaze/internal/serverjob"
	"github.com/kychongdev/kaze/internal/settings"
	"github.com/kychongdev/kaze/internal/sshinstall"
	"github.com/kychongdev/kaze/internal/terminal"
	"github.com/kychongdev/kaze/internal/testdb"
	"github.com/kychongdev/kaze/internal/testdocker"
	"github.com/kychongdev/kaze/internal/upgrade"
	"github.com/kychongdev/kaze/internal/uptime"
)

// database is the PostgreSQL container shared by the tests of this package.
// Each test takes its own database from it.
var database *testdb.Server

// dockerDaemon is the Docker-in-Docker daemon shared by the tests of this
// package. It is never the daemon of the machine the tests run on.
var dockerDaemon *testdocker.Daemon

// testImage is small and has a shell, which is all the Docker tests need.
const testImage = "busybox:1.37"

// harnessVersion is the version the harness's Kaze says it is, which agents
// are upgraded to.
const harnessVersion = "9.0.0-test"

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

	daemon, err := testdocker.Start(context.Background())
	if err != nil {
		fmt.Fprintln(os.Stderr, "starting test docker daemon:", err)

		return 1
	}

	defer func() {
		if err := daemon.Stop(); err != nil {
			fmt.Fprintln(os.Stderr, "stopping test docker daemon:", err)
		}
	}()

	dockerDaemon = daemon

	if err := pullTestImage(context.Background()); err != nil {
		fmt.Fprintln(os.Stderr, "pulling test image:", err)

		return 1
	}

	return m.Run()
}

// pullTestImage downloads the image once, so tests that run side by side
// do not all start their own pull.
func pullTestImage(ctx context.Context) error {
	serverID := uuid.New()

	direct, err := docker.NewDirect(dockerDaemon.Host(), serverID)
	if err != nil {
		return fmt.Errorf("connecting to test docker daemon: %w", err)
	}

	pullErr := docker.New(direct).PullImage(ctx, serverID, testImage, nil, func(docker.PullProgress) error {
		return nil
	})

	return errors.Join(pullErr, direct.Close())
}

// totpStep is how long one TOTP code lasts.
const totpStep = 30 * time.Second

// fakeClock is the time the services see. Tests move it forward instead of
// sleeping, which matters for TOTP: a code can be used once per 30 seconds.
type fakeClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()

	return c.now
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.now = c.now.Add(d)
}

// harness is a complete Kaze API on its own empty database. It has one
// server, "local" in the group "Local", which is the test Docker daemon.
//
// The server is enrolled the real way and reached the real way: an agent
// runs inside the test and connects to the API over a WebSocket, so every
// Docker call of every test goes through the agent tunnel.
type harness struct {
	t *testing.T
	// api is the server under test, for the few tests that change a
	// setting of it before they start.
	api  *Server
	pool *pgxpool.Pool

	clock     *fakeClock
	identity  *identity.Service
	fleet     *fleet.Service
	docker    *docker.Service
	hub       *hub.Hub
	metrics   *metrics.Service
	logger    *slog.Logger
	publicURL *url.URL
	baseURL   string
	// timedURL is a second address of the same API whose HTTP server has
	// the timeouts given with withTimeouts. It is empty without them.
	timedURL string
	// agentURL is the address agents of this harness connect to: timedURL
	// when there is one, so the tunnel has to outlive the timeouts too.
	agentURL string
	group    access.Group
	server   fleet.Server
	// agentDir is where a test puts agent binaries to hand out.
	agentDir string
	// rebooted is the file the agents of this harness touch instead of
	// rebooting the machine the tests run on.
	rebooted string
	// sshLayout is where installs over SSH put the agent: a folder of the
	// test, as the SSH server of a test runs on this machine.
	sshLayout sshinstall.Layout
	// agentConfig is the config file content of the local server's agent.
	agentConfig agent.Config
	// stopAgent stops the local server's agent and waits until it is gone.
	// Calling it twice is fine.
	stopAgent func()
	// rawDocker is Docker's own client for the test daemon, for setting up
	// and looking at things the API has no endpoint for.
	rawDocker *dockerclient.Client
	// backups runs backup plans and restores, on the harness's clock.
	backups *backup.Service
	// jobs keeps cleanups apart from the other jobs of a server.
	jobs *serverjob.Locks
}

// harnessOption changes how the timed HTTP server of a harness is set up.
type harnessOption func(*httptest.Server)

// withTimeouts adds a second HTTP server for the same API, with the read
// and write timeouts the real server has, only shorter, for tests that
// must outlive them. Like the real server it keeps idle connections for
// longer than that: otherwise the server would close a connection just as
// the test client reuses it.
//
// The timeouts are on a server of their own because ordinary requests of a
// test must not depend on them: setting a password is slow on purpose, and
// how slow depends on how busy the machine is.
func withTimeouts(read, write time.Duration) harnessOption {
	return func(server *httptest.Server) {
		server.Config.ReadTimeout = read
		server.Config.WriteTimeout = write
		server.Config.IdleTimeout = time.Minute
	}
}

func newHarness(t *testing.T, options ...harnessOption) *harness {
	t.Helper()

	pool := database.NewPool(t)
	clock := &fakeClock{now: time.Now()}
	logger := slog.New(slog.DiscardHandler)

	sealer, err := secret.NewSealer(bytes.Repeat([]byte{1}, secret.KeySize))
	require.NoError(t, err)

	identityService, err := identity.New(pool, sealer, identity.WithClock(clock.Now))
	require.NoError(t, err)

	accessService := access.New(pool)
	require.NoError(t, accessService.SeedStarterRoles(t.Context()))

	auditLog, err := audit.New(pool, logger)
	require.NoError(t, err)
	require.NoError(t, auditLog.EnsurePartitions(t.Context(), time.Now()))

	publicURL, err := url.Parse("http://localhost:8080")
	require.NoError(t, err)

	fleetService := fleet.New(pool, sealer, fleet.WithClock(clock.Now))

	group, err := accessService.CreateGroup(t.Context(), "Local", "The test Docker daemon.")
	require.NoError(t, err)

	rawDocker, err := dockerclient.New(dockerclient.WithHost(dockerDaemon.Host()))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, rawDocker.Close()) })

	// The metrics service runs on the real clock, like the agents that send
	// it samples. Its background work does not run: tests write and roll
	// up when they need to.
	// Test agents measure far more often than real ones, so the least time
	// between two samples is lowered with them.
	hostMetrics := metrics.New(
		pool,
		metrics.Retention{Raw: 24 * time.Hour, Minutes: 14 * 24 * time.Hour, Hours: 365 * 24 * time.Hour},
		logger,
		metrics.WithMinGap(agentSampleInterval/2),
	)
	require.NoError(t, hostMetrics.Maintain(t.Context(), time.Now()))

	agents := hub.New(logger, hub.WithMetrics(hostMetrics.Ingest))
	dockerService := docker.New(agents)

	previewDomain, err := url.Parse(testPreviewDomain)
	require.NoError(t, err)

	previews := preview.New(pool, agents, previewDomain, logger)
	// Agent binaries are what a test puts here; the test binary itself is
	// not handed out.
	agentDir := t.TempDir()
	upgrades := upgrade.New(harnessVersion, agentDir, agents, logger, upgrade.WithSelf(""))

	sshRoot := t.TempDir()
	sshLayout := sshinstall.Layout{
		BinaryPath: path.Join(sshRoot, "kaze"),
		ConfigPath: path.Join(sshRoot, "agent.json"),
		Service:    "kaze-agent",
	}
	installer := sshinstall.New(publicURL.String(), upgrades, fleetService, agents, logger,
		sshinstall.WithLayout(sshLayout), sshinstall.WithWait(waitFor, waitCheck))

	// The alert checks do not run: the alerts package tests them.
	watcher := alerts.New(pool, sealer, fleetService, agents, hostMetrics, nil, publicURL, logger)
	jobs := serverjob.New()
	projects := compose.New(pool, sealer, agents, dockerService, fleetService, logger,
		compose.WithNotifier(watcher), compose.WithJobs(jobs))
	// Cleanup runs as in the real server, on the harness's clock, in UTC.
	// "Clean up now" wakes the worker itself, so a slow sweep keeps the
	// shared database quiet.
	cleaner := cleanup.New(pool, fleetService, agents, dockerService, projects, watcher, auditLog, logger,
		cleanup.WithClock(clock.Now), cleanup.WithSweep(time.Second),
		cleanup.WithPause(time.Millisecond), cleanup.WithLocation(time.UTC),
		cleanup.WithJobs(jobs), cleanup.WithKeptImages(testImage))

	// Backups run as in the real server, in UTC. "Back up now" wakes the
	// worker itself, so a slow sweep keeps the shared database quiet.
	backups := backup.New(pool, sealer, fleetService, agents, dockerService, watcher, auditLog, logger,
		backup.WithClock(clock.Now), backup.WithSweep(time.Second), backup.WithLocation(time.UTC),
		backup.WithHelperImage(testImage), backup.WithJobs(jobs))

	// The check of open terminals runs, as in the real server, so a lost
	// permission ends them.
	terminals := terminal.New(pool, agents,
		terminal.WithAllowed(terminal.Permitted(identityService, fleetService, accessService)),
		terminal.WithLogger(logger),
	)

	server, err := New(
		t.Context(),
		Config{PublicURL: publicURL, SessionIdle: time.Hour, SessionMax: 2 * time.Hour},
		Deps{
			Pool:     pool,
			Identity: identityService,
			Access:   accessService,
			Audit:    auditLog,
			Fleet:    fleetService,
			Docker:   dockerService,
			Hub:      agents,
			Terminal: terminals,
			Previews: previews,
			Metrics:  hostMetrics,
			Compose:  projects,
			Alerts:   watcher,
			Cleanup:  cleaner,
			Uptime:   uptime.New(pool, logger, uptime.WithClock(clock.Now)),
			Backups:  backups,
			Upgrades: upgrades,
			SSH:      installer,
			Reboots:  reboot.New(agents, logger),
			Settings: settings.New(pool),
			Logger:   logger,
		},
		WithClock(clock.Now),
	)
	require.NoError(t, err)
	t.Cleanup(server.Close)

	// As in the real server, requests for a preview hostname never reach
	// the API.
	httpServer := httptest.NewServer(previews.Route(server))
	t.Cleanup(httpServer.Close)

	timedURL := ""
	agentURL := httpServer.URL

	if len(options) > 0 {
		timedServer := httptest.NewUnstartedServer(server)
		for _, option := range options {
			option(timedServer)
		}

		timedServer.Start()
		t.Cleanup(timedServer.Close)

		timedURL = timedServer.URL
		agentURL = timedServer.URL
	}

	// Runs before the HTTP server is closed: a tunnel is a connection the
	// server would otherwise wait for.
	t.Cleanup(agents.Close)

	sweepCtx, stopSweep := context.WithCancel(context.WithoutCancel(t.Context()))

	var sweeping sync.WaitGroup

	sweeping.Go(func() { terminals.Run(sweepCtx) })
	// Deploys for hook calls run as in the real server.
	sweeping.Go(func() { projects.Run(sweepCtx) })
	sweeping.Go(func() { cleaner.Run(sweepCtx) })
	sweeping.Go(func() { backups.Run(sweepCtx) })
	t.Cleanup(func() {
		stopSweep()
		sweeping.Wait()
	})

	h := &harness{
		t:         t,
		api:       server,
		pool:      pool,
		clock:     clock,
		identity:  identityService,
		fleet:     fleetService,
		docker:    dockerService,
		hub:       agents,
		metrics:   hostMetrics,
		logger:    logger,
		publicURL: publicURL,
		baseURL:   httpServer.URL,
		agentDir:  agentDir,
		rebooted:  path.Join(t.TempDir(), "rebooted"),
		sshLayout: sshLayout,
		timedURL:  timedURL,
		agentURL:  agentURL,
		group:     group,
		rawDocker: rawDocker,
		backups:   backups,
		jobs:      jobs,
	}

	h.agentConfig = h.enrollServer("local")
	h.stopAgent = h.startAgent(h.agentConfig)
	h.awaitStatus(h.agentConfig.ServerID, hub.StatusOnline)

	h.server, err = fleetService.GetServer(t.Context(), h.agentConfig.ServerID)
	require.NoError(t, err)

	return h
}

// testPreviewDomain is the preview domain of every harness. Nothing is
// looked up in DNS: tests send the Host header themselves.
const testPreviewDomain = "http://preview.test"

// Test agents retry quickly, so a reconnect does not slow a test down.
const (
	agentMinBackoff = 20 * time.Millisecond
	agentMaxBackoff = 200 * time.Millisecond
	// agentSampleInterval makes test agents measure their machine often,
	// so a test does not wait 5 seconds for a sample.
	agentSampleInterval = 200 * time.Millisecond
)

// enrollServer adds a server to the harness's group and returns the config
// its agent runs with. The server's Docker is the test daemon.
//
// It uses the enrollment token the way the enroll endpoint does, but does
// not go through HTTP: that endpoint is rate limited like a login, and the
// tests about rate limits count every request.
func (h *harness) enrollServer(serverName string) agent.Config {
	h.t.Helper()

	token, err := h.fleet.NewEnrollmentToken(h.t.Context(), fleet.TokenParams{GroupID: h.group.ID, ServerName: serverName})
	require.NoError(h.t, err)

	enrollment, err := h.fleet.Enroll(h.t.Context(), fleet.EnrollParams{Token: token.Token, AgentVersion: "test"})
	require.NoError(h.t, err)

	// The agent of a test runs as whoever runs the tests, and only root
	// can start a shell as somebody else.
	self, err := user.Current()
	require.NoError(h.t, err)

	return agent.Config{
		ServerURL:  h.agentURL,
		ServerID:   enrollment.Server.ID,
		Credential: enrollment.Credential,
		DockerHost: dockerDaemon.Host(),
		ShellUser:  self.Username,
		// Compose files go to the test's own directory.
		ProjectsDir: path.Join(h.t.TempDir(), "projects"),
	}
}

// enrollWith runs the agent's side of an enrollment with the given token,
// through the real endpoint, and returns what the agent wrote to its
// config file.
func (h *harness) enrollWith(token string, force bool) agent.Config {
	h.t.Helper()

	configPath := path.Join(h.t.TempDir(), "agent.json")

	_, err := agent.Enroll(h.t.Context(), agent.EnrollParams{
		ServerURL:  h.baseURL,
		Token:      token,
		ConfigPath: configPath,
		DockerHost: dockerDaemon.Host(),
		Force:      force,
		Version:    "test",
	})
	require.NoError(h.t, err)

	cfg, err := agent.LoadConfig(configPath)
	require.NoError(h.t, err)

	return cfg
}

// startAgent runs an agent inside the test until the returned function is
// called or the test ends.
func (h *harness) startAgent(cfg agent.Config) (stop func()) {
	h.t.Helper()

	runner, err := agent.New(cfg, "test", h.logger,
		agent.WithBackoff(agentMinBackoff, agentMaxBackoff),
		agent.WithSampleInterval(agentSampleInterval),
		// Never the real systemctl reboot.
		agent.WithRebootCommand("touch", h.rebooted),
	)
	require.NoError(h.t, err)

	// The agent outlives the test's own context, which ends before the
	// clean-up functions run: they still need the server to be reachable.
	ctx, cancel := context.WithCancel(context.WithoutCancel(h.t.Context()))

	var running sync.WaitGroup

	running.Go(func() { _ = runner.Run(ctx) })

	stop = func() {
		cancel()
		running.Wait()
	}

	h.t.Cleanup(stop)

	return stop
}

// awaitStatus waits until the hub sees the server in the given state.
func (h *harness) awaitStatus(serverID uuid.UUID, status hub.Status) {
	h.t.Helper()

	require.Eventually(h.t, func() bool { return h.hub.Status(serverID) == status }, waitFor, 10*time.Millisecond,
		"server %s did not become %v", serverID, status)
}

// code returns a fresh TOTP code. It moves the clock one step first, so two
// calls never return a code from the same step.
func (h *harness) code(totpSecret string) string {
	h.t.Helper()
	h.clock.Advance(totpStep)

	code, err := totp.GenerateCode(totpSecret, h.clock.Now())
	require.NoError(h.t, err)

	return code
}

// account is a user who finished setup.
type account struct {
	id         uuid.UUID
	email      string
	password   string
	totpSecret string
}

// newClient returns a browser-like client with its own cookies.
func (h *harness) newClient() *client {
	h.t.Helper()

	jar, err := cookiejar.New(nil)
	require.NoError(h.t, err)

	return &client{
		t:       h.t,
		baseURL: h.baseURL,
		http:    &http.Client{Jar: jar, Timeout: time.Minute},
	}
}

// enroll opens a setup link the way a new user does: read the TOTP secret,
// then send a password and a code.
func (h *harness) enroll(id uuid.UUID, email, setupURL string) account {
	h.t.Helper()

	token := path.Base(setupURL)
	visitor := h.newClient()

	var info openapi.SetupInfo

	visitor.get("/auth/setup/" + token).expect(http.StatusOK).decode(&info)
	require.Equal(h.t, email, info.Email)

	enrolled := account{
		id:         id,
		email:      email,
		password:   "correct horse battery " + email,
		totpSecret: info.TotpSecret,
	}

	visitor.post("/auth/setup/"+token, openapi.CompleteSetupRequest{
		Password: enrolled.password,
		TotpCode: h.code(info.TotpSecret),
	}).expect(http.StatusNoContent)

	return enrolled
}

// login goes through both login steps and returns the logged-in client.
func (h *harness) login(who account) *client {
	h.t.Helper()

	browser := h.newClient()
	browser.post("/auth/login", loginBody(who.email, who.password)).expect(http.StatusOK)
	browser.post("/auth/login/totp", openapi.TotpRequest{Code: h.code(who.totpSecret)}).expect(http.StatusOK)

	return browser
}

// superadmin creates the first superadmin the way `kaze user create` does
// and logs them in.
func (h *harness) superadmin() (account, *client) {
	h.t.Helper()

	user, link, err := h.identity.Create(h.t.Context(), identity.CreateParams{
		Email:        "root@example.com",
		Name:         "Root",
		IsSuperadmin: true,
	})
	require.NoError(h.t, err)

	root := h.enroll(user.ID, user.Email, SetupURL(h.publicURL, link.Token))

	return root, h.login(root)
}

// createUser makes a user through the API as admin and finishes their setup.
func (h *harness) createUser(admin *client, email string, isSuperadmin bool) account {
	h.t.Helper()

	var created openapi.CreatedUser

	admin.post("/users", map[string]any{
		"email":         email,
		"name":          "User " + email,
		"is_superadmin": isSuperadmin,
	}).expect(http.StatusCreated).decode(&created)

	return h.enroll(created.User.Id, email, created.SetupLink.Url)
}

func loginBody(email, password string) map[string]any {
	return map[string]any{"email": email, "password": password}
}

// client sends requests to the API and keeps cookies between them.
type client struct {
	t       *testing.T
	baseURL string
	http    *http.Client
}

// at returns the same client, with the same login, for another address of
// the API. Cookies are kept per host, not per port, so the login carries
// over.
func (c *client) at(baseURL string) *client {
	return &client{t: c.t, baseURL: baseURL, http: c.http}
}

func (c *client) get(route string) *response {
	c.t.Helper()

	return c.do(http.MethodGet, route, nil, nil)
}

func (c *client) post(route string, body any) *response {
	c.t.Helper()

	return c.do(http.MethodPost, route, body, nil)
}

func (c *client) patch(route string, body any) *response {
	c.t.Helper()

	return c.do(http.MethodPatch, route, body, nil)
}

func (c *client) put(route string, body any) *response {
	c.t.Helper()

	return c.do(http.MethodPut, route, body, nil)
}

func (c *client) delete(route string) *response {
	c.t.Helper()

	return c.do(http.MethodDelete, route, nil, nil)
}

// do sends one request to an API route. A []byte body is sent as it is; any
// other body is sent as JSON.
func (c *client) do(method, route string, body any, header http.Header) *response {
	c.t.Helper()

	return c.send(method, c.baseURL+BasePath+route, body, header)
}

func (c *client) send(method, target string, body any, header http.Header) *response {
	c.t.Helper()

	var payload io.Reader = http.NoBody

	switch typed := body.(type) {
	case nil:
	case []byte:
		payload = bytes.NewReader(typed)
	default:
		encoded, err := json.Marshal(body)
		require.NoError(c.t, err)

		payload = bytes.NewReader(encoded)
	}

	request, err := http.NewRequestWithContext(c.t.Context(), method, target, payload)
	require.NoError(c.t, err)

	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}

	maps.Copy(request.Header, header)

	reply, err := c.http.Do(request)
	require.NoError(c.t, err)

	defer func() { require.NoError(c.t, reply.Body.Close()) }()

	content, err := io.ReadAll(reply.Body)
	require.NoError(c.t, err)

	return &response{
		t:      c.t,
		what:   method + " " + route(target),
		status: reply.StatusCode,
		header: reply.Header,
		body:   content,
	}
}

// route strips the scheme and host, for readable failure messages.
func route(target string) string {
	parsed, err := url.Parse(target)
	if err != nil {
		return target
	}

	return parsed.Path
}

// cookie returns the value of the session cookie, or "" when there is none.
func (c *client) cookie() string {
	c.t.Helper()

	base, err := url.Parse(c.baseURL)
	require.NoError(c.t, err)

	for _, cookie := range c.http.Jar.Cookies(base) {
		if cookie.Name == plainCookieName {
			return cookie.Value
		}
	}

	return ""
}

// response is what the API answered.
type response struct {
	t      *testing.T
	what   string
	status int
	header http.Header
	body   []byte
}

// expect fails the test when the status is not the wanted one.
func (r *response) expect(status int) *response {
	r.t.Helper()
	require.Equal(r.t, status, r.status, "%s answered: %s", r.what, r.body)

	return r
}

func (r *response) decode(target any) {
	r.t.Helper()
	require.NoError(r.t, json.Unmarshal(r.body, target), "%s answered: %s", r.what, r.body)
}

// problem checks the status and returns the error message for the user.
func (r *response) problem(status int) string {
	r.t.Helper()
	r.expect(status)
	require.Equal(r.t, "application/problem+json", r.header.Get("Content-Type"), r.what)

	var body problemBody

	r.decode(&body)
	require.Equal(r.t, status, body.Status)

	return body.Detail
}
