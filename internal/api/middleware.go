package api

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/netip"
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
		if state.op != nil {
			route = state.op.route
		}

		s.logger.InfoContext(ctx, "request",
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

// limitBody caps the request body, so a huge upload cannot use up memory.
func limitBody(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Body = http.MaxBytesReader(w, r.Body, maxBodyBytes)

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

// authorize enforces what the operation declares in x-kaze-access. It runs
// for every request, so no handler can be reached without passing it. A
// logged-in user who is refused is written to the audit log.
func (s *Server) authorize(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		op := stateFrom(ctx).op

		if op.access == accessPublic {
			next.ServeHTTP(w, r)

			return
		}

		user, isLoggedIn := currentUser(ctx)
		if !isLoggedIn {
			s.writeProblem(w, r, http.StatusUnauthorized, "Log in first.")

			return
		}

		isAllowed, err := s.isAllowed(ctx, user, op)
		if err != nil {
			s.logger.ErrorContext(ctx, "checking access", "error", err)
			s.writeProblem(w, r, http.StatusInternalServerError, "")

			return
		}

		if !isAllowed {
			s.recordDenied(ctx, r, user)
			s.writeProblem(w, r, http.StatusForbidden, "You are not allowed to do this.")

			return
		}

		next.ServeHTTP(w, r)
	})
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
		scope, err := s.access.ScopeOf(ctx, subjectOf(user), op.permission)
		if err != nil {
			return false, err
		}

		return scope.Any(), nil
	case accessUnknown:
		return false, nil
	default:
		// A new access kind that this switch does not know must not let
		// anyone in.
		return false, nil
	}
}

func (s *Server) recordDenied(ctx context.Context, r *http.Request, user identity.User) {
	state := stateFrom(ctx)

	action := state.op.auditAction
	if action == "" {
		action = "access." + state.op.id
	}

	entry := audit.Entry{
		UserID:    &user.ID,
		UserEmail: user.Email,
		IP:        clientIP(ctx),
		Action:    action,
		Target:    r.Method + " " + state.op.route,
		Result:    audit.ResultDenied,
	}

	if id, hasID := state.pathParams["id"]; hasID {
		entry.Detail = map[string]any{"id": id}
	}

	s.audit.Record(ctx, entry)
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

		response, err := next(withAuditDraft(ctx, draft), w, r, request)
		if err != nil {
			markFailed(draft, err)
		}

		if !draft.isSkipped {
			s.audit.Record(ctx, draft.entry)
		}

		return response, err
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
