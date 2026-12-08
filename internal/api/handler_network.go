package api

import (
	"context"

	"github.com/kychongdev/kaze/internal/api/openapi"
	"github.com/kychongdev/kaze/internal/docker"
)

// auditKindNetwork is the first part of an audit target such as
// "network:backend".
const auditKindNetwork = "network"

// ListNetworks returns the networks of a server.
func (s *Server) ListNetworks(
	ctx context.Context,
	_ openapi.ListNetworksRequestObject,
) (openapi.ListNetworksResponseObject, error) {
	networks, err := s.docker.ListNetworks(ctx, serverFrom(ctx).ID)
	if err != nil {
		return nil, err
	}

	response := make(openapi.ListNetworks200JSONResponse, 0, len(networks))
	for _, network := range networks {
		response = append(response, toAPINetwork(network))
	}

	return response, nil
}

// InspectNetwork returns everything Docker knows about a network.
func (s *Server) InspectNetwork(
	ctx context.Context,
	request openapi.InspectNetworkRequestObject,
) (openapi.InspectNetworkResponseObject, error) {
	details, err := s.docker.InspectNetwork(ctx, serverFrom(ctx).ID, request.Nid)
	if err != nil {
		return nil, err
	}

	return rawJSONResponse{body: details}, nil
}

// CreateNetwork adds a network.
func (s *Server) CreateNetwork(
	ctx context.Context,
	request openapi.CreateNetworkRequestObject,
) (openapi.CreateNetworkResponseObject, error) {
	auditObject(ctx, auditKindNetwork, request.Body.Name)

	id, err := s.docker.CreateNetwork(ctx, serverFrom(ctx).ID, docker.NetworkSpec{
		Name:       request.Body.Name,
		Driver:     valueOr(request.Body.Driver, ""),
		IsInternal: valueOr(request.Body.Internal, false),
		Subnet:     valueOr(request.Body.Subnet, ""),
		Labels:     valueOr(request.Body.Labels, nil),
	})
	if err != nil {
		return nil, err
	}

	return openapi.CreateNetwork201JSONResponse{Id: id}, nil
}

// PruneNetworks removes the networks no container uses.
func (s *Server) PruneNetworks(
	ctx context.Context,
	_ openapi.PruneNetworksRequestObject,
) (openapi.PruneNetworksResponseObject, error) {
	report, err := s.prune(ctx, docker.PruneParams{Networks: true})
	if err != nil {
		return nil, err
	}

	return openapi.PruneNetworks200JSONResponse(report), nil
}

// RemoveNetwork deletes a network.
func (s *Server) RemoveNetwork(
	ctx context.Context,
	request openapi.RemoveNetworkRequestObject,
) (openapi.RemoveNetworkResponseObject, error) {
	auditObject(ctx, auditKindNetwork, request.Nid)

	if err := s.docker.RemoveNetwork(ctx, serverFrom(ctx).ID, request.Nid); err != nil {
		return nil, err
	}

	return openapi.RemoveNetwork204Response{}, nil
}

// ConnectNetwork attaches a container to a network.
func (s *Server) ConnectNetwork(
	ctx context.Context,
	request openapi.ConnectNetworkRequestObject,
) (openapi.ConnectNetworkResponseObject, error) {
	auditObject(ctx, auditKindNetwork, request.Nid)
	auditDetail(ctx, "container", request.Body.Container)

	err := s.docker.ConnectNetwork(ctx, serverFrom(ctx).ID, request.Nid, request.Body.Container)
	if err != nil {
		return nil, err
	}

	return openapi.ConnectNetwork204Response{}, nil
}

// DisconnectNetwork detaches a container from a network.
func (s *Server) DisconnectNetwork(
	ctx context.Context,
	request openapi.DisconnectNetworkRequestObject,
) (openapi.DisconnectNetworkResponseObject, error) {
	force := valueOr(request.Body.Force, false)

	auditObject(ctx, auditKindNetwork, request.Nid)
	auditDetail(ctx, "container", request.Body.Container)
	auditDetail(ctx, "force", force)

	err := s.docker.DisconnectNetwork(ctx, serverFrom(ctx).ID, request.Nid, request.Body.Container, force)
	if err != nil {
		return nil, err
	}

	return openapi.DisconnectNetwork204Response{}, nil
}
