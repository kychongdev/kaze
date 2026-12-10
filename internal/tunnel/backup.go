package tunnel

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strings"
)

// maxBackupResultBytes caps the one line an agent answers a backup or
// restore with.
const maxBackupResultBytes = 64 << 10

// maxBackupVolumes caps how many volumes one backup stream copies.
const maxBackupVolumes = 64

// maxBackupCommandBytes caps the command run before a backup.
const maxBackupCommandBytes = 4 << 10

// ErrInvalidBackup is returned by BackupHeader.Validate and
// RestoreHeader.Validate.
var ErrInvalidBackup = errors.New("tunnel: invalid backup")

var (
	// volumePattern is what Docker accepts as a volume name.
	volumePattern = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,254}$`)
	// imagePattern is a loose check of an image reference.
	imagePattern = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.:/@-]{0,254}$`)
)

// Storage is where backups go: an S3-compatible bucket. The keys travel
// for one stream only; the agent does not keep them and never logs them.
type Storage struct {
	// Endpoint is the host and optional port, such as "s3.amazonaws.com".
	Endpoint string `json:"endpoint"`
	// Secure is true for HTTPS.
	Secure    bool   `json:"secure"`
	Region    string `json:"region,omitempty"`
	Bucket    string `json:"bucket"`
	AccessKey string `json:"access_key"`
	SecretKey string `json:"secret_key"`
}

func (s Storage) validate() error {
	if s.Endpoint == "" || s.Bucket == "" || s.AccessKey == "" || s.SecretKey == "" {
		return fmt.Errorf("%w: storage is incomplete", ErrInvalidBackup)
	}

	return nil
}

// Backup modes: what happens to the containers using a volume while it is
// copied.
const (
	// BackupWhileRunning copies the volume while its containers run.
	BackupWhileRunning = "running"
	// BackupStopContainers stops the running containers that use the
	// volumes, copies them and starts the containers again.
	BackupStopContainers = "stop"
	// BackupRunCommand runs a command in a container first, such as a
	// database dump into the volume, then copies the volumes.
	BackupRunCommand = "command"
)

// BackupHeader is the header of a backup stream, which Kaze opens. The
// agent copies each volume as a tar file, compressed with zstd and
// encrypted with age to Recipient, to its key in the storage. The data
// never passes through Kaze.
type BackupHeader struct {
	Storage Storage `json:"storage"`
	// Recipient is the age public key backups are encrypted to.
	Recipient string         `json:"recipient"`
	Volumes   []BackupVolume `json:"volumes"`
	// Mode is one of the Backup* modes.
	Mode string `json:"mode"`
	// Container and Command are the command BackupRunCommand runs, with
	// sh -c in that container.
	Container string `json:"container,omitempty"`
	Command   string `json:"command,omitempty"`
	// HelperImage is the image of the container the volume is mounted in
	// while it is copied. The agent pulls it when it is missing.
	HelperImage string `json:"helper_image"`
}

// BackupVolume is one volume to copy and the key to copy it to.
type BackupVolume struct {
	Volume string `json:"volume"`
	Key    string `json:"key"`
}

// Validate checks what an agent must not take on trust.
func (h BackupHeader) Validate() error {
	if err := h.Storage.validate(); err != nil {
		return err
	}

	if !strings.HasPrefix(h.Recipient, "age1pq1") {
		return fmt.Errorf("%w: recipient is not an age public key", ErrInvalidBackup)
	}

	if err := h.validateVolumes(); err != nil {
		return err
	}

	if err := h.validateMode(); err != nil {
		return err
	}

	if !imagePattern.MatchString(h.HelperImage) {
		return fmt.Errorf("%w: helper image", ErrInvalidBackup)
	}

	return nil
}

func (h BackupHeader) validateVolumes() error {
	if len(h.Volumes) == 0 || len(h.Volumes) > maxBackupVolumes {
		return fmt.Errorf("%w: %d volumes", ErrInvalidBackup, len(h.Volumes))
	}

	for _, volume := range h.Volumes {
		if !volumePattern.MatchString(volume.Volume) || volume.Key == "" {
			return fmt.Errorf("%w: volume %q", ErrInvalidBackup, volume.Volume)
		}
	}

	return nil
}

