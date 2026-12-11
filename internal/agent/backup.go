package agent

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"time"

	cerrdefs "github.com/containerd/errdefs"
	"github.com/moby/moby/api/pkg/stdcopy"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/mount"
	"github.com/moby/moby/client"

	"github.com/kychongdev/kaze/internal/bucket"
	"github.com/kychongdev/kaze/internal/tunnel"
)

const (
	// helperLabel marks the containers a backup or restore makes, so they
	// can be told from the server's own.
	helperLabel = "dev.kaze.backup-helper"
	// stoppedLabel, on a helper container that is never started, names the
	// containers a backup or restore stopped, so that an agent that died
	// meanwhile starts them again when it comes back.
	stoppedLabel = "dev.kaze.stopped"
	// labelOn is the value of a label that is set.
	labelOn = "true"
	// helperMount is where a helper container has the volume.
	helperMount = "/volume"
	// stopSeconds is how long a container gets to stop before a backup.
	stopSeconds = 30
	// backupCommandTimeout bounds the command run before a backup.
	backupCommandTimeout = 30 * time.Minute
	// maxCommandOutput caps the output of a failed command shown in the
	// dashboard.
	maxCommandOutput = 1024
	// daemonPrefix starts the message of every Docker error.
	daemonPrefix = "Error response from daemon: "
)

// serveBackup copies volumes to storage and says how each went.
func (a *Agent) serveBackup(ctx context.Context, stream *tunnel.Incoming) {
	serveWork(ctx, a, stream, "backup", tunnel.BackupHeader.Validate, a.backup, tunnel.WriteBackupResult)
}

// serveRestore copies a backup into a volume.
func (a *Agent) serveRestore(ctx context.Context, stream *tunnel.Incoming) {
	serveWork(ctx, a, stream, "restore", tunnel.RestoreHeader.Validate, a.restore, tunnel.WriteRestoreResult)
}

// serveWork serves a backup or restore stream: it reads and checks the
// header, does the work and sends its result.
func serveWork[H, R any](
	ctx context.Context,
	a *Agent,
	stream *tunnel.Incoming,
	what string,
	validate func(H) error,
	work func(context.Context, H) R,
	write func(io.Writer, R) error,
) {
	var header H
	if err := json.Unmarshal(stream.Header, &header); err != nil || validate(header) != nil {
		a.refuse(ctx, stream, "The "+what+" request is not one this agent understands.")

		return
	}

	// It counts as a Compose command: an upgrade or reboot in the middle
	// would leave stopped containers stopped.
	if !a.gate.beginCommand() {
		a.refuse(ctx, stream, "The agent is upgrading or rebooting its server. Try again when it is done.")

		return
	}

	defer a.gate.endCommand()

	kaze, ctx, cancel, ok := a.acceptWork(ctx, stream)
	if !ok {
		return
	}

	defer cancel()
	defer func() { _ = kaze.Close() }()

	if err := write(kaze, work(ctx, header)); err != nil {
		a.logger.DebugContext(ctx, "kaze left before the "+what+" ended", slog.Any("error", err))
	}
}

// acceptWork accepts a stream whose work ends when Kaze closes it: the
// returned context is cancelled then.
func (a *Agent) acceptWork(ctx context.Context, stream *tunnel.Incoming) (io.ReadWriteCloser, context.Context, context.CancelFunc, bool) {
	kaze, err := stream.Accept()
	if err != nil {
		a.logger.DebugContext(ctx, "accepting stream", slog.String("type", stream.Type.String()), slog.Any("error", err))

		return nil, ctx, func() {}, false
	}

	ctx, cancel := context.WithCancel(ctx)

	// Kaze sends nothing after the header; the read ends when it closes
	// the stream.
	go func() {
		_, _ = io.Copy(io.Discard, kaze)

		cancel()
	}()

	return kaze, ctx, cancel, true
}

