package api

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"runtime/debug"
	"slices"
	"strings"
	"time"

	"github.com/getkin/kin-openapi/openapi3"
	"github.com/getkin/kin-openapi/openapi3filter"
	"github.com/getkin/kin-openapi/routers"
	"github.com/go-chi/chi/v5/middleware"
	"github.com/google/uuid"

	"github.com/kychongdev/kaze/internal/api/openapi"
	"github.com/kychongdev/kaze/internal/audit"
	"github.com/kychongdev/kaze/internal/fleet"
	"github.com/kychongdev/kaze/internal/identity"
)

// unmatchedRoute is logged for requests that fit no operation of the spec.
const unmatchedRoute = "unmatched"

// hstsMaxAge tells browsers to use HTTPS for the dashboard host for two years.
const hstsMaxAge = "max-age=63072000; includeSubDomains"

// credentialOperations take a password, a code or a setup token. They get a
// much lower rate limit than the rest of the API.
//
// The names are the Go operation names oapi-codegen derives from the spec
// ("login" becomes "Login"); a test checks each one exists.
var credentialOperations = map[string]bool{
	"Login":          true,
	"LoginTotp":      true,
	"GetSetup":       true,
	"CompleteSetup":  true,
	"ChangePassword": true,
	"EnrollAgent":    true,
	// A hook's secret is as good as a password for deploying.
	"CallDeployHook":       true,
	"CallDeployHookBearer": true,
}

// trackRequest is the outermost middleware. It works out the caller's
// address, creates the state the other middlewares share, and writes one log
// line when the request is done.
//
// The log line carries the route as written in the spec, never the real
// path, because paths can hold secrets such as setup tokens.
func (s *Server) trackRequest(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		state := &requestState{ip: resolveClientIP(r, s.trustedProxies)}
		ctx := withRequestState(r.Context(), state)
		wrapped := middleware.NewWrapResponseWriter(w, r.ProtoMajor)

		next.ServeHTTP(wrapped, r.WithContext(ctx))

		isProbe := r.URL.Path == "/healthz" || r.URL.Path == "/readyz"
		if isProbe {
			return
		}

		route := unmatchedRoute

		switch {
		case state.op != nil:
			route = state.op.route
		case state.label != "":
			route = state.label
		}

		// One page of the dashboard is a dozen file requests. They are
		// only worth a log line when something is being looked into.
		level := slog.LevelInfo
		if route == routeDashboard && wrapped.Status() < http.StatusBadRequest {
			level = slog.LevelDebug
		}

		s.logger.Log(ctx, level, "request",
			"method", r.Method,
			"route", route,
			"status", wrapped.Status(),
			"duration_ms", time.Since(start).Milliseconds(),
			"ip", state.ip.String(),
		)
	})
}

// resolveClientIP returns the caller's address. X-Forwarded-For can be set
// by anyone, so it is believed only when the connection itself comes from a
// trusted proxy; then the chain is walked from the right and the first
// address that is not one of our proxies is taken.
func resolveClientIP(r *http.Request, trusted []netip.Prefix) netip.Addr {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}

	remote, err := netip.ParseAddr(host)
	if err != nil {
		return netip.Addr{}
	}

	remote = remote.Unmap()
	if !isTrusted(remote, trusted) {
		return remote
	}

	hops := strings.Split(strings.Join(r.Header.Values("X-Forwarded-For"), ","), ",")
	// Walk from the hop nearest to Kaze outwards: the first address that is
	// not one of our own proxies is the client. Anything further left was
	// written by the client and cannot be believed.
	for _, raw := range slices.Backward(hops) {
		hop, err := netip.ParseAddr(strings.TrimSpace(raw))
		if err != nil {
			break
		}

		hop = hop.Unmap()
		if !isTrusted(hop, trusted) {
			return hop
		}
	}

	return remote
}

func isTrusted(addr netip.Addr, trusted []netip.Prefix) bool {
	for _, prefix := range trusted {
		if prefix.Contains(addr) {
			return true
		}
	}

	return false
}

// recoverPanic turns a panic in a handler into a 500 instead of a dropped
// connection, and logs it with its stack.
func (s *Server) recoverPanic(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			recovered := recover()
			if recovered == nil {
				return
			}

			// net/http uses this value to abort a response on purpose.
			if err, ok := recovered.(error); ok && errors.Is(err, http.ErrAbortHandler) {
				panic(recovered)
			}

			s.logger.ErrorContext(r.Context(), "panic in handler",
				"panic", recovered,
				"method", r.Method,
				"stack", string(debug.Stack()),
			)
			s.writeProblem(w, r, http.StatusInternalServerError, "")
		}()

		next.ServeHTTP(w, r)
	})
}

