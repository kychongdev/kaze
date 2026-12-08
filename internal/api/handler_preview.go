package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"github.com/kychongdev/kaze/internal/access"
	"github.com/kychongdev/kaze/internal/api/openapi"
	"github.com/kychongdev/kaze/internal/preview"
)

const auditKindPreview = "preview"

// detailNoPreview answers for a preview that does not exist and for one
// the user may not know about, so the two cannot be told apart.
const detailNoPreview = "No such preview."

// ListPreviews returns the open previews the user may see.
func (s *Server) ListPreviews(
	ctx context.Context,
	_ openapi.ListPreviewsRequestObject,
) (openapi.ListPreviewsResponseObject, error) {
	user, _ := currentUser(ctx)

	scope, err := s.access.ScopeOf(ctx, subjectOf(user), access.PreviewView)
	if err != nil {
		return nil, err
	}

	previews, err := s.previews.List(ctx, scope)
	if err != nil {
		return nil, err
	}

	response := openapi.ListPreviews200JSONResponse{
		IsEnabled: s.previews.IsEnabled(),
		Previews:  make([]openapi.Preview, 0, len(previews)),
	}

	for _, opened := range previews {
		response.Previews = append(response.Previews, toAPIPreview(opened))
	}

	return response, nil
}

// OpenPreview opens a preview for one port of a container.
//
// security: the link works for anyone, without a login. That is the point
// of a preview, and why opening one is its own permission and is audited.
func (s *Server) OpenPreview(
	ctx context.Context,
	request openapi.OpenPreviewRequestObject,
) (openapi.OpenPreviewResponseObject, error) {
	server := serverFrom(ctx)
	user, _ := currentUser(ctx)

	auditObject(ctx, auditKindContainer, request.Body.Container)
	auditDetail(ctx, "port", request.Body.Port)

	// Before Docker is asked: without a domain there is nothing to open.
	if !s.previews.IsEnabled() {
		return nil, preview.ErrDisabled
	}

	// The preview follows the container's name, so the name is taken from
	// Docker and not from the request, which may hold an ID.
	container, err := s.containerIdentity(ctx, server.ID, request.Body.Container)
	if err != nil {
		return nil, err
	}

	opened, err := s.previews.Create(ctx, preview.CreateParams{
		ServerID:      server.ID,
		ContainerID:   container.ID,
		ContainerName: container.Name,
		Port:          request.Body.Port,
		CreatedBy:     user.ID,
	})
	if err != nil {
		return nil, err
	}

	auditObject(ctx, auditKindContainer, container.Name)
	auditDetail(ctx, "preview_id", opened.ID.String())

	return openapi.OpenPreview201JSONResponse(toAPIPreview(opened)), nil
}

// ClosePreview closes a preview.
func (s *Server) ClosePreview(
	ctx context.Context,
	request openapi.ClosePreviewRequestObject,
) (openapi.ClosePreviewResponseObject, error) {
	user, _ := currentUser(ctx)

	auditObject(ctx, auditKindPreview, request.Pid.String())

	opened, err := s.previews.Get(ctx, request.Pid)
	if err != nil {
		return nil, err
	}

	// The route names no server, so the permission was only checked for
	// "anywhere". Here it is checked for the group of this preview.
	scope, err := s.access.ScopeOf(ctx, subjectOf(user), access.PreviewRemove)
	if err != nil {
		return nil, err
	}

	if !scope.Contains(opened.GroupID) {
		return nil, newProblem(http.StatusNotFound, detailNoPreview)
	}

	stateFrom(ctx).groupID = &opened.GroupID

	auditDetail(ctx, "server", opened.ServerName)
	auditDetail(ctx, "container", opened.ContainerName)
	auditDetail(ctx, "port", opened.Port)

	if err := s.previews.Delete(ctx, opened.ID); err != nil {
		return nil, err
	}

	return openapi.ClosePreview204Response{}, nil
}

// CheckPreviewHost tells the web server in front of Kaze whether a hostname
// is an open preview, before it gets a certificate for it.
func (s *Server) CheckPreviewHost(
	ctx context.Context,
	request openapi.CheckPreviewHostRequestObject,
) (openapi.CheckPreviewHostResponseObject, error) {
	isOpen, err := s.previews.IsOpen(ctx, request.Params.Domain)
	if err != nil {
		return nil, err
	}

	if !isOpen {
		return nil, newProblem(http.StatusNotFound, detailNoPreview)
	}

	return openapi.CheckPreviewHost200Response{}, nil
}

// containerIdentity is what Docker calls a container.
type containerIdentity struct {
	ID   string `json:"Id"`
	Name string `json:"Name"`
}

// containerIdentity asks Docker for the ID and the name of a container
// that was named by either.
func (s *Server) containerIdentity(ctx context.Context, serverID openapi.Id, ref string) (containerIdentity, error) {
	// Environment values are not needed and stay hidden.
	details, err := s.docker.InspectContainer(ctx, serverID, ref, false)
	if err != nil {
		return containerIdentity{}, err
	}

	var identity containerIdentity
	if err := json.Unmarshal(details, &identity); err != nil {
		return containerIdentity{}, fmt.Errorf("reading container details: %w", err)
	}

	// Docker writes the name with a slash in front.
	identity.Name = strings.TrimPrefix(identity.Name, "/")

	return identity, nil
}

func toAPIPreview(opened preview.Preview) openapi.Preview {
	return openapi.Preview{
		Id:            opened.ID,
		ServerId:      opened.ServerID,
		ServerName:    opened.ServerName,
		GroupId:       opened.GroupID,
		ContainerId:   opened.ContainerID,
		ContainerName: opened.ContainerName,
		Port:          opened.Port,
		Url:           opened.URL,
		CreatedAt:     opened.CreatedAt,
	}
}
