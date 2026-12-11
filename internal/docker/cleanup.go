package docker

import (
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	cerrdefs "github.com/containerd/errdefs"
	"github.com/distribution/reference"
	"github.com/google/uuid"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/client"
)

// KeepLabel set to "true" on a container, an image or a network keeps it
// from every cleanup.
const KeepLabel = "kaze.keep"

// MinStoppedAge is how long a container stays after it stopped, whatever
// a plan says: Kaze or a person may have stopped it for a moment, such as
// for a backup or while Compose makes it again.
const MinStoppedAge = 10 * time.Minute

// predefinedNetworks are Docker's own networks, which cannot be removed.
var predefinedNetworks = []string{"bridge", "host", "none", "ingress", "docker_gwbridge"}

// CleanupRules say what a cleanup removes. Volumes are never removed.
type CleanupRules struct {
	// Containers removes stopped containers that stopped at least
	// ContainerAge ago, and never less than MinStoppedAge ago.
	Containers   bool
	ContainerAge time.Duration
	// Images removes images no container uses, made at least ImageAge ago:
	// every such image when AllImages is set, only those without a name
	// otherwise.
	Images    bool
	AllImages bool
	ImageAge  time.Duration
	// BuildCache removes build cache not used for BuildCacheAge.
	BuildCache    bool
	BuildCacheAge time.Duration
	// Networks removes networks no container uses.
	Networks bool
	// KeptImages are image names, as a Compose file writes them, that stay
	// even when no container uses them.
	KeptImages []string
}

// UnusedItem is one thing a cleanup removes.
type UnusedItem struct {
	ID string
	// Name is the container's or network's name, or an image's first name;
	// a short ID for an image that has none.
	Name string
	// Size is an image's size in bytes, shared layers included; 0 for the
	// others.
	Size int64
	// references are an image's names and digests: an image with names in
	// several repositories goes one name at a time.
	references []string
}

// Unused is what a cleanup removes from one server.
type Unused struct {
	Containers []UnusedItem
	Images     []UnusedItem
	Networks   []UnusedItem
	// BuildCacheRecords and BuildCacheSize are the build cache entries
	// that go, and their bytes.
	BuildCacheRecords int
	BuildCacheSize    int64
}

// MaxSize is the most space removing it all can free: images that share
// layers free less.
func (u Unused) MaxSize() int64 {
	size := u.BuildCacheSize
	for _, image := range u.Images {
		size += image.Size
	}

	return size
}

// IsEmpty reports whether there is nothing to remove.
func (u Unused) IsEmpty() bool {
	return len(u.Containers) == 0 && len(u.Images) == 0 && len(u.Networks) == 0 && u.BuildCacheRecords == 0
}

// CleanupResult is what a cleanup did on one server.
type CleanupResult struct {
	Removed Unused
	// SpaceReclaimed is in bytes: what the images and build cache took
	// before and after. Containers' own files are not counted.
	SpaceReclaimed int64
	// Failures say, one each, what could not be removed and why.
	Failures []string
}

// FindUnused returns what a cleanup with these rules would remove from a
// server now, without removing anything.
func (s *Service) FindUnused(ctx context.Context, serverID uuid.UUID, rules CleanupRules, now time.Time) (Unused, error) {
	docker, err := s.connector.Client(ctx, serverID)
	if err != nil {
		return Unused{}, err
	}

	return findUnused(ctx, docker, rules, now)
}

// Cleanup removes what FindUnused finds, one thing at a time with pause
// between them, so the server's disk is never flooded the way one large
// prune floods it. It goes on past what it cannot remove; the failures are
// in the result. An error means it could not start or was stopped by ctx.
func (s *Service) Cleanup(
	ctx context.Context,
	serverID uuid.UUID,
	rules CleanupRules,
	now time.Time,
	pause time.Duration,
) (CleanupResult, error) {
	docker, err := s.connector.Client(ctx, serverID)
	if err != nil {
		return CleanupResult{}, err
	}

	unused, err := findUnused(ctx, docker, rules, now)
	if err != nil {
		return CleanupResult{}, err
	}

	var result CleanupResult

	imagesBefore, isMeasured := imagesSize(ctx, docker, len(unused.Images) > 0)

	steps := []struct {
		kind    string
		items   []UnusedItem
		removed *[]UnusedItem
		remove  func(context.Context, UnusedItem) error
	}{
		{"Container", unused.Containers, &result.Removed.Containers, func(ctx context.Context, item UnusedItem) error {
			_, err := docker.ContainerRemove(ctx, item.ID, client.ContainerRemoveOptions{})

			return err
		}},
		{"Image", unused.Images, &result.Removed.Images, func(ctx context.Context, item UnusedItem) error {
			return removeImage(ctx, docker, item)
		}},
		{"Network", unused.Networks, &result.Removed.Networks, func(ctx context.Context, item UnusedItem) error {
			_, err := docker.NetworkRemove(ctx, item.ID, client.NetworkRemoveOptions{})

			return err
		}},
	}

	for _, step := range steps {
		removed, failures, err := removeEach(ctx, step.kind, step.items, pause, step.remove)

		*step.removed = removed

		result.Failures = append(result.Failures, failures...)

		if err != nil {
			return result, err
		}
	}

	if len(result.Removed.Images) > 0 {
		result.SpaceReclaimed += imagesFreed(ctx, docker, imagesBefore, isMeasured, result.Removed.Images)
	}

	if rules.BuildCache && unused.BuildCacheRecords > 0 {
		records, size, err := pruneBuildCache(ctx, docker, rules.BuildCacheAge)
		if err != nil {
			result.Failures = append(result.Failures, "Build cache: "+failureText(err))
		} else {
			result.Removed.BuildCacheRecords = records
			result.Removed.BuildCacheSize = size
			result.SpaceReclaimed += size
		}
	}

	return result, nil
}

