package docker

import (
	"context"
	"crypto/rand"
	"errors"
	"maps"
	"path"
	"slices"
	"strings"

	cerrdefs "github.com/containerd/errdefs"
	"github.com/google/uuid"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/mount"
	"github.com/moby/moby/api/types/network"
	"github.com/moby/moby/client"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
)

// shortIDLength is the length of the container ID Docker uses as a default
// hostname and network alias.
const shortIDLength = 12

// parkedSuffixLength is how many random characters are added to the name of
// the old container while it waits to be removed.
const parkedSuffixLength = 8

// Edit lists the changes to make to a container. A nil field keeps what the
// container has now; a field that is set replaces the old value as a whole.
type Edit struct {
	// Image changes the image, which is also how a container is updated to
	// a newer version.
	Image   *string
	Env     *[]string
	Ports   *[]Port
	Mounts  *[]Mount
	Restart *RestartPolicy
	// Auth is the login for the new image's registry, if it is private.
	Auth *RegistryAuth
}

// RecreateContainer replaces a container by a new one with the same name
// and settings, changed as edit says. Docker cannot change these settings
// on a container that exists, so "edit" means "recreate".
//
// The old container is kept, stopped and renamed, until the new one runs.
// If the new one cannot be created or started, it is removed and the old
// one is put back. The new container gets the old one's volumes, also
// those Docker named itself. Data the old container kept outside a volume
// is not carried over.
func (s *Service) RecreateContainer(
	ctx context.Context,
	serverID uuid.UUID,
	containerID string,
	edit Edit,
) (Created, error) {
	docker, err := s.connector.Client(ctx, serverID)
	if err != nil {
		return Created{}, err
	}

	ctx, cancel := context.WithTimeout(ctx, slowTimeout)
	defer cancel()

	inspected, err := docker.ContainerInspect(ctx, containerID, client.ContainerInspectOptions{})
	if err != nil {
		return Created{}, classify(err, "inspecting container")
	}

	old := inspected.Container

	plan, err := planRecreate(ctx, docker, old, edit)
	if err != nil {
		return Created{}, err
	}

	// Everything that can fail without touching the old container is done
	// first: the image is pulled before anything is stopped.
	if err := ensureImage(ctx, docker, plan.options.Config.Image, edit.Auth); err != nil {
		return Created{}, err
	}

	// From here on the old container is stopped and renamed. The swap must
	// run to its end, or be undone, even when the user's request is
	// cancelled, so it gets a context that cannot be cancelled from outside.
	swapCtx, cancelSwap := context.WithTimeout(context.WithoutCancel(ctx), slowTimeout)
	defer cancelSwap()

	return swap(swapCtx, docker, plan)
}

// recreatePlan is everything swap needs to replace a container.
type recreatePlan struct {
	oldID      string
	name       string
	wasRunning bool
	options    client.ContainerCreateOptions
}

// planRecreate works out the new container's settings without changing
// anything on the server.
func planRecreate(
	ctx context.Context,
	docker *client.Client,
	old container.InspectResponse,
	edit Edit,
) (recreatePlan, error) {
	if old.Config == nil || old.HostConfig == nil {
		return recreatePlan{}, errors.New("docker: inspect result has no config")
	}

	if old.HostConfig.AutoRemove {
		return recreatePlan{}, invalid("a container that removes itself when it stops cannot be edited")
	}

	config := *old.Config
	hostConfig := *old.HostConfig

	if err := applyEdit(&config, &hostConfig, edit); err != nil {
		return recreatePlan{}, err
	}

	// Docker fills in the short ID as hostname when none was asked for.
	// Carrying it over would give the new container the old one's ID.
	if len(old.ID) >= shortIDLength && config.Hostname == old.ID[:shortIDLength] {
		config.Hostname = ""
	}

	// Before the image's defaults are dropped: the paths an image declares
	// as volumes are still listed here.
	keepUnnamedVolumes(old, &config, &hostConfig)

	imageDefaults, err := imageConfig(ctx, docker, old.Image)
	if err != nil {
		return recreatePlan{}, err
	}

	dropImageDefaults(&config, imageDefaults)

	return recreatePlan{
		oldID:      old.ID,
		name:       strings.TrimPrefix(old.Name, "/"),
		wasRunning: old.State != nil && old.State.Running,
		options: client.ContainerCreateOptions{
			Name:             strings.TrimPrefix(old.Name, "/"),
			Config:           &config,
			HostConfig:       &hostConfig,
			NetworkingConfig: networkingConfig(old),
		},
	}, nil
}

