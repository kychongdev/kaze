// Package api is the HTTP layer of the control plane. It serves the API
// described in api/openapi.yaml and owns everything that belongs to a
// request: sessions, the access check, input validation, security headers,
// rate limits and audit logging.
//
// The handlers are thin. Rules about users live in package identity, rules
// about roles and permissions in package access.
package api

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net/http"
	"net/netip"
	"net/url"
	"sync"
	"time"

	"github.com/alexedwards/scs/pgxstore"
	"github.com/alexedwards/scs/v2"
	"github.com/getkin/kin-openapi/routers"
	"github.com/getkin/kin-openapi/routers/gorillamux"
	"github.com/go-chi/chi/v5"
	"github.com/go-chi/httprate"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/kychongdev/kaze/internal/access"
	"github.com/kychongdev/kaze/internal/alerts"
	"github.com/kychongdev/kaze/internal/api/openapi"
	"github.com/kychongdev/kaze/internal/audit"
	"github.com/kychongdev/kaze/internal/backup"
	"github.com/kychongdev/kaze/internal/cleanup"
	"github.com/kychongdev/kaze/internal/compose"
	"github.com/kychongdev/kaze/internal/containerwatch"
	"github.com/kychongdev/kaze/internal/docker"
	"github.com/kychongdev/kaze/internal/fleet"
	"github.com/kychongdev/kaze/internal/hub"
	"github.com/kychongdev/kaze/internal/identity"
	"github.com/kychongdev/kaze/internal/metrics"
	"github.com/kychongdev/kaze/internal/preview"
	"github.com/kychongdev/kaze/internal/reboot"
	"github.com/kychongdev/kaze/internal/settings"
	"github.com/kychongdev/kaze/internal/sshinstall"
	"github.com/kychongdev/kaze/internal/terminal"
	"github.com/kychongdev/kaze/internal/upgrade"
	"github.com/kychongdev/kaze/internal/uptime"
)

// BasePath is where the API in api/openapi.yaml is served.
const BasePath = "/api/v1"

const (
	// maxBodyBytes caps the size of a request body.
	maxBodyBytes = 1 << 20
	// maxComposeBodyBytes caps a request that carries a Compose file and a
	// .env file: twice their limit together, for what JSON adds, and a
	// little more.
	maxComposeBodyBytes = 5 << 20

	// defaultAuthRateLimit is how many requests per minute one address may
	// make to the endpoints that take credentials, deploy hooks included.
	defaultAuthRateLimit = 20
	// apiRateLimit is how many requests per minute one address may make to
	// the API as a whole.
	apiRateLimit = 600

	// readyTimeout bounds the database check behind /readyz.
	readyTimeout = 2 * time.Second

	// defaultTerminalIdle closes a terminal that saw no typing and no output for this long.
	defaultTerminalIdle = 30 * time.Minute
)

// Cookie names. The __Host- prefix makes browsers refuse the cookie unless
// it is Secure, has no Domain and has Path=/, so it can be used only when the
// dashboard is served over HTTPS.
const (
	secureCookieName = "__Host-kaze_session"
	plainCookieName  = "kaze_session"
)

// ErrInvalidConfig is returned by New when the Config cannot be used.
var ErrInvalidConfig = errors.New("api: invalid config")

// Config holds the settings of the HTTP layer.
type Config struct {
	// PublicURL is the address users open the dashboard at. It decides
	// whether cookies are Secure and is used to build setup links.
	PublicURL *url.URL
	// SessionIdle ends a session that was not used for this long.
	SessionIdle time.Duration
	// SessionMax ends a session this long after login, used or not.
	SessionMax time.Duration
	// TrustedProxies lists the reverse proxies in front of Kaze. The
	// X-Forwarded-For header is believed only on connections from them.
	TrustedProxies []netip.Prefix
	// TerminalIdle closes a terminal that saw no typing and no output for this long. Zero
	// means defaultTerminalIdle.
	TerminalIdle time.Duration
	// AuthRateLimit is how many requests per minute one address may make
	// to the endpoints that take credentials, deploy hooks included. Zero
	// means defaultAuthRateLimit.
	AuthRateLimit int
}