// errInUse is what removing an image says when a container uses it again
// since it was listed.
var errInUse = errors.New("in use again")

// removeEach removes items one at a time, with pause before each. What is
// gone already, or in use again since it was listed, is not a failure:
// Docker calls a container that runs again, and a network a container
// joined, a conflict.
func removeEach(
	ctx context.Context,
	kind string,
	items []UnusedItem,
	pause time.Duration,
	remove func(context.Context, UnusedItem) error,
) (removed []UnusedItem, failures []string, err error) {
	for _, item := range items {
		if err := sleep(ctx, pause); err != nil {
			return removed, failures, err
		}

		callCtx, cancel := context.WithTimeout(ctx, callTimeout)
		err := remove(callCtx, item)

		cancel()

		switch {
		case err == nil:
			removed = append(removed, item)
		case cerrdefs.IsNotFound(err), errors.Is(err, errInUse), cerrdefs.IsConflict(err) && kind != "Image":
		default:
			failures = append(failures, kind+" "+item.Name+": "+failureText(err))
		}
	}

	return removed, failures, nil
}

// removeImage removes an unused image: each of its names first, as an
// image with names in several repositories cannot go by its ID, then the
// image. A name that was moved to another image since is left alone. A
// conflict is errInUse when a container uses the image again, and
// Docker's words otherwise.
func removeImage(ctx context.Context, docker *client.Client, item UnusedItem) error {
	untagged := false

	for _, name := range item.references {
		inspected, err := docker.ImageInspect(ctx, name)

		switch {
		case cerrdefs.IsNotFound(err):
			continue
		case err != nil:
			return err
		case inspected.ID != item.ID:
			continue
		}

		_, err = docker.ImageRemove(ctx, name, client.ImageRemoveOptions{PruneChildren: true})

		switch {
		case err == nil:
			untagged = true
		case cerrdefs.IsNotFound(err):
		case cerrdefs.IsConflict(err):
			return conflictOf(ctx, docker, item.ID, err)
		default:
			return err
		}
	}

	_, err := docker.ImageRemove(ctx, item.ID, client.ImageRemoveOptions{PruneChildren: true})

	switch {
	case err == nil:
		return nil
	case cerrdefs.IsNotFound(err) && untagged:
		// Its last name took it.
		return nil
	case cerrdefs.IsConflict(err):
		return conflictOf(ctx, docker, item.ID, err)
	default:
		return err
	}
}

// conflictOf is errInUse when a container uses an image, and err when
// none does.
func conflictOf(ctx context.Context, docker *client.Client, imageID string, err error) error {
	listed, listErr := docker.ContainerList(ctx, client.ContainerListOptions{
		All:     true,
		Filters: make(client.Filters).Add("ancestor", imageID),
	})
	if listErr == nil && len(listed.Items) > 0 {
		return errInUse
	}

	return err
}

func sleep(ctx context.Context, pause time.Duration) error {
	timer := time.NewTimer(pause)
	defer timer.Stop()

	select {
	case <-ctx.Done():
		return fmt.Errorf("cleanup stopped: %w", ctx.Err())
	case <-timer.C:
		return nil
	}
}

// imagesFreed is how much removing images freed: what the images took
// before and after, or the removed images' sizes when that is not known.
func imagesFreed(ctx context.Context, docker *client.Client, before int64, isMeasured bool, removed []UnusedItem) int64 {
	if after, isAfterMeasured := imagesSize(ctx, docker, true); isMeasured && isAfterMeasured {
		return max(0, before-after)
	}

	var size int64
	for _, item := range removed {
		size += item.Size
	}

	return size
}