func (a *Agent) backup(ctx context.Context, header tunnel.BackupHeader) (result tunnel.BackupResult) {
	storage, err := bucket.Open(header.Storage)
	if err != nil {
		return tunnel.BackupResult{Error: "The storage settings cannot be used: " + err.Error()}
	}

	if err := a.ensureImage(ctx, header.HelperImage); err != nil {
		return tunnel.BackupResult{Error: err.Error()}
	}

	names := make([]string, 0, len(header.Volumes))
	for _, volume := range header.Volumes {
		names = append(names, volume.Volume)
	}

	switch header.Mode {
	case tunnel.BackupStopContainers:
		stopped, err := a.stopUsers(ctx, header.HelperImage, names)

		defer func() {
			if err := a.startAgain(context.WithoutCancel(ctx), stopped); err != nil {
				result.Error = err.Error()
			}
		}()

		if err != nil {
			result.Error = err.Error()

			return result
		}
	case tunnel.BackupRunCommand:
		if err := a.runBackupCommand(ctx, header.Container, header.Command); err != nil {
			return tunnel.BackupResult{Error: err.Error()}
		}
	}

	for _, volume := range header.Volumes {
		size, err := a.copyOut(ctx, storage, header, volume)

		entry := tunnel.VolumeResult{Volume: volume.Volume, Size: size}
		if err != nil {
			entry.Error = err.Error()
		}

		result.Volumes = append(result.Volumes, entry)
	}

	return result
}

// copyOut packs one volume and stores it at its key.
func (a *Agent) copyOut(ctx context.Context, storage *bucket.Bucket, header tunnel.BackupHeader, volume tunnel.BackupVolume) (int64, error) {
	if err := a.volumeExists(ctx, volume.Volume); err != nil {
		return 0, err
	}

	helper, err := a.makeHelper(ctx, header.HelperImage, volume.Volume, true)
	if err != nil {
		return 0, err
	}

	defer a.removeHelper(context.WithoutCancel(ctx), helper)

	copied, err := a.docker.CopyFromContainer(ctx, helper, client.CopyFromContainerOptions{SourcePath: helperMount})
	if err != nil {
		return 0, dockerSaid("reading the volume", err)
	}

	defer func() { _ = copied.Content.Close() }()

	packed, writer := io.Pipe()
	packing := make(chan error, 1)

	go func() {
		packing <- pack(writer, copied.Content, header.Recipient)
	}()

	size, putErr := storage.Put(ctx, volume.Key, packed)
	// Stops the packing if the upload ended first.
	_ = packed.CloseWithError(errors.New("the upload ended"))
	packErr := <-packing

	switch {
	case packErr != nil && putErr != nil && ctx.Err() == nil:
		return 0, fmt.Errorf("reading the volume failed: %w", packErr)
	case putErr != nil:
		return 0, errors.New(bucket.Describe(putErr))
	case packErr != nil:
		return 0, fmt.Errorf("reading the volume failed: %w", packErr)
	}

	return size, nil
}

// pack writes the tar from source, compressed and encrypted, to writer
// and closes it.
func pack(writer *io.PipeWriter, source io.Reader, recipient string) error {
	packer, err := bucket.Pack(writer, recipient)
	if err == nil {
		_, err = io.Copy(packer, source)
		if err == nil {
			err = packer.Close()
		}
	}

	_ = writer.CloseWithError(err)

	return err
}

func (a *Agent) restore(ctx context.Context, header tunnel.RestoreHeader) tunnel.RestoreResult {
	exists, err := a.prepareRestore(ctx, header)
	if err != nil {
		return tunnel.RestoreResult{Error: err.Error()}
	}

	// Before a volume is emptied, the whole backup is read once: one that
	// is cut short or broken fails while the volume is still whole. It
	// costs a second download.
	if exists {
		if err := checkWhole(ctx, header); err != nil {
			return tunnel.RestoreResult{Error: err.Error() + ". The volume was not changed"}
		}
	}

	// The backup is opened before anything in the volume changes: a wrong
	// key or a missing backup leaves the volume as it was.
	content, counted, err := openBackup(ctx, header)
	if err != nil {
		return tunnel.RestoreResult{Error: err.Error()}
	}

	defer func() { _ = content.Close() }()

	if exists {
		err = a.replaceContents(ctx, header, content)
	} else if _, err = a.docker.VolumeCreate(ctx, client.VolumeCreateOptions{Name: header.Volume}); err != nil {
		err = dockerSaid("making the volume", err)
	} else if err = a.copyIn(ctx, header, content); err != nil {
		err = fmt.Errorf("%w. The new volume %s holds part of the backup: remove it, or restore again", err, header.Volume)
	}

	if err != nil {
		return tunnel.RestoreResult{Error: err.Error()}
	}

	return tunnel.RestoreResult{Size: counted.count}
}

