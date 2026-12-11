package app

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"sync"
	"time"

	"github.com/kychongdev/kaze/internal/alerts"
	"github.com/kychongdev/kaze/internal/api"
	"github.com/kychongdev/kaze/internal/backup"
	"github.com/kychongdev/kaze/internal/cleanup"
	"github.com/kychongdev/kaze/internal/compose"
	"github.com/kychongdev/kaze/internal/containerwatch"
	"github.com/kychongdev/kaze/internal/docker"
	"github.com/kychongdev/kaze/internal/hub"
	"github.com/kychongdev/kaze/internal/mail"
	"github.com/kychongdev/kaze/internal/metrics"
	"github.com/kychongdev/kaze/internal/preview"
	"github.com/kychongdev/kaze/internal/reboot"
	"github.com/kychongdev/kaze/internal/serverjob"
	"github.com/kychongdev/kaze/internal/settings"
	"github.com/kychongdev/kaze/internal/sshinstall"
	"github.com/kychongdev/kaze/internal/store"
	"github.com/kychongdev/kaze/internal/terminal"
	"github.com/kychongdev/kaze/internal/upgrade"
	"github.com/kychongdev/kaze/internal/uptime"
	"github.com/kychongdev/kaze/web"
)

// HTTP server limits. Every one is set: a server without them can be tied
// up by a client that sends or reads very slowly.
//
// writeTimeout covers the slowest normal request (a login runs argon2).
// The event streams, the container terminal and the agent tunnels clear
// the read and write deadlines of their own connection, because they stay
// open far longer.
const (
	readHeaderTimeout = 10 * time.Second
	readTimeout       = 30 * time.Second
	writeTimeout      = 60 * time.Second
	idleTimeout       = 2 * time.Minute
	maxHeaderBytes    = 64 << 10
	shutdownTimeout   = 20 * time.Second
)