// Deps are the services the HTTP layer calls.
type Deps struct {
	// Pool backs the session store and the readiness check.
	Pool     *pgxpool.Pool
	Identity *identity.Service
	Access   *access.Service
	Audit    *audit.Log
	// Fleet stores the servers and registry logins.
	Fleet *fleet.Service
	// Docker runs the Docker operations on those servers.
	Docker *docker.Service
	// Hub holds the tunnels of the connected agents. Docker must reach
	// servers through it for a connected agent to be of any use.
	Hub *hub.Hub
	// Terminal opens host terminals and records terminal sessions.
	Terminal *terminal.Service
	// Metrics holds the host metrics of the servers.
	Metrics *metrics.Service
	// Compose stores and deploys the Compose projects of the servers.
	Compose *compose.Service
	// Alerts keeps the alert rules, channels and the alerts that fired.
	Alerts *alerts.Service
	// Containers follows the containers of the connected servers, for
	// the restart-loop mark. It may be nil.
	Containers *containerwatch.Watcher
	// Cleanup keeps the cleanup plans and runs them.
	Cleanup *cleanup.Service
	// Uptime keeps the uptime checks and what they found.
	Uptime *uptime.Service
	// Backups keeps backup plans and destinations, runs them and restores.
	Backups *backup.Service
	// Upgrades hands agents their binary and upgrades them.
	Upgrades *upgrade.Service
	// SSH installs and repairs agents over SSH.
	SSH *sshinstall.Service
	// Reboots reboots servers through their agents.
	Reboots *reboot.Service
	// Settings keeps the Kaze-wide settings, such as the setup
	// script.
	Settings *settings.Service
	// Previews stores the open previews. Their traffic does not come
	// through this package: see preview.Service.ServeHTTP.
	Previews *preview.Service
	// UI holds the files of the built dashboard, with index.html at the
	// root. It is nil in a binary built without the dashboard.
	UI     fs.FS
	Logger *slog.Logger
}

// Option changes how a Server behaves.
type Option func(*Server)

// WithClock replaces the clock. Tests use it to move time forward.
func WithClock(now func() time.Time) Option {
	return func(s *Server) {
		s.now = now
	}
}

// Server serves the Kaze API. Create one with New and use it as an
// http.Handler.
type Server struct {
	// agentConns counts agent tunnels whose handler has not returned. A
	// tunnel is a hijacked connection, so http.Server.Shutdown does not
	// wait for it; Close does. Once agentsClosed is set no tunnel is
	// counted in, so Close never waits on a group that is still growing.
	agentMu      sync.Mutex
	agentsClosed bool
	agentConns   sync.WaitGroup

	publicURL      *url.URL
	isSecure       bool
	trustedProxies []netip.Prefix

	pool     *pgxpool.Pool
	identity *identity.Service
	access   *access.Service
	audit    *audit.Log
	fleet    *fleet.Service
	docker   *docker.Service
	hub      *hub.Hub
	terminal *terminal.Service
	previews *preview.Service
	metrics  *metrics.Service
	compose  *compose.Service
	alerts   *alerts.Service
	watcher  *containerwatch.Watcher
	cleanup  *cleanup.Service
	uptime   *uptime.Service
	backups  *backup.Service
	upgrades *upgrade.Service
	ssh      *sshinstall.Service
	reboots  *reboot.Service
	settings *settings.Service
	// terminalIdle closes a terminal that saw no typing and no output for this long.
	terminalIdle time.Duration
	// authRateLimit is how many requests per minute one address may make
	// to the endpoints that take credentials.
	authRateLimit int
	ui            fs.FS
	logger        *slog.Logger
	sessions      *scs.SessionManager
	// sessionStore is kept so Close can stop its cleanup goroutine.
	sessionStore *pgxstore.PostgresStore
	now          func() time.Time

	specRouter routers.Router
	operations map[string]operation
	// auditActions is every action the audit log can record, sorted.
	auditActions []string
	handler      http.Handler
}

// The compiler checks that Server serves HTTP and implements every operation
// in the OpenAPI spec.
var (
	_ http.Handler                  = (*Server)(nil)
	_ openapi.StrictServerInterface = (*Server)(nil)
)

