package api

import (
	"context"

	"github.com/kychongdev/kaze/internal/access"
	"github.com/kychongdev/kaze/internal/api/openapi"
)

// ListPermissions returns the fixed catalog of permissions.
func (s *Server) ListPermissions(
	_ context.Context,
	_ openapi.ListPermissionsRequestObject,
) (openapi.ListPermissionsResponseObject, error) {
	catalog := access.Catalog()

	response := make(openapi.ListPermissions200JSONResponse, 0, len(catalog))
	for _, info := range catalog {
		response = append(response, openapi.Permission{
			Name:        string(info.Name),
			Area:        info.Area,
			Description: info.Description,
		})
	}

	return response, nil
}

// ListRoles returns every role with its permissions.
func (s *Server) ListRoles(
	ctx context.Context,
	_ openapi.ListRolesRequestObject,
) (openapi.ListRolesResponseObject, error) {
	roles, err := s.access.ListRoles(ctx)
	if err != nil {
		return nil, err
	}

	response := make(openapi.ListRoles200JSONResponse, 0, len(roles))
	for _, role := range roles {
		response = append(response, toAPIRole(role))
	}

	return response, nil
}

// CreateRole adds a role. Superadmins only.
func (s *Server) CreateRole(
	ctx context.Context,
	request openapi.CreateRoleRequestObject,
) (openapi.CreateRoleResponseObject, error) {
	auditDetail(ctx, "name", request.Body.Name)
	auditDetail(ctx, "permissions", request.Body.Permissions)

	role, err := s.access.CreateRole(ctx, access.RoleParams{
		Name:        request.Body.Name,
		Description: valueOr(request.Body.Description, ""),
		Permissions: toPermissions(request.Body.Permissions),
	})
	if err != nil {
		return nil, err
	}

	auditTarget(ctx, "role", role.ID)

	return openapi.CreateRole201JSONResponse(toAPIRole(role)), nil
}

// GetRole returns one role.
func (s *Server) GetRole(
	ctx context.Context,
	request openapi.GetRoleRequestObject,
) (openapi.GetRoleResponseObject, error) {
	role, err := s.access.GetRole(ctx, request.Id)
	if err != nil {
		return nil, err
	}

	return openapi.GetRole200JSONResponse(toAPIRole(role)), nil
}

// UpdateRole changes a role. Superadmins only.
func (s *Server) UpdateRole(
	ctx context.Context,
	request openapi.UpdateRoleRequestObject,
) (openapi.UpdateRoleResponseObject, error) {
	auditTarget(ctx, "role", request.Id)

	update := access.RoleUpdate{
		Name:        request.Body.Name,
		Description: request.Body.Description,
	}

	if request.Body.Name != nil {
		auditDetail(ctx, "name", *request.Body.Name)
	}

	if request.Body.Permissions != nil {
		auditDetail(ctx, "permissions", *request.Body.Permissions)
		update.Permissions = new(toPermissions(*request.Body.Permissions))
	}

	role, err := s.access.UpdateRole(ctx, request.Id, update)
	if err != nil {
		return nil, err
	}

	return openapi.UpdateRole200JSONResponse(toAPIRole(role)), nil
}

// DeleteRole removes a role. Superadmins only.
func (s *Server) DeleteRole(
	ctx context.Context,
	request openapi.DeleteRoleRequestObject,
) (openapi.DeleteRoleResponseObject, error) {
	auditTarget(ctx, "role", request.Id)

	if err := s.access.DeleteRole(ctx, request.Id); err != nil {
		return nil, err
	}

	return openapi.DeleteRole204Response{}, nil
}

// ListGroups returns the server groups the logged-in user has any access to.
func (s *Server) ListGroups(
	ctx context.Context,
	_ openapi.ListGroupsRequestObject,
) (openapi.ListGroupsResponseObject, error) {
	visible, err := s.visibleGroups(ctx)
	if err != nil {
		return nil, err
	}

	groups, err := s.access.ListGroups(ctx, visible)
	if err != nil {
		return nil, err
	}

	response := make(openapi.ListGroups200JSONResponse, 0, len(groups))
	for _, group := range groups {
		response = append(response, toAPIGroup(group))
	}

	return response, nil
}

// CreateGroup adds a server group. Superadmins only.
func (s *Server) CreateGroup(
	ctx context.Context,
	request openapi.CreateGroupRequestObject,
) (openapi.CreateGroupResponseObject, error) {
	auditDetail(ctx, "name", request.Body.Name)

	group, err := s.access.CreateGroup(ctx, request.Body.Name, valueOr(request.Body.Description, ""))
	if err != nil {
		return nil, err
	}

	auditTarget(ctx, "group", group.ID)

	return openapi.CreateGroup201JSONResponse(toAPIGroup(group)), nil
}

// GetGroup returns one server group. A group the user has no access to
// looks the same as one that does not exist.
func (s *Server) GetGroup(
	ctx context.Context,
	request openapi.GetGroupRequestObject,
) (openapi.GetGroupResponseObject, error) {
	visible, err := s.visibleGroups(ctx)
	if err != nil {
		return nil, err
	}

	if !visible.Contains(request.Id) {
		return nil, access.ErrGroupNotFound
	}

	group, err := s.access.GetGroup(ctx, request.Id)
	if err != nil {
		return nil, err
	}

	return openapi.GetGroup200JSONResponse(toAPIGroup(group)), nil
}

// UpdateGroup changes a server group. Superadmins only.
func (s *Server) UpdateGroup(
	ctx context.Context,
	request openapi.UpdateGroupRequestObject,
) (openapi.UpdateGroupResponseObject, error) {
	auditTarget(ctx, "group", request.Id)

	if request.Body.Name != nil {
		auditDetail(ctx, "name", *request.Body.Name)
	}

	group, err := s.access.UpdateGroup(ctx, request.Id, access.GroupUpdate{
		Name:        request.Body.Name,
		Description: request.Body.Description,
	})
	if err != nil {
		return nil, err
	}

	return openapi.UpdateGroup200JSONResponse(toAPIGroup(group)), nil
}

// DeleteGroup removes a server group and every grant made for it.
// Superadmins only.
func (s *Server) DeleteGroup(
	ctx context.Context,
	request openapi.DeleteGroupRequestObject,
) (openapi.DeleteGroupResponseObject, error) {
	auditTarget(ctx, "group", request.Id)

	if err := s.access.DeleteGroup(ctx, request.Id); err != nil {
		return nil, err
	}

	return openapi.DeleteGroup204Response{}, nil
}

// visibleGroups returns the groups the logged-in user has any access to.
func (s *Server) visibleGroups(ctx context.Context) (access.Scope, error) {
	user, _ := currentUser(ctx)

	effective, err := s.access.EffectiveFor(ctx, subjectOf(user))
	if err != nil {
		return access.Scope{}, err
	}

	return effective.VisibleGroups(), nil
}