// prepareRestore pulls the helper image and says whether the volume
// exists, which needs Overwrite.
func (a *Agent) prepareRestore(ctx context.Context, header tunnel.RestoreHeader) (bool, error) {
	if err := a.ensureImage(ctx, header.HelperImage); err != nil {
		return false, err
	}

	exists, err := a.isVolume(ctx, header.Volume)
	if err != nil {
		return false, err
	}

	if exists && !header.Overwrite {
		return true, errors.New("a volume named " + header.Volume + " exists already. " +
			"Choose another name, or replace what it holds")
	}

	return exists, nil
}

// openBackup reads the backup from storage, decrypted and decompressed.
// Closing the result closes the download too.
func openBackup(ctx context.Context, header tunnel.RestoreHeader) (io.ReadCloser, *countingReader, error) {
	storage, err := bucket.Open(header.Storage)
	if err != nil {
		return nil, nil, fmt.Errorf("the storage settings cannot be used: %w", err)
	}

	object, err := storage.Get(ctx, header.Key)
	if err != nil {
		return nil, nil, errors.New(bucket.Describe(err))
	}

	counted := &countingReader{reader: object}

	content, err := bucket.Unpack(counted, header.Identity)
	if err != nil {
		_ = object.Close()

		if errors.Is(err, bucket.ErrWrongKey) {
			return nil, nil, errors.New("the backup was encrypted with another key than this destination's")
		}

		return nil, nil, fmt.Errorf("the backup cannot be read: %w", err)
	}

	return &closeBoth{ReadCloser: content, other: object}, counted, nil
}

// checkWhole reads a backup to its end, decrypted, decompressed and its
// tar walked, and fails when any of that does.
func checkWhole(ctx context.Context, header tunnel.RestoreHeader) error {
	content, _, err := openBackup(ctx, header)
	if err != nil {
		return err
	}

	defer func() { _ = content.Close() }()

	files := tar.NewReader(content)

	for {
		_, err := files.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}

		if err == nil {
			_, err = io.Copy(io.Discard, files) // #nosec G110 -- reading the whole backup is the point, and nothing of it is kept
		}

		if err != nil {
			if ctx.Err() != nil {
				return errors.New("reading the backup was cancelled")
			}

			return fmt.Errorf("the backup cannot be read to its end: %w", err)
		}
	}
}

// replaceContents stops the containers that use the volume, empties it,
// unpacks the backup into it and starts the containers again. When that
// fails once the volume is being emptied, the containers stay stopped:
// their volume holds part of the backup, and an app started on it could
// write over what is left or take it as whole.
func (a *Agent) replaceContents(ctx context.Context, header tunnel.RestoreHeader, content io.Reader) (err error) {
	stopped, err := a.stopUsers(ctx, header.HelperImage, []string{header.Volume})
	isEmptied := false

	defer func() {
		if isEmptied && err != nil {
			a.forgetStopped(context.WithoutCancel(ctx), stopped)
			err = fmt.Errorf("%w. The volume holds part of the backup. %s Restore again", err, stopped.leftStopped())

			return
		}

		if startErr := a.startAgain(context.WithoutCancel(ctx), stopped); startErr != nil && err == nil {
			err = startErr
		}
	}()

	if err != nil {
		return err
	}

	isEmptied = true

	if err := a.emptyVolume(ctx, header.HelperImage, header.Volume); err != nil {
		return err
	}

	return a.copyIn(ctx, header, content)
}