// securityHeaders sets the browser protections for every response. The API
// only ever returns JSON, so the content policy allows nothing at all.
func (s *Server) securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		header := w.Header()
		header.Set("Content-Security-Policy", "default-src 'none'; frame-ancestors 'none'")
		header.Set("X-Content-Type-Options", "nosniff")
		header.Set("X-Frame-Options", "DENY")
		header.Set("Referrer-Policy", "no-referrer")
		header.Set("Permissions-Policy", "camera=(), geolocation=(), microphone=()")
		header.Set("Cross-Origin-Opener-Policy", "same-origin")
		header.Set("Cross-Origin-Resource-Policy", "same-origin")
		// Responses can hold secrets (setup links, TOTP secrets) and always
		// depend on who is asking, so nothing may be cached.
		header.Set("Cache-Control", "no-store")

		if s.isSecure {
			header.Set("Strict-Transport-Security", hstsMaxAge)
		}

		next.ServeHTTP(w, r)
	})
}

// bodyLimitFor returns the largest body a request for path may have. A
// Compose project is sent as two files of up to 1 MiB each, and JSON makes
// text longer: every line break becomes two characters. Everything else
// is small.
func bodyLimitFor(path string) int64 {
	if strings.Contains(path, "/compose/") {
		return maxComposeBodyBytes
	}

	return maxBodyBytes
}

// limitBody caps the request body, so a huge upload cannot use up memory.
func limitBody(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Body = http.MaxBytesReader(w, r.Body, bodyLimitFor(r.URL.Path))

		next.ServeHTTP(w, r)
	})
}

// resolveOperation finds which operation of the spec the request is for.
// Every middleware after it can rely on the operation being known.
func (s *Server) resolveOperation(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		route, pathParams, err := s.specRouter.FindRoute(r)
		if err != nil {
			if errors.Is(err, routers.ErrMethodNotAllowed) {
				s.writeProblem(w, r, http.StatusMethodNotAllowed, "")

				return
			}

			s.writeProblem(w, r, http.StatusNotFound, "No such endpoint.")

			return
		}

		op, isKnown := s.operations[route.Operation.OperationID]
		if !isKnown {
			s.writeProblem(w, r, http.StatusNotFound, "No such endpoint.")

			return
		}

		pathParams, err = unescapePathParams(pathParams)
		if err != nil {
			s.writeProblem(w, r, http.StatusBadRequest, "The address of the request is not valid.")

			return
		}

		state := stateFrom(r.Context())
		state.op = &op
		state.route = route
		state.pathParams = pathParams

		next.ServeHTTP(w, r)
	})
}

// rateLimitCredentials applies limiter to the operations that take
// credentials and lets everything else through.
func (s *Server) rateLimitCredentials(limiter func(http.Handler) http.Handler) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		limited := limiter(next)

		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if credentialOperations[stateFrom(r.Context()).op.id] {
				limited.ServeHTTP(w, r)

				return
			}

			next.ServeHTTP(w, r)
		})
	}
}

// authenticate loads the logged-in user from the session, if there is one.
// The user is read from the database on every request, so disabling a user
// or ending their sessions takes effect at once. A session that is no longer
// good is destroyed and the request goes on as anonymous.
func (s *Server) authenticate(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()

		rawID := s.sessions.GetString(ctx, sessionUserID)
		if rawID == "" {
			next.ServeHTTP(w, r)

			return
		}

		user, err := s.sessionUser(ctx, rawID)
		if errors.Is(err, identity.ErrSessionInvalid) {
			if err := s.sessions.Destroy(ctx); err != nil {
				s.logger.ErrorContext(ctx, "destroying stale session", "error", err)
				s.writeProblem(w, r, http.StatusInternalServerError, "")

				return
			}

			next.ServeHTTP(w, r)

			return
		}

		if err != nil {
			s.logger.ErrorContext(ctx, "loading session user", "error", err)
			s.writeProblem(w, r, http.StatusInternalServerError, "")

			return
		}

		next.ServeHTTP(w, r.WithContext(withUser(ctx, user)))
	})
}

func (s *Server) sessionUser(ctx context.Context, rawID string) (identity.User, error) {
	id, err := uuid.Parse(rawID)
	if err != nil {
		// The parse error is not kept: a broken session is just invalid.
		return identity.User{}, identity.ErrSessionInvalid
	}

	return s.identity.SessionUser(ctx, id, s.sessions.GetInt(ctx, sessionEpoch))
}

