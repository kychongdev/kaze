package api

import (
	"context"
	"net/http"

	"github.com/google/uuid"

	"github.com/kychongdev/kaze/internal/access"
	"github.com/kychongdev/kaze/internal/api/openapi"
	"github.com/kychongdev/kaze/internal/fleet"
)

// auditKindRegistry is the first part of an audit target such as
// "registry:<id>".
const auditKindRegistry = "registry"

// ListRegistries returns a group's logins for private image registries.
// Passwords are never part of the answer.
func (s *Server) ListRegistries(
	ctx context.Context,
	request openapi.ListRegistriesRequestObject,
) (openapi.ListRegistriesResponseObject, error) {
	// A superadmin passes the access check for any ID, so make sure the
	// group is real instead of answering with an empty list.
	if _, err := s.access.GetGroup(ctx, request.Id); err != nil {
		return nil, err
	}

	registries, err := s.fleet.ListRegistries(ctx, request.Id)
	if err != nil {
		return nil, err
	}

	response := make(openapi.ListRegistries200JSONResponse, 0, len(registries))
	for _, registry := range registries {
		response = append(response, toAPIRegistry(registry))
	}

	return response, nil
}

// CreateRegistry stores a login for a private registry. Image pulls on the
// group's servers use it from then on.
func (s *Server) CreateRegistry(
	ctx context.Context,
	request openapi.CreateRegistryRequestObject,
) (openapi.CreateRegistryResponseObject, error) {
	// The password is never written to the audit log. Neither is a host
	// that is not valid: a pasted URL can carry a password of its own.
	auditDetail(ctx, "name", request.Body.Name)
	auditDetail(ctx, "username", request.Body.Username)

	if host, err := fleet.NormalizeRegistryHost(request.Body.Host); err == nil {
		auditDetail(ctx, "host", host)
	}

	registry, err := s.fleet.CreateRegistry(ctx, request.Id, fleet.RegistryParams{
		Name:     request.Body.Name,
		Host:     request.Body.Host,
		Username: request.Body.Username,
		Password: request.Body.Password,
	})
	if err != nil {
		return nil, err
	}

	auditTarget(ctx, auditKindRegistry, registry.ID)

	return openapi.CreateRegistry201JSONResponse(toAPIRegistry(registry)), nil
}

// UpdateRegistry changes the name, username or password of a registry login.
func (s *Server) UpdateRegistry(
	ctx context.Context,
	request openapi.UpdateRegistryRequestObject,
) (openapi.UpdateRegistryResponseObject, error) {
	if err := s.authorizeRegistry(ctx, request.Rid); err != nil {
		return nil, err
	}

	if request.Body.Name != nil {
		auditDetail(ctx, "name", *request.Body.Name)
	}

	if request.Body.Username != nil {
		auditDetail(ctx, "username", *request.Body.Username)
	}

	auditDetail(ctx, "password_changed", request.Body.Password != nil)

	registry, err := s.fleet.UpdateRegistry(ctx, request.Rid, fleet.RegistryUpdate{
		Name:     request.Body.Name,
		Username: request.Body.Username,
		Password: request.Body.Password,
	})
	if err != nil {
		return nil, err
	}

	return openapi.UpdateRegistry200JSONResponse(toAPIRegistry(registry)), nil
}

// DeleteRegistry removes a registry login.
func (s *Server) DeleteRegistry(
	ctx context.Context,
	request openapi.DeleteRegistryRequestObject,
) (openapi.DeleteRegistryResponseObject, error) {
	if err := s.authorizeRegistry(ctx, request.Rid); err != nil {
		return nil, err
	}

	if err := s.fleet.DeleteRegistry(ctx, request.Rid); err != nil {
		return nil, err
	}

	return openapi.DeleteRegistry204Response{}, nil
}

// authorizeRegistry checks that the user may manage one registry login.
//
// The path /registries/{rid} does not name the group, so authorize could
// only check that the user holds registry.manage somewhere. Here it is
// checked for the group the login belongs to. A user who cannot even see
// that group's logins is told the login does not exist.
func (s *Server) authorizeRegistry(ctx context.Context, registryID uuid.UUID) error {
	auditTarget(ctx, auditKindRegistry, registryID)

	registry, err := s.fleet.GetRegistry(ctx, registryID)
	if err != nil {
		return err
	}

	user, _ := currentUser(ctx)
	subject := subjectOf(user)

	canManage, err := s.access.Can(ctx, subject, access.RegistryManage, registry.GroupID)
	if err != nil {
		return err
	}

	if canManage {
		stateFrom(ctx).groupID = &registry.GroupID
		draftFrom(ctx).entry.GroupID = &registry.GroupID
		auditDetail(ctx, "host", registry.Host)

		return nil
	}

	canView, err := s.access.Can(ctx, subject, access.RegistryView, registry.GroupID)
	if err != nil {
		return err
	}

	if !canView {
		return fleet.ErrRegistryNotFound
	}

	draftFrom(ctx).entry.GroupID = &registry.GroupID

	return newProblem(http.StatusForbidden, "You are not allowed to do this.")
}