// Serve prepares the database and runs the HTTP server until ctx is
// cancelled. It then stops taking new requests, lets running ones finish
// and returns. A clean stop returns nil.
func (a *App) Serve(ctx context.Context, version string) error {
	if err := a.prepare(ctx); err != nil {
		return err
	}

	hostMetrics := metrics.New(a.pool, metrics.Retention(a.cfg.Metrics), a.logger)

	if err := hostMetrics.Maintain(ctx, time.Now()); err != nil {
		return fmt.Errorf("preparing metrics tables: %w", err)
	}

	agents, closeLocal, err := a.newHub(ctx, hub.WithMetrics(hostMetrics.Ingest))
	if err != nil {
		return err
	}
	defer closeLocal()

	shells := terminal.New(a.pool, agents,
		terminal.WithAllowed(terminal.Permitted(a.identity, a.fleet, a.access)),
		terminal.WithLogger(a.logger),
	)

	if err := a.endLostShells(ctx, shells); err != nil {
		return err
	}

	previews := preview.New(a.pool, agents, a.cfg.PreviewDomain, a.logger)
	dockerService := docker.New(agents)

	mailer, err := a.mailer()
	if err != nil {
		return err
	}

	upgrades := upgrade.New(version, a.cfg.AgentDir, agents, a.logger)
	installer := sshinstall.New(a.cfg.PublicURL.String(), upgrades, a.fleet, agents, a.logger)
	reboots := reboot.New(agents, a.logger)
	containers := containerwatch.New(a.fleet, agents, reboots, a.logger)
	watcher := alerts.New(a.pool, a.sealer, a.fleet, agents, hostMetrics, mailer, a.cfg.PublicURL, a.logger,
		alerts.WithContainers(containers), alerts.WithReboots(reboots))
	jobs := serverjob.New() // a cleanup runs only while no other job does
	projects := compose.New(a.pool, a.sealer, agents, dockerService, a.fleet, a.logger,
		compose.WithNotifier(watcher), compose.WithJobs(jobs))

	if err := a.endInterruptedRuns(ctx, projects); err != nil {
		return err
	}

	backups := backup.New(a.pool, a.sealer, a.fleet, agents, dockerService, watcher, a.audit, a.logger,
		backup.WithHelperImage(a.cfg.BackupImage), backup.WithJobs(jobs))

	// The image backups mount volumes in stays, or every backup would
	// pull it again.
	cleaner := cleanup.New(a.pool, a.fleet, agents, dockerService, projects, watcher, a.audit, a.logger,
		cleanup.WithJobs(jobs), cleanup.WithKeptImages(backups.HelperImage()))

	checks := uptime.New(a.pool, a.logger)

	if err := a.endInterruptedJobs(ctx, cleaner, backups); err != nil {
		return err
	}

	handler, err := api.New(
		ctx,
		api.Config{
			PublicURL:      a.cfg.PublicURL,
			SessionIdle:    a.cfg.SessionIdle,
			SessionMax:     a.cfg.SessionMax,
			TrustedProxies: a.cfg.TrustedProxies,
			TerminalIdle:   a.cfg.TerminalIdle,
			AuthRateLimit:  a.cfg.AuthRateLimit,
		},
		api.Deps{
			Pool:       a.pool,
			Identity:   a.identity,
			Access:     a.access,
			Audit:      a.audit,
			Fleet:      a.fleet,
			Docker:     dockerService,
			Hub:        agents,
			Terminal:   shells,
			Previews:   previews,
			Compose:    projects,
			Alerts:     watcher,
			Cleanup:    cleaner,
			Uptime:     checks,
			Backups:    backups,
			Upgrades:   upgrades,
			SSH:        installer,
			Reboots:    reboots,
			Containers: containers,
			Settings:   settings.New(a.pool),
			Metrics:    hostMetrics,
			UI:         a.dashboard(ctx),
			Logger:     a.logger,
		},
	)
	if err != nil {
		return fmt.Errorf("building http api: %w", err)
	}
	defer handler.Close()

	var listenConfig net.ListenConfig

	listener, err := listenConfig.Listen(ctx, "tcp", a.cfg.ListenAddr)
	if err != nil {
		return fmt.Errorf("listening on %s: %w", a.cfg.ListenAddr, err)
	}

	if previews.IsEnabled() {
		a.logger.InfoContext(ctx, "previews are served", slog.String("domain", a.cfg.PreviewDomain.String()))
	}

	server := &http.Server{
		Handler:           previews.Route(handler),
		ReadHeaderTimeout: readHeaderTimeout,
		ReadTimeout:       readTimeout,
		WriteTimeout:      writeTimeout,
		IdleTimeout:       idleTimeout,
		MaxHeaderBytes:    maxHeaderBytes,
		ErrorLog:          slog.NewLogLogger(a.logger.Handler(), slog.LevelWarn),
	}

	return a.run(ctx, server, listener, agents, hostMetrics.Run, containers.Run, watcher.Run, shells.Run, projects.Run, cleaner.Run, checks.Run, backups.Run)
}

// endInterruptedJobs ends the cleanup runs and backups that were running
// when Kaze stopped.
func (a *App) endInterruptedJobs(ctx context.Context, cleaner *cleanup.Service, backups *backup.Service) error {
	ended, err := cleaner.EndInterrupted(ctx)
	if err != nil {
		return err
	}

	if ended > 0 {
		a.logger.InfoContext(ctx, "ended cleanup runs that Kaze stopped during", slog.Int64("runs", ended))
	}

	return backups.EndInterrupted(ctx)
}

// endInterruptedRuns ends the Compose runs that were running when Kaze
// stopped, before any action can start a new one.
func (a *App) endInterruptedRuns(ctx context.Context, projects *compose.Service) error {
	ended, err := projects.EndInterrupted(ctx)
	if err != nil {
		return err
	}

	if ended > 0 {
		a.logger.InfoContext(ctx, "ended compose runs that Kaze stopped during", slog.Int64("runs", ended))
	}

	return nil
}