// keepUnnamedVolumes gives the new container the volumes Docker made up
// for the old one. A path that is a volume without a name, because the
// image declares it or it was asked for without one, gets a new and empty
// volume in every new container; the old one would be left behind with the
// data in it. Each such path that the new container still has, and that
// nothing else is mounted on, is pointed at the old volume by its name.
func keepUnnamedVolumes(old container.InspectResponse, config *container.Config, hostConfig *container.HostConfig) {
	wasNamed := mountedPaths(old.HostConfig)
	isMounted := mountedPaths(hostConfig)

	for _, point := range old.Mounts {
		target := path.Clean(point.Destination)

		isUnnamed := point.Type == mount.TypeVolume && point.Name != "" && !wasNamed[target]
		if !isUnnamed || isMounted[target] {
			continue
		}

		// Asked for as a mount without a source: the same mount, now with
		// the volume it got.
		index := slices.IndexFunc(hostConfig.Mounts, func(asked mount.Mount) bool {
			return asked.Type == mount.TypeVolume && asked.Source == "" && path.Clean(asked.Target) == target
		})
		if index >= 0 {
			hostConfig.Mounts = slices.Clone(hostConfig.Mounts)
			hostConfig.Mounts[index].Source = point.Name

			continue
		}

		isDeclared := slices.ContainsFunc(slices.Collect(maps.Keys(config.Volumes)), func(declared string) bool {
			return path.Clean(declared) == target
		})
		if !isDeclared {
			continue
		}

		bind := point.Name + ":" + point.Destination
		if !point.RW {
			bind += ":ro"
		}

		hostConfig.Binds = append(slices.Clone(hostConfig.Binds), bind)
	}
}

// mountedPaths returns the paths inside a container that its settings
// mount something on by name or by path. A volume asked for without a
// source is not among them.
func mountedPaths(hostConfig *container.HostConfig) map[string]bool {
	paths := map[string]bool{}

	for _, bind := range hostConfig.Binds {
		// source:target or source:target:options
		if parts := strings.Split(bind, ":"); len(parts) >= 2 {
			paths[path.Clean(parts[1])] = true
		}
	}

	for _, asked := range hostConfig.Mounts {
		if asked.Type != mount.TypeVolume || asked.Source != "" {
			paths[path.Clean(asked.Target)] = true
		}
	}

	for target := range hostConfig.Tmpfs {
		paths[path.Clean(target)] = true
	}

	return paths
}

// applyEdit writes the requested changes into copies of the old settings.
func applyEdit(config *container.Config, hostConfig *container.HostConfig, edit Edit) error {
	if edit.Image != nil {
		if strings.TrimSpace(*edit.Image) == "" {
			return invalid("an image is required")
		}

		config.Image = *edit.Image
	}

	if edit.Env != nil {
		for _, entry := range *edit.Env {
			if !isEnvEntry(entry) {
				return invalid("environment entries must look like KEY=VALUE")
			}
		}

		config.Env = slices.Clone(*edit.Env)
	}

	if edit.Ports != nil {
		exposed, bindings, err := portBindings(*edit.Ports)
		if err != nil {
			return err
		}

		config.ExposedPorts = exposed
		hostConfig.PortBindings = bindings
		hostConfig.PublishAllPorts = false
	}

	if edit.Mounts != nil {
		mounts, err := toMounts(*edit.Mounts)
		if err != nil {
			return err
		}

		// The old container may have used either of Docker's two ways to
		// write mounts. The edit replaces both.
		hostConfig.Mounts = mounts
		hostConfig.Binds = nil
	}

	if edit.Restart != nil {
		restart, err := toRestartPolicy(*edit.Restart)
		if err != nil {
			return err
		}

		hostConfig.RestartPolicy = restart
	}

	return nil
}

// imageConfig returns the defaults of the image a container was made from.
// It returns nil when the image is no longer on the server.
func imageConfig(ctx context.Context, docker *client.Client, imageID string) (*ocispec.ImageConfig, error) {
	result, err := docker.ImageInspect(ctx, imageID)
	if cerrdefs.IsNotFound(err) {
		return nil, nil //nolint:nilnil // "no image" is a normal answer here, not a failure
	}

	if err != nil {
		return nil, classify(err, "inspecting old image")
	}

	if result.Config == nil {
		return nil, nil //nolint:nilnil // an image without config has no defaults to drop
	}

	return &result.Config.ImageConfig, nil
}

// dropImageDefaults removes the settings a container only has because its
// image had them. Docker copies an image's defaults into every container it
// creates; passing them on to a new container would pin them, so a newer
// image could never change its own command, environment or labels.
func dropImageDefaults(config *container.Config, image *ocispec.ImageConfig) {
	if image == nil {
		return
	}

	config.Env = slices.DeleteFunc(config.Env, func(entry string) bool {
		return slices.Contains(image.Env, entry)
	})

	if slices.Equal(config.Cmd, image.Cmd) {
		config.Cmd = nil
	}

	if slices.Equal(config.Entrypoint, image.Entrypoint) {
		config.Entrypoint = nil
	}

	if config.WorkingDir == image.WorkingDir {
		config.WorkingDir = ""
	}

	if config.User == image.User {
		config.User = ""
	}

	if config.StopSignal == image.StopSignal {
		config.StopSignal = ""
	}

	labels := maps.Clone(config.Labels)
	maps.DeleteFunc(labels, func(key, value string) bool {
		imageValue, isFromImage := image.Labels[key]

		return isFromImage && imageValue == value
	})
	config.Labels = labels

	volumes := maps.Clone(config.Volumes)
	maps.DeleteFunc(volumes, func(path string, _ struct{}) bool {
		_, isFromImage := image.Volumes[path]

		return isFromImage
	})
	config.Volumes = volumes
}