func pruneBuildCache(ctx context.Context, docker *client.Client, age time.Duration) (records int, size int64, err error) {
	ctx, cancel := context.WithTimeout(ctx, slowTimeout)
	defer cancel()

	report, err := docker.BuildCachePrune(ctx, buildCachePruneOptions(age))
	if err != nil {
		return 0, 0, err
	}

	reclaimed := int64(min(report.Report.SpaceReclaimed, uint64(math.MaxInt64))) // #nosec G115 -- capped just here

	return len(report.Report.CachesDeleted), reclaimed, nil
}

func buildCachePruneOptions(age time.Duration) client.BuildCachePruneOptions {
	options := client.BuildCachePruneOptions{All: true}

	if age > 0 {
		options.Filters = client.Filters{}
		options.Filters.Add("until", strconv.FormatInt(int64(age/time.Hour), 10)+"h")
	}

	return options
}

// imagesSize returns how many bytes the images of a server take. It is
// only asked when want is set; isMeasured is false when it was not.
func imagesSize(ctx context.Context, docker *client.Client, want bool) (size int64, isMeasured bool) {
	if !want {
		return 0, false
	}

	ctx, cancel := context.WithTimeout(ctx, slowTimeout)
	defer cancel()

	usage, err := docker.DiskUsage(ctx, client.DiskUsageOptions{Images: true})
	if err != nil {
		return 0, false
	}

	return usage.Images.TotalSize, true
}

// failureText is a Docker error as a failure says it.
func failureText(err error) string {
	if refusal, ok := errors.AsType[*Error](classify(err, "cleanup")); ok {
		return refusal.Message
	}

	return err.Error()
}

func findUnused(ctx context.Context, docker *client.Client, rules CleanupRules, now time.Time) (Unused, error) {
	containers, err := listAll(ctx, docker)
	if err != nil {
		return Unused{}, err
	}

	going, usedImages, usedNetworks, err := sortContainers(ctx, docker, containers, rules, now)
	if err != nil {
		return Unused{}, err
	}

	unused := Unused{Containers: going}

	if rules.Images {
		if unused.Images, err = unusedImages(ctx, docker, rules, usedImages, now); err != nil {
			return Unused{}, err
		}
	}

	if rules.Networks {
		if unused.Networks, err = unusedNetworks(ctx, docker, usedNetworks); err != nil {
			return Unused{}, err
		}
	}

	if rules.BuildCache {
		if unused.BuildCacheRecords, unused.BuildCacheSize, err = unusedBuildCache(ctx, docker, rules.BuildCacheAge, now); err != nil {
			return Unused{}, err
		}
	}

	return unused, nil
}

// sortContainers returns the containers a cleanup removes, and the images
// and networks the containers that stay use.
func sortContainers(
	ctx context.Context,
	docker *client.Client,
	containers []container.Summary,
	rules CleanupRules,
	now time.Time,
) (unused []UnusedItem, usedImages, usedNetworks map[string]bool, err error) {
	usedImages = map[string]bool{}
	usedNetworks = map[string]bool{}

	for _, item := range containers {
		isGoing, err := isContainerUnused(ctx, docker, item, rules, now)
		if err != nil {
			return nil, nil, nil, err
		}

		if isGoing {
			unused = append(unused, UnusedItem{ID: item.ID, Name: containerName(item)})

			continue
		}

		usedImages[item.ImageID] = true

		if item.NetworkSettings == nil {
			continue
		}

		for name, endpoint := range item.NetworkSettings.Networks {
			usedNetworks[name] = true

			if endpoint != nil {
				usedNetworks[endpoint.NetworkID] = true
			}
		}
	}

	return unused, usedImages, usedNetworks, nil
}

func listAll(ctx context.Context, docker *client.Client) ([]container.Summary, error) {
	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()

	result, err := docker.ContainerList(ctx, client.ContainerListOptions{All: true})
	if err != nil {
		return nil, classify(err, "listing containers")
	}

	return result.Items, nil
}

// isContainerUnused reports whether a cleanup removes a container: it is
// stopped, and stopped long enough ago.
func isContainerUnused(
	ctx context.Context,
	docker *client.Client,
	item container.Summary,
	rules CleanupRules,
	now time.Time,
) (bool, error) {
	if !rules.Containers || item.Labels[KeepLabel] == "true" {
		return false, nil
	}

	if !slices.Contains(stoppedStates, item.State) {
		return false, nil
	}

	stoppedAt, err := stoppedAt(ctx, docker, item)
	if err != nil {
		return false, err
	}

	return now.Sub(stoppedAt) >= max(rules.ContainerAge, MinStoppedAge), nil
}

// stoppedStates are the states of a container that is not running.
var stoppedStates = []container.ContainerState{container.StateExited, container.StateCreated, container.StateDead}