// Route prefixes of the operations that act inside one server group. For
// these, holding the permission somewhere is not enough: it must be held for
// that group.
const (
	serverRoutePrefix = "/servers/{id}"
	groupRoutePrefix  = "/groups/{id}/"
)

// isInGroup reports whether an operation acts inside one server group.
func isInGroup(route string) bool {
	return strings.HasPrefix(route, serverRoutePrefix) || strings.HasPrefix(route, groupRoutePrefix)
}

// decision is the outcome of the access check for one request.
type decision int

const (
	decisionUnknown decision = iota
	// decisionAllow lets the request through.
	decisionAllow
	// decisionDeny answers 403 and writes an audit entry.
	decisionDeny
	// decisionHide answers 404: the user may not even know the server or
	// group exists.
	decisionHide
)

// verdict is a decision with the message for a hidden target.
type verdict struct {
	decision decision
	// hiddenDetail is what a 404 says, such as "No such server.".
	hiddenDetail string
}

// authorize enforces what the operation declares in x-kaze-access. It runs
// for every request, so no handler can be reached without passing it. A
// logged-in user who is refused is written to the audit log.
func (s *Server) authorize(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		state := stateFrom(ctx)

		if state.op.access == accessPublic {
			next.ServeHTTP(w, r)

			return
		}

		if state.op.access == accessAgent {
			s.authorizeAgent(w, r, next)

			return
		}

		user, isLoggedIn := currentUser(ctx)
		if !isLoggedIn {
			s.writeProblem(w, r, http.StatusUnauthorized, "Log in first.")

			return
		}

		result, err := s.decide(ctx, user, state)
		if err != nil {
			s.logger.ErrorContext(ctx, "checking access", "error", err)
			s.writeProblem(w, r, http.StatusInternalServerError, "")

			return
		}

		switch result.decision {
		case decisionAllow:
			next.ServeHTTP(w, r)
		case decisionHide:
			s.writeProblem(w, r, http.StatusNotFound, result.hiddenDetail)
		case decisionDeny, decisionUnknown:
			s.recordDenied(ctx, r, user)
			s.writeProblem(w, r, http.StatusForbidden, "You are not allowed to do this.")
		default:
			// A decision this switch does not know must not let anyone in.
			s.recordDenied(ctx, r, user)
			s.writeProblem(w, r, http.StatusForbidden, "You are not allowed to do this.")
		}
	})
}

// maxCredentialBytes is far more than an agent credential needs. Anything
// longer is refused before it is hashed.
const maxCredentialBytes = 256

// authorizeAgent lets the request through when it carries the credential
// of a server's agent, and makes that server the one the operation is for.
//
// A refusal is not written to the audit log: anyone on the internet can
// send a wrong credential, and the request log already has it.
func (s *Server) authorizeAgent(w http.ResponseWriter, r *http.Request, next http.Handler) {
	ctx := r.Context()

	credential, hasCredential := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !hasCredential || credential == "" || len(credential) > maxCredentialBytes {
		s.refuseAgent(w, r)

		return
	}

	server, err := s.fleet.AuthenticateAgent(ctx, credential)
	if errors.Is(err, fleet.ErrAgentCredentialInvalid) {
		s.refuseAgent(w, r)

		return
	}

	if err != nil {
		s.logger.ErrorContext(ctx, "checking agent credential", "error", err)
		s.writeProblem(w, r, http.StatusInternalServerError, "")

		return
	}

	state := stateFrom(ctx)
	state.server = &server
	state.groupID = &server.GroupID

	next.ServeHTTP(w, r)
}

func (s *Server) refuseAgent(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("WWW-Authenticate", "Bearer")
	s.writeProblem(w, r, http.StatusUnauthorized, detailBadAgentCredential)
}

// decide works out whether the user may call the operation. For operations
// inside one server group it also loads the server and checks the
// permission for exactly that group, so handlers never have to.
func (s *Server) decide(ctx context.Context, user identity.User, state *requestState) (verdict, error) {
	isAllowed, err := s.isAllowed(ctx, user, state.op)
	if err != nil {
		return verdict{}, err
	}

	if !isAllowed {
		return verdict{decision: decisionDeny}, nil
	}

	if state.op.access != accessPermission {
		return verdict{decision: decisionAllow}, nil
	}

	switch {
	case strings.HasPrefix(state.op.route, serverRoutePrefix):
		return s.decideForServer(ctx, user, state)
	case strings.HasPrefix(state.op.route, groupRoutePrefix):
		return s.decideForGroup(ctx, user, state)
	default:
		// The operation spans groups; its handler narrows the result to
		// the groups the permission is held for.
		return verdict{decision: decisionAllow}, nil
	}
}