// endLostShells ends the records of terminals that cannot have outlived the
// last run of Kaze: those of removed servers, and those of the development
// server, whose shells ran inside Kaze. The other records are brought up to
// date when each server's agent connects, since an agent may keep its
// shells running while Kaze is away.
func (a *App) endLostShells(ctx context.Context, shells *terminal.Service) error {
	orphans, err := shells.EndOrphans(ctx)
	if err != nil {
		return err
	}

	if orphans > 0 {
		a.logger.InfoContext(ctx, "ended terminal sessions of removed servers", slog.Int64("sessions", orphans))
	}

	if a.cfg.DevDockerHost == "" {
		return nil
	}

	server, err := a.ensureDevServer(ctx)
	if err != nil {
		return err
	}

	return shells.EndOpenOf(ctx, server.ID)
}

// mailer returns what sends email, or nil when no mail server is set up.
// A nil interface, not a nil *mail.Sender: alerts checks for nil.
func (a *App) mailer() (alerts.Mailer, error) {
	if !a.cfg.SMTP.IsEnabled() {
		return nil, nil //nolint:nilnil // no mail server is not an error
	}

	sender, err := mail.New(mail.Config{
		Host:     a.cfg.SMTP.Host,
		Port:     a.cfg.SMTP.Port,
		Security: a.cfg.SMTP.Security,
		Username: a.cfg.SMTP.Username,
		Password: a.cfg.SMTP.Password,
		From:     a.cfg.SMTP.From,
	})
	if err != nil {
		return nil, fmt.Errorf("setting up email: %w", err)
	}

	return sender, nil
}

// dashboard returns the files of the dashboard that was built into this
// binary. A binary without one still serves the API, and says so, because
// "nothing shows up" is otherwise hard to explain.
func (a *App) dashboard(ctx context.Context) fs.FS {
	files, hasUI := web.Dist()
	if !hasUI {
		a.logger.WarnContext(ctx, "this build has no dashboard: only the API is served")

		return nil
	}

	return files
}

// prepare gets the database ready for a server: schema, starter roles and
// the audit table's partitions.
func (a *App) prepare(ctx context.Context) error {
	if a.cfg.CanAutoMigrate {
		applied, err := store.Migrate(ctx, a.pool)
		if err != nil {
			return fmt.Errorf("migrating database: %w", err)
		}

		a.logger.InfoContext(ctx, "database migrated", slog.Int("applied", applied))
	}

	if err := a.access.SeedStarterRoles(ctx); err != nil {
		return fmt.Errorf("seeding starter roles: %w", err)
	}

	if err := a.audit.EnsurePartitions(ctx, time.Now()); err != nil {
		return fmt.Errorf("preparing audit log: %w", err)
	}

	return nil
}

// run serves until ctx is cancelled or the server fails, then shuts down.
func (a *App) run(
	ctx context.Context,
	server *http.Server,
	listener net.Listener,
	agents *hub.Hub,
	jobs ...func(ctx context.Context),
) error {
	// background is cancelled when run returns, whatever the reason, so the
	// maintenance loops never outlive the server. It ends after the agents
	// are gone, so the metrics service writes their last samples.
	background, stopBackground := context.WithCancel(ctx)
	defer stopBackground()

	var workers sync.WaitGroup

	workers.Go(func() { a.audit.Run(background) })

	for _, job := range jobs {
		workers.Go(func() { job(background) })
	}

	serveErr := make(chan error, 1)

	workers.Go(func() { serveErr <- server.Serve(listener) })

	a.logger.InfoContext(ctx, "server started",
		slog.String("addr", listener.Addr().String()),
		slog.String("public_url", a.cfg.PublicURL.String()),
	)

	var failure error

	select {
	case err := <-serveErr:
		failure = fmt.Errorf("serving http: %w", err)
	case <-ctx.Done():
		a.logger.InfoContext(ctx, "server stopping")
	}

	// ctx is already cancelled here, so the shutdown deadline is built on a
	// context that keeps its values but not its cancellation.
	shutdownCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), shutdownTimeout)
	defer cancel()

	// Agent tunnels are connections the HTTP server no longer tracks, so
	// Shutdown would not end them. Closing the hub does, and from then on
	// an agent that reconnects is turned away.
	agents.Close()

	if err := server.Shutdown(shutdownCtx); err != nil {
		failure = errors.Join(failure, fmt.Errorf("shutting down http server: %w", err))
	}

	stopBackground()
	workers.Wait()

	return failure
}