// stoppedAt is when a container stopped; for one that never ran, when it
// was made. A container that is gone meanwhile counts as stopped now.
func stoppedAt(ctx context.Context, docker *client.Client, item container.Summary) (time.Time, error) {
	made := time.Unix(item.Created, 0)
	if item.State == container.StateCreated {
		return made, nil
	}

	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()

	inspected, err := docker.ContainerInspect(ctx, item.ID, client.ContainerInspectOptions{})
	if cerrdefs.IsNotFound(err) {
		return time.Now(), nil
	}

	if err != nil {
		return time.Time{}, classify(err, "inspecting container")
	}

	state := inspected.Container.State
	if state == nil {
		return made, nil
	}

	finished, err := time.Parse(time.RFC3339Nano, state.FinishedAt)
	if err != nil || finished.Year() <= 1 {
		return made, nil
	}

	return finished, nil
}

func unusedImages(
	ctx context.Context,
	docker *client.Client,
	rules CleanupRules,
	used map[string]bool,
	now time.Time,
) ([]UnusedItem, error) {
	callCtx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()

	result, err := docker.ImageList(callCtx, client.ImageListOptions{})
	if err != nil {
		return nil, classify(err, "listing images")
	}

	kept := map[string]bool{}

	for _, name := range rules.KeptImages {
		if normal := normalImageName(name); normal != "" {
			kept[normal] = true
		}
	}

	var images []UnusedItem

	for _, item := range result.Items {
		names := slices.DeleteFunc(slices.Clone(item.RepoTags), func(tag string) bool { return tag == "<none>:<none>" })

		switch {
		case used[item.ID], item.Labels[KeepLabel] == "true":
			continue
		case !rules.AllImages && len(names) > 0:
			continue
		case now.Sub(time.Unix(item.Created, 0)) < rules.ImageAge:
			continue
		case isKeptImage(kept, names, item.RepoDigests):
			continue
		}

		name := shortID(item.ID)
		if len(names) > 0 {
			name = names[0]
		}

		images = append(images, UnusedItem{
			ID:   item.ID,
			Name: name,
			Size: item.Size,
			references: slices.Concat(names, slices.DeleteFunc(slices.Clone(item.RepoDigests), func(digest string) bool {
				return strings.HasPrefix(digest, "<none>")
			})),
		})
	}

	return images, nil
}

func isKeptImage(kept map[string]bool, tags, digests []string) bool {
	for _, name := range slices.Concat(tags, digests) {
		if kept[normalImageName(name)] {
			return true
		}
	}

	return false
}

// normalImageName writes an image name one way: "nginx" and
// "docker.io/library/nginx:latest" are both "nginx:latest". It is "" for
// a name that is not one.
func normalImageName(name string) string {
	named, err := reference.ParseNormalizedNamed(name)
	if err != nil {
		return ""
	}

	return reference.FamiliarString(reference.TagNameOnly(named))
}

func unusedNetworks(ctx context.Context, docker *client.Client, used map[string]bool) ([]UnusedItem, error) {
	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()

	result, err := docker.NetworkList(ctx, client.NetworkListOptions{})
	if err != nil {
		return nil, classify(err, "listing networks")
	}

	var networks []UnusedItem

	for _, item := range result.Items {
		switch {
		case slices.Contains(predefinedNetworks, item.Name),
			item.Scope == "swarm",
			item.Labels[KeepLabel] == "true",
			used[item.ID], used[item.Name]:
			continue
		}

		networks = append(networks, UnusedItem{ID: item.ID, Name: item.Name})
	}

	return networks, nil
}

func unusedBuildCache(ctx context.Context, docker *client.Client, age time.Duration, now time.Time) (records int, size int64, err error) {
	ctx, cancel := context.WithTimeout(ctx, slowTimeout)
	defer cancel()

	usage, err := docker.DiskUsage(ctx, client.DiskUsageOptions{BuildCache: true, Verbose: true})
	if err != nil {
		return 0, 0, classify(err, "reading the build cache")
	}

	for _, record := range usage.BuildCache.Items {
		lastUsed := record.CreatedAt
		if record.LastUsedAt != nil {
			lastUsed = *record.LastUsedAt
		}

		if record.InUse || now.Sub(lastUsed) < age {
			continue
		}

		records++

		if !record.Shared {
			size += record.Size
		}
	}

	return records, size, nil
}

func containerName(item container.Summary) string {
	if len(item.Names) > 0 {
		return strings.TrimPrefix(item.Names[0], "/")
	}

	return shortID(item.ID)
}

func shortID(id string) string {
	id = strings.TrimPrefix(id, "sha256:")
	if len(id) > shortIDLength {
		return id[:shortIDLength]
	}

	return id
}
