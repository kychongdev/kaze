package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/google/uuid"

	"github.com/kychongdev/kaze/internal/access"
	"github.com/kychongdev/kaze/internal/api/openapi"
	"github.com/kychongdev/kaze/internal/docker"
	"github.com/kychongdev/kaze/internal/fleet"
	"github.com/kychongdev/kaze/internal/hub"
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
	if errors.Is(err, fleet.ErrRegistryExists) {
		return nil, s.registryExists(ctx, request.Id, request.Body.Host)
	}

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

// registryExists names the login a group already has for a host.
func (s *Server) registryExists(ctx context.Context, groupID uuid.UUID, host string) error {
	existing, err := s.fleet.RegistryByHost(ctx, groupID, host)
	if err != nil {
		return fleet.ErrRegistryExists
	}

	return newProblem(http.StatusConflict, fmt.Sprintf(
		"This group has a login for %s already: %q. Change that one, or remove it first.", existing.Host, existing.Name))
}

// TestRegistry tries a registry login from the Docker of one online server
// of its group, where the pulls run. Kaze itself never calls the registry.
func (s *Server) TestRegistry(
	ctx context.Context,
	request openapi.TestRegistryRequestObject,
) (openapi.TestRegistryResponseObject, error) {
	if err := s.authorizeRegistry(ctx, request.Rid); err != nil {
		return nil, err
	}

	registry, err := s.fleet.GetRegistry(ctx, request.Rid)
	if err != nil {
		return nil, err
	}

	server, isFound, err := s.onlineServerOf(ctx, registry.GroupID)
	if err != nil {
		return nil, err
	}

	if !isFound {
		return nil, newProblem(http.StatusConflict,
			"No server of this group is online. The login is tried from a server's Docker, where the pulls run.")
	}

	auditDetail(ctx, "server_id", server.ID)

	credentials, hasLogin, err := s.fleet.Credentials(ctx, registry.GroupID, registry.Host)
	if err != nil {
		return nil, err
	}

	if !hasLogin {
		return nil, fleet.ErrRegistryNotFound
	}

	err = s.docker.TestLogin(ctx, server.ID, docker.RegistryAuth{
		Host:     credentials.Host,
		Username: credentials.Username,
		Password: credentials.Password,
	})
	if dockerErr, isDocker := errors.AsType[*docker.Error](err); isDocker && dockerErr.Kind == docker.KindDenied {
		auditDetail(ctx, "works", false)

		return openapi.TestRegistry200JSONResponse{
			Works:      false,
			Message:    fmt.Sprintf("%s refused the login: %s", registry.Host, dockerErr.Message),
			ServerName: server.Name,
		}, nil
	}

	if err != nil {
		return nil, err
	}

	auditDetail(ctx, "works", true)

	return openapi.TestRegistry200JSONResponse{Works: true, Message: "The login works.", ServerName: server.Name}, nil
}

// onlineServerOf returns a server of the group whose agent is connected.
func (s *Server) onlineServerOf(ctx context.Context, groupID uuid.UUID) (fleet.Server, bool, error) {
	servers, err := s.fleet.ListServers(ctx, access.Scope{Groups: []uuid.UUID{groupID}})
	if err != nil {
		return fleet.Server{}, false, err
	}

	for _, server := range servers {
		if s.hub.Status(server.ID) == hub.StatusOnline {
			return server, true, nil
		}
	}

	return fleet.Server{}, false, nil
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