func (s *Server) decideForServer(ctx context.Context, user identity.User, state *requestState) (verdict, error) {
	hidden := verdict{decision: decisionHide, hiddenDetail: detailNoServer}

	id, err := uuid.Parse(state.pathParams["id"])
	if err != nil {
		// Not an ID at all, so there is nothing to find.
		return hidden, nil //nolint:nilerr // a malformed ID is answered like an unknown one
	}

	server, err := s.fleet.GetServer(ctx, id)
	if errors.Is(err, fleet.ErrServerNotFound) {
		return hidden, nil
	}

	if err != nil {
		return verdict{}, err
	}

	result, err := s.decideForGroupID(ctx, user, state, server.GroupID)
	if err != nil {
		return verdict{}, err
	}

	if result.decision == decisionHide {
		return hidden, nil
	}

	state.server = &server

	return result, nil
}

func (s *Server) decideForGroup(ctx context.Context, user identity.User, state *requestState) (verdict, error) {
	id, err := uuid.Parse(state.pathParams["id"])
	if err != nil {
		return verdict{decision: decisionHide, hiddenDetail: detailNoGroup}, nil //nolint:nilerr // as above
	}

	return s.decideForGroupID(ctx, user, state, id)
}

// decideForGroupID checks the operation's permission for one group. A user
// with no access to the group at all is told it does not exist.
func (s *Server) decideForGroupID(
	ctx context.Context,
	user identity.User,
	state *requestState,
	groupID uuid.UUID,
) (verdict, error) {
	subject := subjectOf(user)

	// An operation in one group names one permission: the spec is refused
	// otherwise.
	isAllowed, err := s.access.Can(ctx, subject, state.op.permissions[0], groupID)
	if err != nil {
		return verdict{}, err
	}

	state.groupID = &groupID

	if isAllowed {
		return verdict{decision: decisionAllow}, nil
	}

	effective, err := s.access.EffectiveFor(ctx, subject)
	if err != nil {
		return verdict{}, err
	}

	if !effective.VisibleGroups().Contains(groupID) {
		return verdict{decision: decisionHide, hiddenDetail: detailNoGroup}, nil
	}

	return verdict{decision: decisionDeny}, nil
}

// isAllowed reports whether a logged-in user may call the operation at all.
// For permission-gated operations it checks that the permission is held for
// at least one group; the handler then narrows the result to those groups.
func (s *Server) isAllowed(ctx context.Context, user identity.User, op *operation) (bool, error) {
	switch op.access {
	case accessPublic, accessAuthenticated:
		return true, nil
	case accessSuperadmin:
		return user.IsSuperadmin, nil
	case accessPermission:
		for _, permission := range op.permissions {
			scope, err := s.access.ScopeOf(ctx, subjectOf(user), permission)
			if err != nil {
				return false, err
			}

			if scope.Any() {
				return true, nil
			}
		}

		return false, nil
	case accessAgent, accessUnknown:
		// Agent operations never reach this check; if one does, no user
		// may pass.
		return false, nil
	default:
		// A new access kind that this switch does not know must not let
		// anyone in.
		return false, nil
	}
}

// deniedAction is what the audit log records when a request for op is
// refused: its own action, or for a read, "access." and its ID.
func deniedAction(op operation) string {
	if op.auditAction != "" {
		return op.auditAction
	}

	return "access." + op.id
}

func (s *Server) recordDenied(ctx context.Context, r *http.Request, user identity.User) {
	state := stateFrom(ctx)

	action := deniedAction(*state.op)

	entry := audit.Entry{
		UserID:    &user.ID,
		UserEmail: user.Email,
		IP:        clientIP(ctx),
		Action:    action,
		Target:    r.Method + " " + state.op.route,
		GroupID:   state.groupID,
		Result:    audit.ResultDenied,
	}

	if state.server != nil {
		entry.ServerID = &state.server.ID
	}

	if id, hasID := state.pathParams["id"]; hasID {
		entry.Detail = map[string]any{"id": id}
	}

	s.audit.Record(ctx, entry)
}

// unescapePathParams decodes the values the spec router read from the
// path. It hands them over as they were sent, so an image ID whose colon a
// browser sent as %3A would fail its pattern, while the handler, which gets
// the decoded value, would have taken it.
func unescapePathParams(params map[string]string) (map[string]string, error) {
	decoded := make(map[string]string, len(params))

	for name, value := range params {
		unescaped, err := url.PathUnescape(value)
		if err != nil {
			return nil, fmt.Errorf("path parameter %s: %w", name, err)
		}

		decoded[name] = unescaped
	}

	return decoded, nil
}

