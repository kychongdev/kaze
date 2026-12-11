package docker

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	cerrdefs "github.com/containerd/errdefs"
	"github.com/distribution/reference"
	"github.com/google/uuid"
	"github.com/moby/moby/api/types/image"
	"github.com/moby/moby/api/types/registry"
	"github.com/moby/moby/client"
)

// RegistryAuth is the login Docker uses to pull a private image.
type RegistryAuth struct {
	Host     string
	Username string
	Password string
}

// Image is one image in a list.
type Image struct {
	ID string
	// Tags are the names of the image, such as nginx:1.27. An image with no
	// tag is "dangling".
	Tags      []string
	Digests   []string
	Size      int64
	CreatedAt time.Time
	// Containers is how many containers use the image, or -1 when Docker
	// did not count them.
	Containers int64
	Labels     map[string]string
}

// PullProgress is one progress message of an image pull.
type PullProgress struct {
	// Layer is the ID of the layer the message is about; empty for messages
	// about the whole image.
	Layer  string
	Status string
	// Current and Total are byte counts; both are 0 when unknown.
	Current int64
	Total   int64
}

// RemovedImage is one step of removing an image: a tag taken off or a layer
// deleted.
type RemovedImage struct {
	Untagged string
	Deleted  string
}

// RegistryHost returns the registry an image name points at, such as
// ghcr.io. Names without a registry belong to Docker Hub, docker.io.
func RegistryHost(imageName string) (string, error) {
	named, err := reference.ParseNormalizedNamed(imageName)
	if err != nil {
		return "", invalid("the image name is not valid")
	}

	return reference.Domain(named), nil
}

// ListImages returns the images of a server.
//
//nolint:dupl // the same steps as ListVolumes, with other Docker calls and types
func (s *Service) ListImages(ctx context.Context, serverID uuid.UUID) ([]Image, error) {
	docker, err := s.connector.Client(ctx, serverID)
	if err != nil {
		return nil, err
	}

	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()

	result, err := docker.ImageList(ctx, client.ImageListOptions{})
	if err != nil {
		return nil, classify(err, "listing images")
	}

	images := make([]Image, 0, len(result.Items))
	for _, item := range result.Items {
		images = append(images, toImage(item))
	}

	return images, nil
}

// InspectImage returns Docker's full description of an image.
func (s *Service) InspectImage(ctx context.Context, serverID uuid.UUID, imageID string) (json.RawMessage, error) {
	docker, err := s.connector.Client(ctx, serverID)
	if err != nil {
		return nil, err
	}

	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()

	result, err := docker.ImageInspect(ctx, imageID)
	if err != nil {
		return nil, classify(err, "inspecting image")
	}

	raw, err := json.Marshal(result.InspectResponse)
	if err != nil {
		return nil, fmt.Errorf("encoding image inspect result: %w", err)
	}

	return raw, nil
}

// PullImage downloads an image and reports progress through emit until the
// pull is done. It stops early when emit returns an error or ctx ends.
func (s *Service) PullImage(
	ctx context.Context,
	serverID uuid.UUID,
	imageName string,
	auth *RegistryAuth,
	emit func(PullProgress) error,
) error {
	docker, err := s.connector.Client(ctx, serverID)
	if err != nil {
		return err
	}

	ctx, cancel := context.WithTimeout(ctx, slowTimeout)
	defer cancel()

	return pull(ctx, docker, imageName, auth, emit)
}

// RemoveImage deletes an image. force also removes it when containers or
// several tags use it.
func (s *Service) RemoveImage(
	ctx context.Context,
	serverID uuid.UUID,
	imageID string,
	force bool,
) ([]RemovedImage, error) {
	docker, err := s.connector.Client(ctx, serverID)
	if err != nil {
		return nil, err
	}

	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()

	result, err := docker.ImageRemove(ctx, imageID, client.ImageRemoveOptions{Force: force, PruneChildren: true})
	if err != nil {
		return nil, classify(err, "removing image")
	}

	return toRemovedImages(result.Items), nil
}

// UntagImage takes one name off an image, the way `docker rmi name:tag`
// does. The image itself is deleted only when that was its last name.
//
// tag must be one of the image's names as ListImages shows them. That check
// is what keeps a caller from deleting some other image by its name through
// an endpoint that was asked about this one.
func (s *Service) UntagImage(ctx context.Context, serverID uuid.UUID, imageID, tag string) ([]RemovedImage, error) {
	docker, err := s.connector.Client(ctx, serverID)
	if err != nil {
		return nil, err
	}

	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()

	inspected, err := docker.ImageInspect(ctx, imageID)
	if err != nil {
		return nil, classify(err, "inspecting image")
	}

	if !slices.Contains(inspected.RepoTags, tag) {
		return nil, &Error{Kind: KindNotFound, Message: "the image has no such name"}
	}

	result, err := docker.ImageRemove(ctx, tag, client.ImageRemoveOptions{PruneChildren: true})
	if err != nil {
		return nil, classify(err, "removing image name")
	}

	return toRemovedImages(result.Items), nil
}

// TagImage gives an image another name, such as registry.example.com/app:v2.
func (s *Service) TagImage(ctx context.Context, serverID uuid.UUID, imageID, target string) error {
	if _, err := reference.ParseNormalizedNamed(target); err != nil {
		return invalid("the new image name is not valid")
	}

	return s.containerCall(ctx, serverID, "tagging image", func(ctx context.Context, docker *client.Client) error {
		_, err := docker.ImageTag(ctx, client.ImageTagOptions{Source: imageID, Target: target})

		return err
	})
}

