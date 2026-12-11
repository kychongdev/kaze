// Package backup copies Docker volumes to S3-compatible storage on a
// schedule, keeps as many copies as a plan says, and restores them.
//
// The agent of the server does the copying: the data goes from the server
// to the storage and never through Kaze. Kaze keeps the destinations, the
// plans, a record of every backup and run, and deletes old backups.
package backup

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/kychongdev/kaze/internal/audit"
	"github.com/kychongdev/kaze/internal/bucket"
	"github.com/kychongdev/kaze/internal/docker"
	"github.com/kychongdev/kaze/internal/fleet"
	"github.com/kychongdev/kaze/internal/hub"
	"github.com/kychongdev/kaze/internal/secret"
	"github.com/kychongdev/kaze/internal/serverjob"
	"github.com/kychongdev/kaze/internal/store"
	"github.com/kychongdev/kaze/internal/tunnel"
)

// DefaultHelperImage is the image of the container a volume is mounted in
// while the agent copies it.
const DefaultHelperImage = "busybox:1.37"

const (
	maxNameLength = 64
	// checkTimeout bounds checking a destination when it is saved.
	checkTimeout = 20 * time.Second
)

var (
	// ErrNotFound is returned for a destination, plan, run, backup or
	// restore that does not exist.
	ErrNotFound = errors.New("backup: not found")
	// ErrInvalid is returned for settings that cannot be used. The error
	// is an *InvalidError that says why.
	ErrInvalid = errors.New("backup: invalid settings")
	// ErrInUse is returned when a destination that plans use is deleted.
	ErrInUse = errors.New("backup: the destination has plans")
	// ErrChanged is returned when a plan or destination changed since the
	// settings saved over it were read.
	ErrChanged = errors.New("backup: changed since it was read")
)

// InvalidError says what is wrong, in words for the dashboard. It matches
// ErrInvalid.
type InvalidError struct {
	Reason string
}

func (e *InvalidError) Error() string { return "backup: " + e.Reason }

// Is reports whether target is ErrInvalid.
func (e *InvalidError) Is(target error) bool { return target == ErrInvalid }

func invalid(reason string) error { return &InvalidError{Reason: reason} }

// Agents opens backup and restore streams to servers. The hub is one.
type Agents interface {
	Status(serverID uuid.UUID) hub.Status
	Protocol(serverID uuid.UUID) (version int, isConnected bool)
	OpenBackup(ctx context.Context, serverID uuid.UUID, header tunnel.BackupHeader) (net.Conn, error)
	OpenRestore(ctx context.Context, serverID uuid.UUID, header tunnel.RestoreHeader) (net.Conn, error)
}

// Volumes lists the volumes of a server, to find those of a Compose
// project.
type Volumes interface {
	ListVolumes(ctx context.Context, serverID uuid.UUID) ([]docker.Volume, error)
}

// Failure is a run that failed, for the plan's channels.
type Failure struct {
	PlanName   string
	ServerID   uuid.UUID
	ServerName string
	// Message says what went wrong, in words.
	Message string
}

// Notifier tells a plan's channels that a run failed.
type Notifier interface {
	NotifyBackupFailed(ctx context.Context, channelIDs []uuid.UUID, failure Failure)
}

// Service keeps destinations and plans, runs the plans and restores.
type Service struct {
	pool     *pgxpool.Pool
	queries  *store.Queries
	sealer   *secret.Sealer
	fleet    *fleet.Service
	agents   Agents
	volumes  Volumes
	notifier Notifier
	audit    *audit.Log
	logger   *slog.Logger

	location    *time.Location
	now         func() time.Time
	sweep       time.Duration
	runLimit    time.Duration
	helperImage string
	jobs        *serverjob.Locks

	// wake starts a sweep at once, after "Back up now".
	wake chan struct{}

	runningMu sync.Mutex
	// running holds the servers that have a backup run or a restore.
	running map[uuid.UUID]bool
	// interrupted are the runs EndInterrupted ended, whose stored backups
	// Run looks for.
	interrupted []store.BackupRun
	workers     sync.WaitGroup

	sweptMu sync.Mutex
	swept   chan struct{}
}