// closeBoth closes a reader and the one it reads from.
type closeBoth struct {
	io.ReadCloser

	other io.Closer
}

func (c *closeBoth) Close() error {
	return errors.Join(c.ReadCloser.Close(), c.other.Close())
}

// copyIn unpacks the tar of a backup into the volume.
func (a *Agent) copyIn(ctx context.Context, header tunnel.RestoreHeader, content io.Reader) error {
	helper, err := a.makeHelper(ctx, header.HelperImage, header.Volume, false)
	if err != nil {
		return err
	}

	defer a.removeHelper(context.WithoutCancel(ctx), helper)

	// The tar holds the folder "volume", which lands on the mount.
	_, err = a.docker.CopyToContainer(ctx, helper, client.CopyToContainerOptions{
		DestinationPath: "/",
		Content:         content,
		CopyUIDGID:      true,
	})
	if err != nil {
		return dockerSaid("writing the volume", err)
	}

	return nil
}

// emptyVolume removes everything a volume holds.
func (a *Agent) emptyVolume(ctx context.Context, image, volume string) error {
	helper, err := a.makeHelper(ctx, image, volume, false, "find", helperMount, "-mindepth", "1", "-delete")
	if err != nil {
		return err
	}

	defer a.removeHelper(context.WithoutCancel(ctx), helper)

	waited := a.docker.ContainerWait(ctx, helper, client.ContainerWaitOptions{Condition: container.WaitConditionNextExit})

	if _, err := a.docker.ContainerStart(ctx, helper, client.ContainerStartOptions{}); err != nil {
		return dockerSaid("emptying the volume", err)
	}

	select {
	case response := <-waited.Result:
		if response.StatusCode != 0 {
			return fmt.Errorf("emptying the volume failed with exit code %d", response.StatusCode)
		}

		return nil
	case err := <-waited.Error:
		return dockerSaid("emptying the volume", err)
	}
}

// makeHelper creates, and does not start, a container with the volume
// mounted. Docker copies files in and out of a container that is not
// running, so most helpers never run.
func (a *Agent) makeHelper(ctx context.Context, image, volume string, isReadOnly bool, command ...string) (string, error) {
	if len(command) == 0 {
		command = []string{"true"}
	}

	created, err := a.docker.ContainerCreate(ctx, client.ContainerCreateOptions{
		Config: &container.Config{
			Image:           image,
			Cmd:             command,
			Labels:          map[string]string{helperLabel: labelOn},
			NetworkDisabled: true,
		},
		HostConfig: &container.HostConfig{
			Mounts: []mount.Mount{{
				Type:     mount.TypeVolume,
				Source:   volume,
				Target:   helperMount,
				ReadOnly: isReadOnly,
			}},
		},
	})
	if err != nil {
		return "", dockerSaid("making the helper container", err)
	}

	return created.ID, nil
}

func (a *Agent) removeHelper(ctx context.Context, id string) {
	if _, err := a.docker.ContainerRemove(ctx, id, client.ContainerRemoveOptions{Force: true, RemoveVolumes: false}); err != nil {
		a.logger.WarnContext(ctx, "removing a backup helper container", slog.String("container", id), slog.Any("error", err))
	}
}

// ensureImage pulls the helper image when the server does not have it.
func (a *Agent) ensureImage(ctx context.Context, image string) error {
	if _, err := a.docker.ImageInspect(ctx, image); err == nil {
		return nil
	} else if !cerrdefs.IsNotFound(err) {
		return dockerSaid("looking for the helper image "+image, err)
	}

	pulling, err := a.docker.ImagePull(ctx, image, client.ImagePullOptions{})
	if err != nil {
		return dockerSaid("pulling the helper image "+image, err)
	}

	defer func() { _ = pulling.Close() }()

	if err := pulling.Wait(ctx); err != nil {
		return dockerSaid("pulling the helper image "+image, err)
	}

	return nil
}

