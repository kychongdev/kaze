package api

import (
	"context"

	"github.com/kychongdev/kaze/internal/access"
	"github.com/kychongdev/kaze/internal/api/openapi"
	"github.com/kychongdev/kaze/internal/audit"
)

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