// New builds a Server. It fails when cfg is incomplete, or when the OpenAPI
// spec is invalid or has an operation that does not declare who may call it.
func New(ctx context.Context, cfg Config, deps Deps, opts ...Option) (*Server, error) {
	if err := cfg.validate(); err != nil {
		return nil, err
	}

	spec, operations, err := loadSpec(ctx)
	if err != nil {
		return nil, err
	}

	specRouter, err := gorillamux.NewRouter(spec)
	if err != nil {
		return nil, fmt.Errorf("building spec router: %w", err)
	}

	s := &Server{
		publicURL:      cfg.PublicURL,
		isSecure:       cfg.PublicURL.Scheme == "https",
		trustedProxies: cfg.TrustedProxies,
		pool:           deps.Pool,
		identity:       deps.Identity,
		access:         deps.Access,
		audit:          deps.Audit,
		fleet:          deps.Fleet,
		docker:         deps.Docker,
		hub:            deps.Hub,
		terminal:       deps.Terminal,
		previews:       deps.Previews,
		compose:        deps.Compose,
		alerts:         deps.Alerts,
		watcher:        deps.Containers,
		cleanup:        deps.Cleanup,
		uptime:         deps.Uptime,
		backups:        deps.Backups,
		upgrades:       deps.Upgrades,
		ssh:            deps.SSH,
		reboots:        deps.Reboots,
		settings:       deps.Settings,
		metrics:        deps.Metrics,
		terminalIdle:   cmp.Or(cfg.TerminalIdle, defaultTerminalIdle),
		authRateLimit:  cmp.Or(cfg.AuthRateLimit, defaultAuthRateLimit),
		ui:             deps.UI,
		logger:         deps.Logger,
		now:            time.Now,
		specRouter:     specRouter,
		operations:     operations,
		// A cleanup run has no request of its own.
		auditActions: withAction(auditActionsOf(operations), cleanup.AuditAction),
	}

	for _, opt := range opts {
		opt(s)
	}

	s.sessions = s.newSessionManager(cfg)
	s.handler = s.routes()

	return s, nil
}

func (c Config) validate() error {
	if c.PublicURL == nil || c.PublicURL.Host == "" {
		return fmt.Errorf("%w: public url is missing", ErrInvalidConfig)
	}

	if c.SessionIdle <= 0 || c.SessionMax < c.SessionIdle {
		return fmt.Errorf("%w: session max must be at least session idle, and both positive", ErrInvalidConfig)
	}

	return nil
}

func (s *Server) newSessionManager(cfg Config) *scs.SessionManager {
	// The store deletes expired sessions in a background goroutine, which
	// Close stops.
	s.sessionStore = pgxstore.New(s.pool)

	sessions := scs.New()
	sessions.Store = s.sessionStore
	sessions.Lifetime = cfg.SessionMax
	sessions.IdleTimeout = cfg.SessionIdle
	// Only a hash of the token is stored, so a copy of the sessions table
	// cannot be used to log in.
	sessions.HashTokenInStore = true

	sessions.Cookie.Name = plainCookieName
	if s.isSecure {
		sessions.Cookie.Name = secureCookieName
	}

	sessions.Cookie.Path = "/"
	sessions.Cookie.HttpOnly = true
	sessions.Cookie.Secure = s.isSecure
	sessions.Cookie.SameSite = http.SameSiteStrictMode
	sessions.Cookie.Persist = true
	// No Domain attribute: the cookie is sent to the dashboard host only, so
	// preview hostnames never receive it.

	sessions.ErrorFunc = func(w http.ResponseWriter, r *http.Request, err error) {
		s.logger.ErrorContext(r.Context(), "session store failed", "error", err)
		s.writeProblem(w, r, http.StatusInternalServerError, "")
	}

	return sessions
}

// Close stops the background work of the Server and waits for the
// handlers of agent tunnels to finish, so what they record when an agent
// goes away ("agent disconnected", the time it was last seen) is written
// before the caller closes the database. Call it once, after the hub was
// closed and the HTTP server has shut down: those end the tunnels.
func (s *Server) Close() {
	s.sessionStore.StopCleanup()

	s.agentMu.Lock()
	s.agentsClosed = true
	s.agentMu.Unlock()

	s.agentConns.Wait()
}

// beginAgentConn counts an agent tunnel in, unless Kaze is shutting down.
func (s *Server) beginAgentConn() bool {
	s.agentMu.Lock()
	defer s.agentMu.Unlock()

	if s.agentsClosed {
		return false
	}

	s.agentConns.Add(1)

	return true
}

// ServeHTTP implements http.Handler.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.handler.ServeHTTP(w, r)
}

