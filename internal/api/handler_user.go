package api

import (
	"context"
	"net/http"

	"github.com/kychongdev/kaze/internal/api/openapi"
	"github.com/kychongdev/kaze/internal/identity"
)

// ListUsers returns every user. Superadmins only.
func (s *Server) ListUsers(
	ctx context.Context,
	_ openapi.ListUsersRequestObject,
) (openapi.ListUsersResponseObject, error) {
	users, err := s.identity.List(ctx)
	if err != nil {
		return nil, err
	}

	response := make(openapi.ListUsers200JSONResponse, 0, len(users))
	for _, user := range users {
		response = append(response, toAPIUser(user))
	}

	return response, nil
}

// CreateUser adds a user and returns a one-time setup link for them. The
// link is in this response only; it cannot be read again later.
func (s *Server) CreateUser(
	ctx context.Context,
	request openapi.CreateUserRequestObject,
) (openapi.CreateUserResponseObject, error) {
	actor, _ := currentUser(ctx)
	isSuperadmin := valueOr(request.Body.IsSuperadmin, false)

	user, link, err := s.identity.Create(ctx, identity.CreateParams{
		Email:        string(request.Body.Email),
		Name:         request.Body.Name,
		IsSuperadmin: isSuperadmin,
		CreatedBy:    &actor.ID,
	})
	if err != nil {
		return nil, err
	}

	auditTarget(ctx, "user", user.ID)
	auditDetail(ctx, "email", user.Email)
	auditDetail(ctx, "is_superadmin", isSuperadmin)

	return openapi.CreateUser201JSONResponse{
		User:      toAPIUser(user),
		SetupLink: s.toAPISetupLink(link),
	}, nil
}

// GetUser returns one user.
func (s *Server) GetUser(
	ctx context.Context,
	request openapi.GetUserRequestObject,
) (openapi.GetUserResponseObject, error) {
	user, err := s.identity.Get(ctx, request.Id)
	if err != nil {
		return nil, err
	}

	return openapi.GetUser200JSONResponse(toAPIUser(user)), nil
}

// UpdateUser changes a user's name, superadmin flag or disabled state.
func (s *Server) UpdateUser(
	ctx context.Context,
	request openapi.UpdateUserRequestObject,
) (openapi.UpdateUserResponseObject, error) {
	auditTarget(ctx, "user", request.Id)

	if request.Body.Name != nil {
		auditDetail(ctx, "name", *request.Body.Name)
	}

	if request.Body.IsSuperadmin != nil {
		auditDetail(ctx, "is_superadmin", *request.Body.IsSuperadmin)
	}

	if request.Body.Disabled != nil {
		auditDetail(ctx, "disabled", *request.Body.Disabled)
	}

	user, err := s.identity.Update(ctx, request.Id, identity.UpdateParams{
		Name:         request.Body.Name,
		IsSuperadmin: request.Body.IsSuperadmin,
		IsDisabled:   request.Body.Disabled,
	})
	if err != nil {
		return nil, err
	}

	return openapi.UpdateUser200JSONResponse(toAPIUser(user)), nil
}

// DeleteUser removes a user. Nobody can delete their own account, so a slip
// cannot lock the person making it out.
func (s *Server) DeleteUser(
	ctx context.Context,
	request openapi.DeleteUserRequestObject,
) (openapi.DeleteUserResponseObject, error) {
	auditTarget(ctx, "user", request.Id)

	actor, _ := currentUser(ctx)
	if actor.ID == request.Id {
		return nil, newProblem(http.StatusConflict, "You cannot delete your own account.")
	}

	if err := s.identity.Delete(ctx, request.Id); err != nil {
		return nil, err
	}

	return openapi.DeleteUser204Response{}, nil
}

// CreateSetupLink issues a new setup link for a user. It is also how a
// password and TOTP are reset.
func (s *Server) CreateSetupLink(
	ctx context.Context,
	request openapi.CreateSetupLinkRequestObject,
) (openapi.CreateSetupLinkResponseObject, error) {
	auditTarget(ctx, "user", request.Id)

	actor, _ := currentUser(ctx)

	link, err := s.identity.NewSetupLink(ctx, request.Id, &actor.ID)
	if err != nil {
		return nil, err
	}

	return openapi.CreateSetupLink201JSONResponse(s.toAPISetupLink(link)), nil
}

// GetUserAccess returns the roles and direct permissions given to a user.
func (s *Server) GetUserAccess(
	ctx context.Context,
	request openapi.GetUserAccessRequestObject,
) (openapi.GetUserAccessResponseObject, error) {
	if _, err := s.identity.Get(ctx, request.Id); err != nil {
		return nil, err
	}

	grants, err := s.access.UserGrants(ctx, request.Id)
	if err != nil {
		return nil, err
	}

	return openapi.GetUserAccess200JSONResponse(toAPIAccess(grants)), nil
}

// SetUserAccess replaces the roles and direct permissions given to a user.
func (s *Server) SetUserAccess(
	ctx context.Context,
	request openapi.SetUserAccessRequestObject,
) (openapi.SetUserAccessResponseObject, error) {
	auditTarget(ctx, "user", request.Id)
	// The full grant lists are stored, so the audit log shows exactly what
	// a user could do after the change.
	auditDetail(ctx, "roles", request.Body.Roles)
	auditDetail(ctx, "permissions", request.Body.Permissions)

	if _, err := s.identity.Get(ctx, request.Id); err != nil {
		return nil, err
	}

	grants, err := s.access.SetUserGrants(ctx, request.Id, fromAPIAccess(*request.Body))
	if err != nil {
		return nil, err
	}

	return openapi.SetUserAccess200JSONResponse(toAPIAccess(grants)), nil
}
