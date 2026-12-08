package api

import (
	"context"
	"net/http"
	"net/netip"

	"github.com/getkin/kin-openapi/routers"
	"github.com/google/uuid"

	"github.com/kychongdev/kaze/internal/access"
	"github.com/kychongdev/kaze/internal/audit"
	"github.com/kychongdev/kaze/internal/fleet"
	"github.com/kychongdev/kaze/internal/identity"
)

// contextKey is unexported so no other package can read or replace the
// values this package keeps in a request context.
type contextKey int

const (
	keyRequest contextKey = iota + 1
	keyUser
	keyAudit
)

// requestState is shared by every middleware of one request. The outermost
// middleware creates it, and later ones fill it in, so that the request log
// (which runs last) can see what was found on the way.
type requestState struct {
	ip netip.Addr
	// op is nil until the request has been matched to an operation.
	op         *operation
	route      *routers.Route
	pathParams map[string]string
	// server is set by authorize for operations under /servers/{id}, after
	// the user's permission for that server's group was checked.
	server *fleet.Server
	// groupID is the group the operation acts in, when it has one.
	groupID *uuid.UUID
	// request is the request as the handler sees it. Only the WebSocket
	// endpoints need it, to take over the connection.
	request *http.Request
	// writer is the response writer, for the operations that take longer
	// than the server's write timeout.
	writer http.ResponseWriter
	// label names a request that is for no operation of the API, in the
	// request log.
	label string
}

func withRequestState(ctx context.Context, state *requestState) context.Context {
	return context.WithValue(ctx, keyRequest, state)
}

// stateFrom returns the request's shared state. It returns an empty state
// when called outside the middleware chain, so callers never get nil.
func stateFrom(ctx context.Context) *requestState {
	if state, ok := ctx.Value(keyRequest).(*requestState); ok {
		return state
	}

	return &requestState{}
}

// clientIP returns the caller's address, or nil when it is not known.
func clientIP(ctx context.Context) *netip.Addr {
	ip := stateFrom(ctx).ip
	if !ip.IsValid() {
		return nil
	}

	return &ip
}

// serverFrom returns the server an operation under /servers/{id} is for.
// authorize guarantees it is set for those operations.
func serverFrom(ctx context.Context) fleet.Server {
	if server := stateFrom(ctx).server; server != nil {
		return *server
	}

	return fleet.Server{}
}

func withUser(ctx context.Context, user identity.User) context.Context {
	return context.WithValue(ctx, keyUser, user)
}

// currentUser returns the logged-in user. isLoggedIn is false for anonymous
// requests.
func currentUser(ctx context.Context) (user identity.User, isLoggedIn bool) {
	user, isLoggedIn = ctx.Value(keyUser).(identity.User)

	return user, isLoggedIn
}

func subjectOf(user identity.User) access.Subject {
	return access.Subject{ID: user.ID, IsSuperadmin: user.IsSuperadmin}
}

// auditDraft is the audit entry being built while an operation runs.
type auditDraft struct {
	entry audit.Entry
	// isSkipped drops the entry, for calls that turned out to do nothing.
	isSkipped bool
}

func withAuditDraft(ctx context.Context, draft *auditDraft) context.Context {
	return context.WithValue(ctx, keyAudit, draft)
}

// draftFrom returns the entry being built for the current request. It
// returns a throwaway draft when the operation is not audited, so handlers
// never need a nil check.
func draftFrom(ctx context.Context) *auditDraft {
	if draft, ok := ctx.Value(keyAudit).(*auditDraft); ok {
		return draft
	}

	return &auditDraft{}
}

// auditTarget records what the operation acted on, such as "user:<id>".
func auditTarget(ctx context.Context, kind string, id uuid.UUID) {
	draftFrom(ctx).entry.Target = kind + ":" + id.String()
}

// auditObject records a Docker object the operation acted on, such as
// "container:web".
func auditObject(ctx context.Context, kind, name string) {
	draftFrom(ctx).entry.Target = kind + ":" + name
}

// auditDetail adds one detail to the entry. Values must not be secrets.
func auditDetail(ctx context.Context, key string, value any) {
	draft := draftFrom(ctx)
	if draft.entry.Detail == nil {
		draft.entry.Detail = map[string]any{}
	}

	draft.entry.Detail[key] = value
}

// auditActor sets who the entry is about when that is not the logged-in
// user, as in the login and setup flows.
func auditActor(ctx context.Context, user identity.User) {
	draft := draftFrom(ctx)
	draft.entry.UserID = &user.ID
	draft.entry.UserEmail = user.Email
}

// auditSkip drops the entry for this request.
func auditSkip(ctx context.Context) {
	draftFrom(ctx).isSkipped = true
}