// routes builds the router and the middleware chain.
func (s *Server) routes() http.Handler {
	router := chi.NewRouter()
	router.Use(s.trackRequest, s.recoverPanic, s.securityHeaders)

	router.Get("/healthz", s.handleHealth)
	router.Get("/readyz", s.handleReady)

	router.Route(BasePath, func(r chi.Router) {
		crossOrigin := http.NewCrossOriginProtection()
		crossOrigin.SetDenyHandler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			s.writeProblem(w, r, http.StatusForbidden, "Cross-origin request refused.")
		}))

		// The order matters: who is calling and what they may do is settled
		// before the request body is read or validated.
		r.Use(
			limitBody,
			s.rateLimit(apiRateLimit),
			crossOrigin.Handler,
			s.resolveOperation,
			s.rateLimitCredentials(s.rateLimit(s.authRateLimit)),
			s.sessions.LoadAndSave,
			s.authenticate,
			s.authorize,
			s.validateRequest,
		)

		strict := openapi.NewStrictHandlerWithOptions(
			s,
			[]openapi.StrictMiddlewareFunc{s.auditOperation, keepRequest},
			openapi.StrictHTTPServerOptions{
				RequestErrorHandlerFunc: func(w http.ResponseWriter, r *http.Request, _ error) {
					s.writeProblem(w, r, http.StatusBadRequest, "The request body could not be read.")
				},
				ResponseErrorHandlerFunc: s.handleError,
			},
		)

		openapi.HandlerWithOptions(strict, openapi.ChiServerOptions{
			BaseRouter: r,
			ErrorHandlerFunc: func(w http.ResponseWriter, r *http.Request, _ error) {
				s.writeProblem(w, r, http.StatusBadRequest, "A request parameter is not valid.")
			},
		})
	})

	// Everything that is not the API is the dashboard.
	router.NotFound(s.serveUI)
	router.MethodNotAllowed(s.serveUI)

	return router
}

// rateLimit returns a middleware allowing perMinute requests from one address.
func (s *Server) rateLimit(perMinute int) func(http.Handler) http.Handler {
	// security: the key is the address resolveClientIP worked out, which
	// believes X-Forwarded-For only from the configured proxies. It is never
	// a header the client can set freely.
	byClientIP := func(r *http.Request) (string, error) {
		if ip := clientIP(r.Context()); ip != nil {
			return ip.String(), nil
		}

		return "unknown", nil
	}

	return httprate.LimitBy(
		perMinute,
		time.Minute,
		byClientIP,
		httprate.WithLimitHandler(func(w http.ResponseWriter, r *http.Request) {
			s.writeProblem(w, r, http.StatusTooManyRequests, "Too many requests. Wait a minute and try again.")
		}),
	)
}

// handleHealth reports that the process is up. It checks nothing else, so an
// orchestrator does not restart Kaze just because the database is away.
func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	s.write(w, r, []byte("ok\n"))
}

// handleReady reports whether Kaze can serve requests, which needs the
// database.
func (s *Server) handleReady(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), readyTimeout)
	defer cancel()

	w.Header().Set("Content-Type", "text/plain; charset=utf-8")

	if err := s.pool.Ping(ctx); err != nil {
		s.logger.WarnContext(ctx, "readiness check failed", "error", err)
		w.WriteHeader(http.StatusServiceUnavailable)
		s.write(w, r, []byte("database unavailable\n"))

		return
	}

	s.write(w, r, []byte("ok\n"))
}

// handleError turns an error returned by a handler into a problem response.
// This is the one place handler errors are logged; handlers only return them.
func (s *Server) handleError(w http.ResponseWriter, r *http.Request, err error) {
	status, detail, isKnown := problemFor(err)
	if !isKnown {
		ctx := r.Context()
		state := stateFrom(ctx)

		route := ""
		if state.op != nil {
			route = state.op.route
		}

		s.logger.ErrorContext(ctx, "request failed", "error", err, "method", r.Method, "route", route)
	}

	s.writeProblem(w, r, status, detail)
}

// SetupURL returns the address of the setup page for a token. The admin
// commands use it too, so a link made on the command line and one made in
// the dashboard always look the same.
func SetupURL(publicURL *url.URL, token string) string {
	// Tokens are base64url text Kaze generates itself. Escaping them anyway
	// means a token could never add or remove a path segment.
	return publicURL.JoinPath("setup", url.PathEscape(token)).String()
}