// ensureImage pulls an image when the server does not have it yet.
func ensureImage(ctx context.Context, docker *client.Client, imageName string, auth *RegistryAuth) error {
	_, err := docker.ImageInspect(ctx, imageName)
	if err == nil {
		return nil
	}

	if !cerrdefs.IsNotFound(err) {
		return classify(err, "looking for image")
	}

	return pull(ctx, docker, imageName, auth, func(PullProgress) error { return nil })
}

// pull downloads an image and feeds progress to emit.
func pull(
	ctx context.Context,
	docker *client.Client,
	imageName string,
	auth *RegistryAuth,
	emit func(PullProgress) error,
) error {
	if _, err := reference.ParseNormalizedNamed(imageName); err != nil {
		return invalid("the image name is not valid")
	}

	encodedAuth, err := encodeAuth(auth)
	if err != nil {
		return err
	}

	response, err := docker.ImagePull(ctx, imageName, client.ImagePullOptions{RegistryAuth: encodedAuth})
	if err != nil {
		if isDenied(err) {
			return &Error{Kind: KindDenied, Message: strings.TrimPrefix(err.Error(), daemonPrefix), err: err}
		}

		return classify(err, "pulling image")
	}

	defer func() {
		// The body was read to its end or the pull was abandoned; either
		// way there is nothing useful a close error could tell us.
		_ = response.Close()
	}()

	for message, err := range response.JSONMessages(ctx) {
		if err != nil {
			return pullError(err)
		}

		if message.Error != nil {
			kind := KindInvalid
			if isDeniedText(message.Error.Message) {
				kind = KindDenied
			}

			return &Error{Kind: kind, Message: message.Error.Message}
		}

		progress := PullProgress{Layer: message.ID, Status: message.Status}
		if message.Progress != nil {
			progress.Current = message.Progress.Current
			progress.Total = message.Progress.Total
		}

		if err := emit(progress); err != nil {
			return err
		}
	}

	return nil
}

// TestLogin asks the Docker daemon of a server to log in to a registry,
// the way it would for a pull. A refused login is an Error of KindDenied
// with the registry's words, which never hold the password.
func (s *Service) TestLogin(ctx context.Context, serverID uuid.UUID, auth RegistryAuth) error {
	docker, err := s.connector.Client(ctx, serverID)
	if err != nil {
		return err
	}

	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()

	_, err = docker.RegistryLogin(ctx, client.RegistryLoginOptions{
		Username:      auth.Username,
		Password:      auth.Password,
		ServerAddress: auth.Host,
	})
	if err == nil {
		return nil
	}

	if isDenied(err) {
		return &Error{Kind: KindDenied, Message: strings.TrimPrefix(err.Error(), daemonPrefix), err: err}
	}

	return classify(err, "testing registry login")
}

// isDenied reports whether a registry refused a login or wanted one.
// Registries say so in different ways, and Docker passes some of them on
// only as text.
func isDenied(err error) bool {
	return cerrdefs.IsUnauthorized(err) || cerrdefs.IsPermissionDenied(err) || isDeniedText(err.Error())
}

func isDeniedText(message string) bool {
	message = strings.ToLower(message)

	for _, words := range []string{"unauthorized", "denied", "authentication required", "no basic auth credentials", "incorrect username or password"} {
		if strings.Contains(message, words) {
			return true
		}
	}

	return false
}

// pullError explains a pull that failed part way. Registries answer with
// plain text, which is worth showing: "pull access denied", "manifest
// unknown" and the like.
func pullError(err error) error {
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return fmt.Errorf("pulling image: %w", err)
	}

	return &Error{Kind: KindInvalid, Message: err.Error(), err: err}
}

// encodeAuth builds the X-Registry-Auth value Docker expects. It returns an
// empty string for a nil auth, which means an anonymous pull.
func encodeAuth(auth *RegistryAuth) (string, error) {
	if auth == nil {
		return "", nil
	}

	// security: this is the login Docker sends on to the registry, so the
	// password has to be in it. The value goes into a request header to the
	// daemon and nowhere else.
	raw, err := json.Marshal(registry.AuthConfig{ // #nosec G117 -- see above
		Username:      auth.Username,
		Password:      auth.Password,
		ServerAddress: auth.Host,
	})
	if err != nil {
		return "", fmt.Errorf("encoding registry login: %w", err)
	}

	return base64.URLEncoding.EncodeToString(raw), nil
}

func toImage(item image.Summary) Image {
	labels := item.Labels
	if labels == nil {
		labels = map[string]string{}
	}

	return Image{
		ID:         item.ID,
		Tags:       append([]string{}, item.RepoTags...),
		Digests:    append([]string{}, item.RepoDigests...),
		Size:       item.Size,
		CreatedAt:  time.Unix(item.Created, 0).UTC(),
		Containers: item.Containers,
		Labels:     labels,
	}
}

func toRemovedImages(items []image.DeleteResponse) []RemovedImage {
	removed := make([]RemovedImage, 0, len(items))
	for _, item := range items {
		removed = append(removed, RemovedImage{Untagged: item.Untagged, Deleted: item.Deleted})
	}

	return removed
}