func (a *Agent) isVolume(ctx context.Context, name string) (bool, error) {
	_, err := a.docker.VolumeInspect(ctx, name, client.VolumeInspectOptions{})

	switch {
	case err == nil:
		return true, nil
	case cerrdefs.IsNotFound(err):
		return false, nil
	default:
		return false, dockerSaid("looking for the volume", err)
	}
}

func (a *Agent) volumeExists(ctx context.Context, name string) error {
	exists, err := a.isVolume(ctx, name)
	if err != nil {
		return err
	}

	if !exists {
		return errors.New("there is no volume named " + name + " on this server")
	}

	return nil
}

// stoppedSet is the containers a backup or restore stopped, and the
// marker that names them in Docker until they are started again.
type stoppedSet struct {
	ids    []string
	names  []string
	marker string
}

// leftStopped says which containers were left stopped, as a sentence.
func (s stoppedSet) leftStopped() string {
	if len(s.names) == 0 {
		return "No container used it."
	}

	return "Its containers were left stopped: " + strings.Join(s.names, ", ") + "."
}

// stopUsers stops the running containers that use any of the volumes and
// returns them, also when stopping one failed, so they can be started
// again. Before it stops any, it leaves a marker that names them, so an
// agent that dies before starting them starts them when it is back.
func (a *Agent) stopUsers(ctx context.Context, image string, volumes []string) (stoppedSet, error) {
	listed, err := a.docker.ContainerList(ctx, client.ContainerListOptions{
		Filters: make(client.Filters).Add("volume", volumes...).Add("status", "running"),
	})
	if err != nil {
		return stoppedSet{}, dockerSaid("listing the containers that use the volumes", err)
	}

	var users []container.Summary

	for _, item := range listed.Items {
		if item.Labels[helperLabel] == "" {
			users = append(users, item)
		}
	}

	var stopped stoppedSet

	if len(users) == 0 {
		return stopped, nil
	}

	ids := make([]string, 0, len(users))
	for _, item := range users {
		ids = append(ids, item.ID)
	}

	if stopped.marker, err = a.markStopped(ctx, image, ids); err != nil {
		return stopped, err
	}

	timeout := stopSeconds

	for _, item := range users {
		if _, err := a.docker.ContainerStop(ctx, item.ID, client.ContainerStopOptions{Timeout: &timeout}); err != nil {
			return stopped, dockerSaid("stopping "+containerName(item), err)
		}

		stopped.ids = append(stopped.ids, item.ID)
		stopped.names = append(stopped.names, containerName(item))
	}

	return stopped, nil
}

// markStopped makes a helper container, never started, whose label names
// the containers about to be stopped.
func (a *Agent) markStopped(ctx context.Context, image string, ids []string) (string, error) {
	created, err := a.docker.ContainerCreate(ctx, client.ContainerCreateOptions{
		Config: &container.Config{
			Image:           image,
			Cmd:             []string{"true"},
			Labels:          map[string]string{helperLabel: labelOn, stoppedLabel: strings.Join(ids, ",")},
			NetworkDisabled: true,
		},
	})
	if err != nil {
		return "", dockerSaid("noting the containers to stop", err)
	}

	return created.ID, nil
}

// startAgain starts the containers stopUsers stopped, and removes their
// marker.
func (a *Agent) startAgain(ctx context.Context, stopped stoppedSet) error {
	var failed []string

	for _, id := range stopped.ids {
		if _, err := a.docker.ContainerStart(ctx, id, client.ContainerStartOptions{}); err != nil {
			a.logger.WarnContext(ctx, "starting a container again after a backup", slog.String("container", id), slog.Any("error", err))
			failed = append(failed, shortID(id))
		}
	}

	a.forgetStopped(ctx, stopped)

	if len(failed) > 0 {
		return errors.New("these containers did not start again: " + strings.Join(failed, ", "))
	}

	return nil
}

// forgetStopped removes the marker of stopped containers, leaving them as
// they are.
func (a *Agent) forgetStopped(ctx context.Context, stopped stoppedSet) {
	if stopped.marker != "" {
		a.removeHelper(ctx, stopped.marker)
	}
}