// networkingConfig rebuilds how the old container was attached to its
// networks: its main network and every network it was connected to later.
// Only what the user chose is kept; addresses Docker handed out are left
// for Docker to hand out again.
func networkingConfig(old container.InspectResponse) *network.NetworkingConfig {
	mode := old.HostConfig.NetworkMode
	if old.NetworkSettings == nil {
		return nil
	}

	// A container on the host's network, on none, or on another
	// container's network has no networks of its own to rebuild.
	isOnBridge := mode.IsBridge() || mode.IsDefault()
	if !mode.IsUserDefined() && !isOnBridge {
		return nil
	}

	endpoints := make(map[string]*network.EndpointSettings, len(old.NetworkSettings.Networks))

	for name, endpoint := range old.NetworkSettings.Networks {
		if endpoint == nil {
			continue
		}

		// Listed with nothing set: the default bridge takes no aliases,
		// and once other networks are listed Docker attaches a container
		// to the listed ones only.
		if isOnBridge && name == network.NetworkBridge {
			endpoints[name] = &network.EndpointSettings{}

			continue
		}

		// Docker adds the container's short ID as an alias. The new
		// container gets its own.
		aliases := slices.DeleteFunc(slices.Clone(endpoint.Aliases), func(alias string) bool {
			return len(old.ID) >= shortIDLength && alias == old.ID[:shortIDLength]
		})

		endpoints[name] = &network.EndpointSettings{
			IPAMConfig: endpoint.IPAMConfig,
			Links:      endpoint.Links,
			Aliases:    aliases,
			DriverOpts: endpoint.DriverOpts,
		}
	}

	// Nothing, or the default bridge alone: Docker does that by itself.
	_, hasBridge := endpoints[network.NetworkBridge]
	if len(endpoints) == 0 || (len(endpoints) == 1 && hasBridge) {
		return nil
	}

	return &network.NetworkingConfig{EndpointsConfig: endpoints}
}

// swap replaces the old container by the new one, and undoes itself when
// the new one cannot be created or started.
func swap(ctx context.Context, docker *client.Client, plan recreatePlan) (Created, error) {
	// The old container keeps a recognisable name while it waits, so a
	// person who finds it after a crash knows what it is.
	parkedName := plan.name + "-kaze-old-" + strings.ToLower(rand.Text()[:parkedSuffixLength])

	if plan.wasRunning {
		if _, err := docker.ContainerStop(ctx, plan.oldID, client.ContainerStopOptions{}); err != nil {
			return Created{}, classify(err, "stopping old container")
		}
	}

	if _, err := docker.ContainerRename(ctx, plan.oldID, client.ContainerRenameOptions{NewName: parkedName}); err != nil {
		return Created{}, errors.Join(classify(err, "renaming old container"), restore(ctx, docker, plan, false))
	}

	result, err := docker.ContainerCreate(ctx, plan.options)
	if err != nil {
		return Created{}, errors.Join(classify(err, "creating new container"), restore(ctx, docker, plan, true))
	}

	if plan.wasRunning {
		if _, err := docker.ContainerStart(ctx, result.ID, client.ContainerStartOptions{}); err != nil {
			failure := classify(err, "starting new container")

			_, removeErr := docker.ContainerRemove(ctx, result.ID, client.ContainerRemoveOptions{Force: true})
			if removeErr != nil {
				// The new container still holds the name, so the old one
				// cannot be put back. Both are left for a person to sort out.
				return Created{}, errors.Join(failure, classify(removeErr, "removing failed new container"))
			}

			return Created{}, errors.Join(failure, restore(ctx, docker, plan, true))
		}
	}

	created := Created{ID: result.ID, Warnings: append([]string{}, result.Warnings...)}

	// The new container is in place. Failing to delete the old one is not a
	// reason to report the whole edit as failed, so it becomes a warning.
	// Its anonymous volumes are kept: deleting data is never automatic.
	if _, err := docker.ContainerRemove(ctx, plan.oldID, client.ContainerRemoveOptions{}); err != nil {
		created.Warnings = append(created.Warnings,
			"The old container could not be removed and is still there as "+parkedName+".")
	}

	return created, nil
}

// restore puts the old container back: its name when wasRenamed is true,
// and running if it was running before.
func restore(ctx context.Context, docker *client.Client, plan recreatePlan, wasRenamed bool) error {
	if wasRenamed {
		_, err := docker.ContainerRename(ctx, plan.oldID, client.ContainerRenameOptions{NewName: plan.name})
		if err != nil {
			return classify(err, "restoring old container name")
		}
	}

	if !plan.wasRunning {
		return nil
	}

	if _, err := docker.ContainerStart(ctx, plan.oldID, client.ContainerStartOptions{}); err != nil {
		return classify(err, "restarting old container")
	}

	return nil
}
