package api

import (
	"context"
	"slices"

	"github.com/kychongdev/kaze/internal/access"
	"github.com/kychongdev/kaze/internal/api/openapi"
	"github.com/kychongdev/kaze/internal/audit"
)

// ListAuditActions returns every action the audit log can record, from the
// operations in the spec.
func (s *Server) ListAuditActions(
	_ context.Context,
	_ openapi.ListAuditActionsRequestObject,
) (openapi.ListAuditActionsResponseObject, error) {
	return openapi.ListAuditActions200JSONResponse(s.auditActions), nil
}

// auditActionsOf lists, sorted and without repeats, the actions the audit
// log records for these operations: each one's own action, and for a
// read that needs a permission the action of a denied request.
func auditActionsOf(operations map[string]operation) []string {
	actions := make([]string, 0, len(operations))

	for _, op := range operations {
		switch {
		case op.auditAction != "":
			actions = append(actions, op.auditAction)
		case op.access == accessPermission || op.access == accessSuperadmin:
			actions = append(actions, deniedAction(op))
		}
	}

	slices.Sort(actions)

	return slices.Compact(actions)
}

// withAction adds an action that is written by something other than a
// request, keeping the list sorted.
func withAction(actions []string, action string) []string {
	actions = append(actions, action)
	slices.Sort(actions)

	return slices.Compact(actions)
}

// ListAudit returns audit entries, newest first.
//
// A user sees the entries of the groups they hold audit.view for. Entries
// that belong to no group (logins, and user, role and group management) are
// shown to superadmins only.
func (s *Server) ListAudit(
	ctx context.Context,
	request openapi.ListAuditRequestObject,
) (openapi.ListAuditResponseObject, error) {
	user, _ := currentUser(ctx)

	scope, err := s.access.ScopeOf(ctx, subjectOf(user), access.AuditView)
	if err != nil {
		return nil, err
	}

	params := request.Params

	entries, err := s.audit.List(ctx, audit.Filter{
		IncludeGlobal: user.IsSuperadmin,
		AllGroups:     scope.All,
		GroupIDs:      scope.Groups,
		UserID:        params.UserId,
		Action:        valueOr(params.Action, ""),
		From:          params.From,
		To:            params.To,
		BeforeID:      params.BeforeId,
		Limit:         valueOr(params.Limit, 0),
	})
	if err != nil {
		return nil, err
	}

	response := make(openapi.ListAudit200JSONResponse, 0, len(entries))
	for _, entry := range entries {
		response = append(response, toAPIAuditEntry(entry))
	}

	return response, nil
}