func (h BackupHeader) validateMode() error {
	switch h.Mode {
	case BackupWhileRunning, BackupStopContainers:
		return nil
	case BackupRunCommand:
		if !containerRefPattern.MatchString(h.Container) || h.Command == "" || len(h.Command) > maxBackupCommandBytes {
			return fmt.Errorf("%w: command", ErrInvalidBackup)
		}

		return nil
	default:
		return fmt.Errorf("%w: mode %q", ErrInvalidBackup, h.Mode)
	}
}

// BackupResult is the one line of JSON an agent answers an accepted backup
// stream with, once every volume is copied or has failed. Error says why
// nothing was copied, such as a command that failed; the errors of single
// volumes are in Volumes. Every error is in words and holds no secrets.
type BackupResult struct {
	Volumes []VolumeResult `json:"volumes,omitempty"`
	Error   string         `json:"error,omitempty"`
}

// VolumeResult is how the copy of one volume went.
type VolumeResult struct {
	Volume string `json:"volume"`
	// Size is the number of bytes stored.
	Size  int64  `json:"size,omitempty"`
	Error string `json:"error,omitempty"`
}

// RestoreHeader is the header of a restore stream, which Kaze opens. The
// agent reads the backup at Key, decrypts it with Identity and unpacks it
// into Volume. The volume is made when it does not exist. When it exists,
// Overwrite must be set: its running containers are stopped, its files
// removed, the backup unpacked, and the containers started again.
type RestoreHeader struct {
	Storage Storage `json:"storage"`
	// Identity is the age secret key the backup was encrypted to.
	Identity    string `json:"identity"`
	Key         string `json:"key"`
	Volume      string `json:"volume"`
	Overwrite   bool   `json:"overwrite,omitempty"`
	HelperImage string `json:"helper_image"`
}

// Validate checks what an agent must not take on trust.
func (h RestoreHeader) Validate() error {
	if err := h.Storage.validate(); err != nil {
		return err
	}

	if !strings.HasPrefix(h.Identity, "AGE-SECRET-KEY-PQ-1") {
		return fmt.Errorf("%w: identity is not an age secret key", ErrInvalidBackup)
	}

	if h.Key == "" || !volumePattern.MatchString(h.Volume) {
		return fmt.Errorf("%w: key or volume", ErrInvalidBackup)
	}

	if !imagePattern.MatchString(h.HelperImage) {
		return fmt.Errorf("%w: helper image", ErrInvalidBackup)
	}

	return nil
}

// RestoreResult is the one line of JSON an agent answers an accepted
// restore stream with.
type RestoreResult struct {
	// Size is the number of bytes read from storage.
	Size  int64  `json:"size,omitempty"`
	Error string `json:"error,omitempty"`
}

// WriteBackupResult sends the result of a backup.
func WriteBackupResult(w io.Writer, result BackupResult) error {
	return writeResultLine(w, result, BackupResult{Error: "the backup failed; the agent's log says why"})
}

// ReadBackupResult reads what WriteBackupResult sent.
func ReadBackupResult(r io.Reader) (BackupResult, error) {
	return readResultLine[BackupResult](r)
}

// WriteRestoreResult sends the result of a restore.
func WriteRestoreResult(w io.Writer, result RestoreResult) error {
	return writeResultLine(w, result, RestoreResult{Error: "the restore failed; the agent's log says why"})
}

// ReadRestoreResult reads what WriteRestoreResult sent.
func ReadRestoreResult(r io.Reader) (RestoreResult, error) {
	return readResultLine[RestoreResult](r)
}

// writeResultLine sends result as one line of JSON, or fallback when it is
// too long.
func writeResultLine[T any](w io.Writer, result, fallback T) error {
	encoded, err := json.Marshal(result)
	if err != nil {
		return fmt.Errorf("encoding result: %w", err)
	}

	if len(encoded) >= maxBackupResultBytes {
		encoded, _ = json.Marshal(fallback) //nolint:errchkjson // fixed strings
	}

	if _, err := w.Write(append(encoded, '\n')); err != nil {
		return fmt.Errorf("writing result: %w", err)
	}

	return nil
}

func readResultLine[T any](r io.Reader) (T, error) {
	var result T

	line, err := bufio.NewReaderSize(io.LimitReader(r, maxBackupResultBytes), maxBackupResultBytes).ReadBytes('\n')
	if err != nil {
		return result, fmt.Errorf("reading result: %w", err)
	}

	if err := json.Unmarshal(line, &result); err != nil {
		return result, fmt.Errorf("%w: result is not json", errProtocol)
	}

	return result, nil
}
