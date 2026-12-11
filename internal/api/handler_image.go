package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/kychongdev/kaze/internal/api/openapi"
	"github.com/kychongdev/kaze/internal/docker"
)

// auditKindImage is the first part of an audit target such as
// "image:nginx:1.27".
const auditKindImage = "image"

// ListImages returns the images of a server.
func (s *Server) ListImages(
	ctx context.Context,
	_ openapi.ListImagesRequestObject,
) (openapi.ListImagesResponseObject, error) {
	images, err := s.docker.ListImages(ctx, serverFrom(ctx).ID)
	if err != nil {
		return nil, err
	}

	response := make(openapi.ListImages200JSONResponse, 0, len(images))
	for _, image := range images {
		response = append(response, toAPIImage(image))
	}

	return response, nil
}

// InspectImage returns everything Docker knows about an image.
func (s *Server) InspectImage(
	ctx context.Context,
	request openapi.InspectImageRequestObject,
) (openapi.InspectImageResponseObject, error) {
	details, err := s.docker.InspectImage(ctx, serverFrom(ctx).ID, request.Iid)
	if err != nil {
		return nil, err
	}

	return rawJSONResponse{body: details}, nil
}

// PullImage downloads an image and sends the progress as it goes. The
// group's login for the image's registry is used when there is one.
func (s *Server) PullImage(
	ctx context.Context,
	request openapi.PullImageRequestObject,
) (openapi.PullImageResponseObject, error) {
	server := serverFrom(ctx)
	imageName := request.Body.Image

	auditObject(ctx, auditKindImage, imageName)

	auth, err := s.registryAuth(ctx, server.GroupID, imageName)
	if err != nil {
		return nil, err
	}

	auditDetail(ctx, "with_login", auth != nil)

	return s.stream(ctx, func(send sendFunc) error {
		err := s.docker.PullImage(ctx, server.ID, imageName, auth, func(progress docker.PullProgress) error {
			return send(eventProgress, openapi.PullProgress{
				Layer:   progress.Layer,
				Status:  progress.Status,
				Current: progress.Current,
				Total:   progress.Total,
			})
		})
		if err != nil {
			return pullRefused(err, imageName, auth != nil)
		}

		return send(eventDone, struct{}{})
	}), nil
}

// PruneImages removes images no container uses: only untagged ones, unless
// the request asks for all.
func (s *Server) PruneImages(
	ctx context.Context,
	request openapi.PruneImagesRequestObject,
) (openapi.PruneImagesResponseObject, error) {
	body := valueOr(request.Body, openapi.PruneImagesRequest{})

	report, err := s.prune(ctx, docker.PruneParams{Images: true, AllImages: valueOr(body.All, false)})
	if err != nil {
		return nil, err
	}

	return openapi.PruneImages200JSONResponse(report), nil
}

// RemoveImage deletes an image, or takes one of its names off when the
// request names one.
func (s *Server) RemoveImage(
	ctx context.Context,
	request openapi.RemoveImageRequestObject,
) (openapi.RemoveImageResponseObject, error) {
	serverID := serverFrom(ctx).ID
	force := valueOr(request.Params.Force, false)

	auditObject(ctx, auditKindImage, request.Iid)

	if request.Params.Tag != nil {
		auditDetail(ctx, "tag", *request.Params.Tag)

		removed, err := s.docker.UntagImage(ctx, serverID, request.Iid, *request.Params.Tag)
		if err != nil {
			return nil, err
		}

		return openapi.RemoveImage200JSONResponse(toAPIRemovedImages(removed)), nil
	}

	auditDetail(ctx, "force", force)

	removed, err := s.docker.RemoveImage(ctx, serverID, request.Iid, force)
	if err != nil {
		return nil, err
	}

	return openapi.RemoveImage200JSONResponse(toAPIRemovedImages(removed)), nil
}

// TagImage gives an image one more name.
func (s *Server) TagImage(
	ctx context.Context,
	request openapi.TagImageRequestObject,
) (openapi.TagImageResponseObject, error) {
	auditObject(ctx, auditKindImage, request.Iid)
	auditDetail(ctx, "name", request.Body.Name)

	if err := s.docker.TagImage(ctx, serverFrom(ctx).ID, request.Iid, request.Body.Name); err != nil {
		return nil, err
	}

	return openapi.TagImage204Response{}, nil
}

// pullRefused puts a registry's refusal in plain words, which say whether
// the group's login was sent. Registries answer a missing image and a
// missing login alike, so the words name both.
func pullRefused(err error, imageName string, hadLogin bool) error {
	dockerErr, isDocker := errors.AsType[*docker.Error](err)
	if !isDocker || dockerErr.Kind != docker.KindDenied {
		return err
	}

	host, hostErr := docker.RegistryHost(imageName)
	if hostErr != nil {
		return err
	}

	if hadLogin {
		return newProblem(http.StatusUnprocessableEntity, fmt.Sprintf(
			"%s refused the registry login of this group. Its password or token may be wrong or out of date, "+
				"or the image does not exist.", host))
	}

	return newProblem(http.StatusUnprocessableEntity, fmt.Sprintf(
		"%s refused the pull. The image does not exist, or it is private and this group has no registry login for %s.",
		host, host))
}