// Option changes how a Service works, for tests.
type Option func(*Service)

// WithClock sets what the service takes as now.
func WithClock(now func() time.Time) Option {
	return func(s *Service) { s.now = now }
}

// WithSweep sets how often waiting runs and due plans are looked for.
func WithSweep(interval time.Duration) Option {
	return func(s *Service) { s.sweep = interval }
}

// WithLocation sets the time zone a plan's time of day is in.
func WithLocation(location *time.Location) Option {
	return func(s *Service) { s.location = location }
}

// WithHelperImage sets the image the agent mounts volumes in. Empty keeps
// DefaultHelperImage.
func WithHelperImage(image string) Option {
	return func(s *Service) {
		if image != "" {
			s.helperImage = image
		}
	}
}

// WithJobs sets what keeps backups and restores apart from a cleanup of
// the same server.
func WithJobs(jobs *serverjob.Locks) Option {
	return func(s *Service) { s.jobs = jobs }
}

// New returns a Service. notifier may be nil.
func New(
	pool *pgxpool.Pool,
	sealer *secret.Sealer,
	fleetService *fleet.Service,
	agents Agents,
	volumes Volumes,
	notifier Notifier,
	auditLog *audit.Log,
	logger *slog.Logger,
	opts ...Option,
) *Service {
	s := &Service{
		pool:        pool,
		queries:     store.New(pool),
		sealer:      sealer,
		fleet:       fleetService,
		agents:      agents,
		volumes:     volumes,
		notifier:    notifier,
		audit:       auditLog,
		logger:      logger,
		location:    time.Local,
		now:         time.Now,
		sweep:       30 * time.Second,
		runLimit:    6 * time.Hour,
		helperImage: DefaultHelperImage,
		wake:        make(chan struct{}, 1),
		running:     map[uuid.UUID]bool{},
		swept:       make(chan struct{}),
	}

	for _, opt := range opts {
		opt(s)
	}

	return s
}

// HelperImage is the image the agent mounts volumes in.
func (s *Service) HelperImage() string {
	return s.helperImage
}

// TimeZone is the name of the time zone plans run in, such as "UTC".
func (s *Service) TimeZone() string {
	return s.location.String()
}

// Destination is where backups go.
type Destination struct {
	ID      uuid.UUID
	GroupID uuid.UUID
	Name    string
	// Endpoint is the host and optional port of the storage.
	Endpoint  string
	Secure    bool
	Region    string
	Bucket    string
	Prefix    string
	AccessKey string
	// Recipient is the public half of the key backups are encrypted with.
	Recipient string
	CreatedAt time.Time
	UpdatedAt time.Time
	// Backups is how many backups Kaze has recorded in it. Set by
	// ListDestinations.
	Backups int
}

// DestinationParams are a destination's settings.
type DestinationParams struct {
	GroupID   uuid.UUID
	Name      string
	Endpoint  string
	Secure    bool
	Region    string
	Bucket    string
	Prefix    string
	AccessKey string
	// SecretKey may be empty when a destination is changed: the stored
	// one stays.
	SecretKey string
}