// cleanUpAfterBackups starts the containers a backup or restore stopped
// when the agent died before starting them, and removes the helper
// containers left behind. It runs when the agent starts, before any
// backup or restore.
func (a *Agent) cleanUpAfterBackups(ctx context.Context) {
	listed, err := a.docker.ContainerList(ctx, client.ContainerListOptions{
		All:     true,
		Filters: make(client.Filters).Add("label", helperLabel),
	})
	if err != nil {
		a.logger.WarnContext(ctx, "looking for backup helper containers", slog.Any("error", err))

		return
	}

	for _, item := range listed.Items {
		if ids := item.Labels[stoppedLabel]; ids != "" {
			stopped := stoppedSet{ids: strings.Split(ids, ",")}
			if err := a.startAgain(ctx, stopped); err != nil {
				a.logger.WarnContext(ctx, "starting containers a backup stopped", slog.Any("error", err))
			}
		}

		a.removeHelper(ctx, item.ID)
	}
}

// runBackupCommand runs the command a plan asks for before its backup,
// with sh -c in the container, and fails when it exits with another code
// than 0.
func (a *Agent) runBackupCommand(ctx context.Context, containerName, command string) error {
	ctx, cancel := context.WithTimeout(ctx, backupCommandTimeout)
	defer cancel()

	created, err := a.docker.ExecCreate(ctx, containerName, client.ExecCreateOptions{
		Cmd:          []string{"sh", "-c", command},
		AttachStdout: true,
		AttachStderr: true,
	})
	if err != nil {
		return dockerSaid("starting the command before the backup", err)
	}

	attached, err := a.docker.ExecAttach(ctx, created.ID, client.ExecAttachOptions{})
	if err != nil {
		return dockerSaid("starting the command before the backup", err)
	}

	defer attached.Close()

	output := &cappedBuffer{limit: maxCommandOutput}

	if _, err := stdcopy.StdCopy(output, output, attached.Reader); err != nil && ctx.Err() == nil {
		return fmt.Errorf("reading the output of the command before the backup: %w", err)
	}

	if ctx.Err() != nil {
		return errors.New("the command before the backup did not end within 30 minutes")
	}

	inspected, err := a.docker.ExecInspect(ctx, created.ID, client.ExecInspectOptions{})
	if err != nil {
		return dockerSaid("checking the command before the backup", err)
	}

	if inspected.ExitCode != 0 {
		said := strings.TrimSpace(string(bytes.ToValidUTF8(output.Bytes(), nil)))
		if said == "" {
			said = "it printed nothing"
		}

		return fmt.Errorf("the command before the backup exited with code %d: %s", inspected.ExitCode, said)
	}

	return nil
}

// dockerSaid wraps a Docker error in words for the dashboard.
func dockerSaid(doing string, err error) error {
	if errors.Is(err, context.Canceled) {
		return errors.New(doing + " was cancelled")
	}

	return fmt.Errorf("%s failed: %s", doing, strings.TrimPrefix(err.Error(), daemonPrefix))
}

func containerName(item container.Summary) string {
	if len(item.Names) > 0 {
		return strings.TrimPrefix(item.Names[0], "/")
	}

	return shortID(item.ID)
}

func shortID(id string) string {
	if len(id) > 12 {
		return id[:12]
	}

	return id
}

// countingReader counts the bytes read through it.
type countingReader struct {
	reader io.Reader
	count  int64
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.reader.Read(p)
	c.count += int64(n)

	return n, err //nolint:wrapcheck // a reader passes its source's errors on
}

// cappedBuffer keeps the first limit bytes written to it and drops the
// rest.
type cappedBuffer struct {
	bytes.Buffer

	limit int
}

func (c *cappedBuffer) Write(p []byte) (int, error) {
	if room := c.limit - c.Len(); room > 0 {
		c.Buffer.Write(p[:min(room, len(p))])
	}

	return len(p), nil
}