// validateRequest checks parameters and the body against the OpenAPI spec.
// It runs after authorize, so anonymous callers cannot use it to probe.
// Messages name the field and the rule, never the value, so that a rejected
// password is not echoed back.
func (s *Server) validateRequest(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		state := stateFrom(ctx)

		input := &openapi3filter.RequestValidationInput{
			Request:    r,
			PathParams: state.pathParams,
			Route:      state.route,
			Options:    &openapi3filter.Options{},
		}

		if err := openapi3filter.ValidateRequest(ctx, input); err != nil {
			if _, isTooLarge := errors.AsType[*http.MaxBytesError](err); isTooLarge {
				s.writeProblem(w, r, http.StatusRequestEntityTooLarge, "The request body is too large.")

				return
			}

			s.writeProblem(w, r, http.StatusBadRequest, describeValidationError(err))

			return
		}

		next.ServeHTTP(w, r)
	})
}

// describeValidationError explains what is wrong with a request without
// repeating any of the values that were sent.
func describeValidationError(err error) string {
	where := "The request"

	if requestErr, ok := errors.AsType[*openapi3filter.RequestError](err); ok {
		switch {
		case requestErr.Parameter != nil:
			where = "Parameter " + requestErr.Parameter.Name
		case requestErr.RequestBody != nil:
			where = "The request body"
		}
	}

	schemaErr, ok := errors.AsType[*openapi3.SchemaError](err)
	if !ok {
		return where + " is not valid."
	}

	if path := schemaErr.JSONPointer(); len(path) > 0 {
		return where + ": field " + strings.Join(path, ".") + ": " + schemaErr.Reason + "."
	}

	return where + ": " + schemaErr.Reason + "."
}

// auditOperation writes an audit entry for every operation that declares
// x-kaze-audit, whether it worked or not. Handlers add the target and the
// details through the context.
func (s *Server) auditOperation(next openapi.StrictHandlerFunc, operationID string) openapi.StrictHandlerFunc {
	action := s.operations[operationID].auditAction
	if action == "" {
		return next
	}

	return func(ctx context.Context, w http.ResponseWriter, r *http.Request, request any) (any, error) {
		draft := &auditDraft{entry: audit.Entry{
			Action: action,
			IP:     clientIP(ctx),
			Result: audit.ResultOK,
		}}

		if user, isLoggedIn := currentUser(ctx); isLoggedIn {
			draft.entry.UserID = &user.ID
			draft.entry.UserEmail = user.Email
		}

		state := stateFrom(ctx)
		draft.entry.GroupID = state.groupID

		if state.server != nil {
			draft.entry.ServerID = &state.server.ID
		}

		response, err := next(withAuditDraft(ctx, draft), w, r, request)
		if err != nil {
			markFailed(draft, err)
		}

		if err == nil && takesAccessAway[action] {
			// security: open terminals of someone who lost the right to
			// have them end now, not at the next sweep.
			s.terminal.Nudge()
		}

		if !draft.isSkipped {
			s.audit.Record(ctx, draft.entry)
		}

		return response, err
	}
}

// takesAccessAway lists the audit actions of operations after which a user
// may no longer have a terminal they have open.
var takesAccessAway = map[string]bool{
	"user.update":     true,
	"user.delete":     true,
	"user.set_access": true,
	"role.update":     true,
	"role.delete":     true,
}

// keepRequest stores the request and its writer in the shared state. The
// generated handlers get only the decoded parameters, but a WebSocket
// endpoint needs the request itself to take over the connection, and a slow
// operation needs the writer to extend its deadline.
func keepRequest(next openapi.StrictHandlerFunc, _ string) openapi.StrictHandlerFunc {
	return func(ctx context.Context, w http.ResponseWriter, r *http.Request, request any) (any, error) {
		state := stateFrom(ctx)
		state.request = r
		state.writer = w

		return next(ctx, w, r, request)
	}
}

// markFailed sets the result of an entry from the error the handler returned.
func markFailed(draft *auditDraft, err error) {
	status, detail, isKnown := problemFor(err)

	draft.entry.Result = audit.ResultError

	isRefusal := status == http.StatusUnauthorized ||
		status == http.StatusForbidden ||
		status == http.StatusTooManyRequests
	if isRefusal {
		draft.entry.Result = audit.ResultDenied
	}

	if draft.entry.Detail == nil {
		draft.entry.Detail = map[string]any{}
	}

	// Only messages written for users are stored. An unexpected error may
	// hold technical details, so it is stored as a fixed word; the full
	// error is in the server log.
	draft.entry.Detail["error"] = "internal error"
	if isKnown {
		draft.entry.Detail["error"] = detail
	}
}