var (
	endpointPattern = regexp.MustCompile(`^[a-zA-Z0-9]([a-zA-Z0-9.-]{0,251}[a-zA-Z0-9])?(:[0-9]{1,5})?$`)
	bucketPattern   = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]{1,254}$`)
	prefixPattern   = regexp.MustCompile(`^[a-zA-Z0-9._/-]{0,256}$`)
)

// ListDestinations returns the destinations of the groups given, or of
// every group.
func (s *Service) ListDestinations(ctx context.Context, allGroups bool, groupIDs []uuid.UUID) ([]Destination, error) {
	if groupIDs == nil {
		groupIDs = []uuid.UUID{}
	}

	rows, err := s.queries.ListBackupDestinations(ctx, store.ListBackupDestinationsParams{AllGroups: allGroups, GroupIds: groupIDs})
	if err != nil {
		return nil, fmt.Errorf("listing backup destinations: %w", err)
	}

	counts, err := s.queries.CountBackupsOfDestinations(ctx)
	if err != nil {
		return nil, fmt.Errorf("counting backups of destinations: %w", err)
	}

	backups := make(map[uuid.UUID]int, len(counts))
	for _, count := range counts {
		backups[count.DestinationID] = int(count.Backups)
	}

	destinations := make([]Destination, 0, len(rows))
	for _, row := range rows {
		destination := toDestination(row)
		destination.Backups = backups[row.ID]
		destinations = append(destinations, destination)
	}

	return destinations, nil
}

// GetDestination returns one destination.
func (s *Service) GetDestination(ctx context.Context, id uuid.UUID) (Destination, error) {
	row, err := s.queries.GetBackupDestination(ctx, id)
	if err != nil {
		return Destination{}, notFoundOr(err, "getting backup destination")
	}

	return toDestination(row), nil
}

// CreateDestination checks that the storage can be written to with the
// keys given, makes the key backups are encrypted with, and saves the
// destination. It returns the key's secret half, the identity: Kaze shows
// it once, so a copy can be kept outside Kaze.
func (s *Service) CreateDestination(ctx context.Context, params DestinationParams, createdBy *uuid.UUID) (Destination, string, error) {
	params, err := checkDestination(params)
	if err != nil {
		return Destination{}, "", err
	}

	if params.SecretKey == "" {
		return Destination{}, "", invalid("Enter the secret key.")
	}

	if err := s.checkStorage(ctx, params); err != nil {
		return Destination{}, "", err
	}

	identity, recipient, err := bucket.NewKey()
	if err != nil {
		return Destination{}, "", fmt.Errorf("making a backup key: %w", err)
	}

	sealedSecret, err := s.sealer.Seal([]byte(params.SecretKey))
	if err != nil {
		return Destination{}, "", fmt.Errorf("sealing the secret key: %w", err)
	}

	sealedIdentity, err := s.sealer.Seal([]byte(identity))
	if err != nil {
		return Destination{}, "", fmt.Errorf("sealing the backup key: %w", err)
	}

	row, err := s.queries.CreateBackupDestination(ctx, store.CreateBackupDestinationParams{
		ID:        uuid.Must(uuid.NewV7()),
		GroupID:   params.GroupID,
		Name:      params.Name,
		Endpoint:  params.Endpoint,
		Secure:    params.Secure,
		Region:    params.Region,
		Bucket:    params.Bucket,
		Prefix:    params.Prefix,
		AccessKey: params.AccessKey,
		SecretKey: sealedSecret,
		Identity:  sealedIdentity,
		Recipient: recipient,
		CreatedBy: createdBy,
	})

	switch {
	case store.IsUniqueViolation(err):
		return Destination{}, "", invalid("The group has a destination with this name already.")
	case store.IsForeignKeyViolation(err):
		return Destination{}, "", invalid("The group does not exist anymore.")
	case err != nil:
		return Destination{}, "", fmt.Errorf("creating backup destination: %w", err)
	}

	return toDestination(row), identity, nil
}

// UpdateDestination changes where a destination points, after checking
// the storage. The key backups are encrypted with stays: the backups made
// need it. A destination stays in its group. readUpdatedAt is its
// UpdatedAt when the settings were read: one changed since is refused with
// ErrChanged.
func (s *Service) UpdateDestination(ctx context.Context, id uuid.UUID, params DestinationParams, readUpdatedAt time.Time) (Destination, error) {
	current, err := s.queries.GetBackupDestination(ctx, id)
	if err != nil {
		return Destination{}, notFoundOr(err, "getting backup destination")
	}

	if !current.UpdatedAt.Equal(readUpdatedAt) {
		return Destination{}, ErrChanged
	}

	params, err = checkDestination(params)
	if err != nil {
		return Destination{}, err
	}

	if params.GroupID != current.GroupID {
		return Destination{}, invalid("A destination stays in its group. Make a new one in the other group.")
	}

	sealedSecret := current.SecretKey

	if params.SecretKey == "" {
		secretKey, err := s.sealer.Open(current.SecretKey)
		if err != nil {
			return Destination{}, fmt.Errorf("opening the secret key: %w", err)
		}

		params.SecretKey = string(secretKey)
	} else if sealedSecret, err = s.sealer.Seal([]byte(params.SecretKey)); err != nil {
		return Destination{}, fmt.Errorf("sealing the secret key: %w", err)
	}

	if err := s.checkStorage(ctx, params); err != nil {
		return Destination{}, err
	}

	if err := s.checkBackupsFollow(ctx, current, params); err != nil {
		return Destination{}, err
	}

	row, err := s.queries.UpdateBackupDestination(ctx, store.UpdateBackupDestinationParams{
		ID:            id,
		Name:          params.Name,
		Endpoint:      params.Endpoint,
		Secure:        params.Secure,
		Region:        params.Region,
		Bucket:        params.Bucket,
		Prefix:        params.Prefix,
		AccessKey:     params.AccessKey,
		SecretKey:     sealedSecret,
		ReadUpdatedAt: readUpdatedAt,
	})

	switch {
	case store.IsNotFound(err):
		return Destination{}, ErrChanged
	case store.IsUniqueViolation(err):
		return Destination{}, invalid("The group has a destination with this name already.")
	case err != nil:
		return Destination{}, fmt.Errorf("updating backup destination: %w", err)
	}

	return toDestination(row), nil
}

// checkBackupsFollow refuses moving a destination that has backups to
// another storage or bucket, unless its newest backup is there: Kaze
// reads every backup from where the destination points now. A new folder
// is fine, since each backup keeps its whole key.
func (s *Service) checkBackupsFollow(ctx context.Context, current store.BackupDestination, params DestinationParams) error {
	if current.Endpoint == params.Endpoint && current.Bucket == params.Bucket {
		return nil
	}

	newest, err := s.queries.GetNewestBackupOfDestination(ctx, current.ID)
	if store.IsNotFound(err) {
		return nil
	}

	if err != nil {
		return fmt.Errorf("getting the newest backup of a destination: %w", err)
	}

	ctx, cancel := context.WithTimeout(ctx, checkTimeout)
	defer cancel()

	storage, err := bucket.Open(params.storage())
	if err != nil {
		return invalid("The storage settings cannot be used: " + err.Error())
	}

	if _, err := storage.Size(ctx, newest.ObjectKey); err != nil {
		return invalid("The destination has backups in " + current.Bucket + " at " + current.Endpoint +
			", and Kaze reads them from where it points. Copy them to the new bucket first, keeping their keys, " +
			"or make a new destination. The newest backup, " + newest.ObjectKey + ", is not at the new place.")
	}

	return nil
}

// DeleteDestination removes a destination and Kaze's record of its
// backups. The backups stay in the storage. A destination that plans use
// cannot be deleted.
func (s *Service) DeleteDestination(ctx context.Context, id uuid.UUID) error {
	plans, err := s.queries.CountPlansOfDestination(ctx, id)
	if err != nil {
		return fmt.Errorf("counting the plans of a destination: %w", err)
	}

	if plans > 0 {
		return ErrInUse
	}

	deleted, err := s.queries.DeleteBackupDestination(ctx, id)

	switch {
	case store.IsForeignKeyViolation(err):
		return ErrInUse
	case err != nil:
		return fmt.Errorf("deleting backup destination: %w", err)
	case deleted == 0:
		return ErrNotFound
	}

	return nil
}

// checkStorage writes a small object to the storage and deletes it.
func (s *Service) checkStorage(ctx context.Context, params DestinationParams) error {
	ctx, cancel := context.WithTimeout(ctx, checkTimeout)
	defer cancel()

	storage, err := bucket.Open(params.storage())
	if err != nil {
		return invalid("The storage settings cannot be used: " + err.Error())
	}

	if err := storage.Check(ctx, params.Prefix); err != nil {
		return invalid("Kaze could not write to the bucket. " + bucket.Describe(err))
	}

	return nil
}

func (p DestinationParams) storage() tunnel.Storage {
	return tunnel.Storage{
		Endpoint:  p.Endpoint,
		Secure:    p.Secure,
		Region:    p.Region,
		Bucket:    p.Bucket,
		AccessKey: p.AccessKey,
		SecretKey: p.SecretKey,
	}
}

func checkDestination(params DestinationParams) (DestinationParams, error) {
	params.Name = strings.TrimSpace(params.Name)
	if params.Name == "" || len([]rune(params.Name)) > maxNameLength {
		return params, invalid(fmt.Sprintf("Enter a name of at most %d characters.", maxNameLength))
	}

	// A pasted address is taken as what it says.
	endpoint := strings.TrimSpace(params.Endpoint)

	switch {
	case strings.HasPrefix(endpoint, "https://"):
		endpoint, params.Secure = strings.TrimPrefix(endpoint, "https://"), true
	case strings.HasPrefix(endpoint, "http://"):
		endpoint, params.Secure = strings.TrimPrefix(endpoint, "http://"), false
	}

	params.Endpoint = strings.TrimSuffix(endpoint, "/")
	if !endpointPattern.MatchString(params.Endpoint) {
		return params, invalid("Enter the storage's host name, such as s3.eu-central-1.amazonaws.com, with a port if it needs one.")
	}

	params.Bucket = strings.TrimSpace(params.Bucket)
	if !bucketPattern.MatchString(params.Bucket) {
		return params, invalid("Enter the bucket's name.")
	}

	params.Prefix = strings.Trim(strings.TrimSpace(params.Prefix), "/")
	if !prefixPattern.MatchString(params.Prefix) || strings.Contains(params.Prefix, "//") || strings.Contains(params.Prefix, "..") {
		return params, invalid("The folder may have letters, digits, dots, dashes, underscores and slashes.")
	}

	params.Region = strings.TrimSpace(params.Region)
	if len(params.Region) > maxNameLength {
		return params, invalid("The region is too long.")
	}

	params.AccessKey = strings.TrimSpace(params.AccessKey)
	if params.AccessKey == "" || len(params.AccessKey) > 256 {
		return params, invalid("Enter the access key.")
	}

	params.SecretKey = strings.TrimSpace(params.SecretKey)

	return params, nil
}

// openDestination returns a destination's storage settings and its
// identity, opened.
func (s *Service) openDestination(ctx context.Context, id uuid.UUID) (store.BackupDestination, tunnel.Storage, string, error) {
	row, err := s.queries.GetBackupDestination(ctx, id)
	if err != nil {
		return store.BackupDestination{}, tunnel.Storage{}, "", notFoundOr(err, "getting backup destination")
	}

	secretKey, err := s.sealer.Open(row.SecretKey)
	if err != nil {
		return row, tunnel.Storage{}, "", fmt.Errorf("opening the secret key of a destination: %w", err)
	}

	identity, err := s.sealer.Open(row.Identity)
	if err != nil {
		return row, tunnel.Storage{}, "", fmt.Errorf("opening the backup key of a destination: %w", err)
	}

	storage := tunnel.Storage{
		Endpoint:  row.Endpoint,
		Secure:    row.Secure,
		Region:    row.Region,
		Bucket:    row.Bucket,
		AccessKey: row.AccessKey,
		SecretKey: string(secretKey),
	}

	return row, storage, string(identity), nil
}

func toDestination(row store.BackupDestination) Destination {
	return Destination{
		ID:        row.ID,
		GroupID:   row.GroupID,
		Name:      row.Name,
		Endpoint:  row.Endpoint,
		Secure:    row.Secure,
		Region:    row.Region,
		Bucket:    row.Bucket,
		Prefix:    row.Prefix,
		AccessKey: row.AccessKey,
		Recipient: row.Recipient,
		CreatedAt: row.CreatedAt,
		UpdatedAt: row.UpdatedAt,
	}
}

func notFoundOr(err error, doing string) error {
	if store.IsNotFound(err) {
		return ErrNotFound
	}

	return fmt.Errorf("%s: %w", doing, err)
}
