package fleet

import (
	"context"
	"fmt"
	"net"
	"net/netip"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/kychongdev/kaze/internal/store"
)

// dockerHubHost is the name Docker uses for Docker Hub in image names.
const dockerHubHost = "docker.io"

// Registry is a stored login for a private image registry. The password is
// never part of it: it leaves the Service only through Credentials.
type Registry struct {
	ID       uuid.UUID
	GroupID  uuid.UUID
	Name     string
	Host     string
	Username string
	// UpdatedAt is when the login was last changed.
	UpdatedAt time.Time
}

// RegistryParams describes a registry login to add.
type RegistryParams struct {
	Name     string
	Host     string
	Username string
	Password string
}

// RegistryUpdate lists the changes to make to a registry login. A nil field
// is left as it is. The host cannot be changed: add a new login instead.
type RegistryUpdate struct {
	Name     *string
	Username *string
	Password *string
}

// Credentials is a registry login in the clear, for handing to Docker.
type Credentials struct {
	Host     string
	Username string
	Password string
}

// ListRegistries returns the registry logins of a group, ordered by name.
func (s *Service) ListRegistries(ctx context.Context, groupID uuid.UUID) ([]Registry, error) {
	rows, err := s.queries.ListRegistriesByGroup(ctx, groupID)
	if err != nil {
		return nil, fmt.Errorf("listing registries: %w", err)
	}

	registries := make([]Registry, 0, len(rows))
	for _, row := range rows {
		registries = append(registries, toRegistry(row))
	}

	return registries, nil
}

// GetRegistry returns one registry login. It returns ErrRegistryNotFound
// when the ID is unknown.
func (s *Service) GetRegistry(ctx context.Context, id uuid.UUID) (Registry, error) {
	row, err := s.queries.GetRegistry(ctx, id)
	if err != nil {
		return Registry{}, registryWriteError(err, "getting registry")
	}

	return toRegistry(row), nil
}

// CreateRegistry stores a login for a registry host in a group.
//
// It returns ErrInvalidName, ErrInvalidHost or ErrInvalidCredentials for bad
// input, ErrRegistryExists when the group already has a login for the host
// and ErrUnknownGroup when the group does not exist.
func (s *Service) CreateRegistry(ctx context.Context, groupID uuid.UUID, params RegistryParams) (Registry, error) {
	name, err := normalizeName(params.Name)
	if err != nil {
		return Registry{}, err
	}

	host, err := NormalizeRegistryHost(params.Host)
	if err != nil {
		return Registry{}, err
	}

	username, err := normalizeUsername(params.Username)
	if err != nil {
		return Registry{}, err
	}

	sealed, err := s.sealPassword(params.Password)
	if err != nil {
		return Registry{}, err
	}

	id, err := uuid.NewV7()
	if err != nil {
		return Registry{}, fmt.Errorf("generating registry id: %w", err)
	}

	row, err := s.queries.CreateRegistry(ctx, store.CreateRegistryParams{
		ID:          id,
		GroupID:     groupID,
		Name:        name,
		Host:        host,
		Username:    username,
		PasswordEnc: sealed,
	})
	if err != nil {
		return Registry{}, registryWriteError(err, "inserting registry")
	}

	return toRegistry(row), nil
}

// UpdateRegistry changes a registry login.
//
// It returns ErrRegistryNotFound when the ID is unknown, and the same input
// errors as CreateRegistry.
func (s *Service) UpdateRegistry(ctx context.Context, id uuid.UUID, update RegistryUpdate) (Registry, error) {
	params := store.UpdateRegistryParams{ID: id}

	if update.Name != nil {
		name, err := normalizeName(*update.Name)
		if err != nil {
			return Registry{}, err
		}

		params.Name = &name
	}

	if update.Username != nil {
		username, err := normalizeUsername(*update.Username)
		if err != nil {
			return Registry{}, err
		}

		params.Username = &username
	}

	if update.Password != nil {
		sealed, err := s.sealPassword(*update.Password)
		if err != nil {
			return Registry{}, err
		}

		params.PasswordEnc = sealed
	}

	row, err := s.queries.UpdateRegistry(ctx, params)
	if err != nil {
		return Registry{}, registryWriteError(err, "updating registry")
	}

	return toRegistry(row), nil
}

// DeleteRegistry removes a registry login. It returns ErrRegistryNotFound
// when the ID is unknown.
func (s *Service) DeleteRegistry(ctx context.Context, id uuid.UUID) error {
	deleted, err := s.queries.DeleteRegistry(ctx, id)
	if err != nil {
		return fmt.Errorf("deleting registry: %w", err)
	}

	if deleted == 0 {
		return ErrRegistryNotFound
	}

	return nil
}

// RegistryByHost returns the group's login for a host. It returns
// ErrRegistryNotFound when the group has none.
func (s *Service) RegistryByHost(ctx context.Context, groupID uuid.UUID, host string) (Registry, error) {
	host, err := NormalizeRegistryHost(host)
	if err != nil {
		return Registry{}, ErrRegistryNotFound
	}

	row, err := s.queries.GetRegistryByHost(ctx, store.GetRegistryByHostParams{GroupID: groupID, Host: host})
	if err != nil {
		return Registry{}, registryWriteError(err, "getting registry")
	}

	return toRegistry(row), nil
}

// Credentials returns the group's login for a registry host. hasLogin is
// false when the group has none, which is the normal case for public images.
func (s *Service) Credentials(
	ctx context.Context,
	groupID uuid.UUID,
	host string,
) (credentials Credentials, hasLogin bool, err error) {
	host, err = NormalizeRegistryHost(host)
	if err != nil {
		// An image from a host no login could be stored for has no login.
		return Credentials{}, false, nil //nolint:nilerr // a bad host means "no login", not a failure
	}

	row, err := s.queries.GetRegistryByHost(ctx, store.GetRegistryByHostParams{GroupID: groupID, Host: host})
	if store.IsNotFound(err) {
		return Credentials{}, false, nil
	}

	if err != nil {
		return Credentials{}, false, fmt.Errorf("getting registry login: %w", err)
	}

	password, err := s.sealer.Open(row.PasswordEnc)
	if err != nil {
		return Credentials{}, false, fmt.Errorf("opening registry password: %w", err)
	}

	return Credentials{Host: row.Host, Username: row.Username, Password: string(password)}, true, nil
}

// GroupCredentials returns every registry login of a group in the clear,
// for a tool that pulls images of its own choosing, such as Compose.
func (s *Service) GroupCredentials(ctx context.Context, groupID uuid.UUID) ([]Credentials, error) {
	rows, err := s.queries.ListRegistriesByGroup(ctx, groupID)
	if err != nil {
		return nil, fmt.Errorf("listing registries: %w", err)
	}

	credentials := make([]Credentials, 0, len(rows))

	for _, row := range rows {
		password, err := s.sealer.Open(row.PasswordEnc)
		if err != nil {
			return nil, fmt.Errorf("opening registry password: %w", err)
		}

		credentials = append(credentials, Credentials{Host: row.Host, Username: row.Username, Password: string(password)})
	}

	return credentials, nil
}

// NormalizeRegistryHost turns what a user typed into the host name Docker
// uses in image names: lower case, no scheme, no path. The names people use
// for Docker Hub all become docker.io. It returns ErrInvalidHost for
// anything that is not a host name with an optional port.
func NormalizeRegistryHost(raw string) (string, error) {
	host := strings.ToLower(strings.TrimSpace(raw))
	host = strings.TrimPrefix(host, "https://")
	host = strings.TrimPrefix(host, "http://")
	host = strings.TrimSuffix(host, "/")

	switch host {
	case "index.docker.io", "registry-1.docker.io", "hub.docker.com", "registry.hub.docker.com":
		return dockerHubHost, nil
	}

	if host == "" || len(host) > maxHostLength {
		return "", ErrInvalidHost
	}

	name := host

	if hostOnly, port, err := net.SplitHostPort(host); err == nil {
		// A "port" that is not a number is something else with a colon in
		// it, such as the user:password of a pasted URL. That must never
		// be stored as a host, where it would be shown to everyone.
		if _, err := strconv.ParseUint(port, 10, 16); err != nil {
			return "", ErrInvalidHost
		}

		name = hostOnly
	}

	if !isHostName(name) {
		return "", ErrInvalidHost
	}

	return host, nil
}

// isHostName reports whether name is an IP address or holds only the
// characters of a DNS name.
func isHostName(name string) bool {
	if name == "" {
		return false
	}

	if _, err := netip.ParseAddr(name); err == nil {
		return true
	}

	for _, char := range name {
		isAllowed := char >= 'a' && char <= 'z' ||
			char >= '0' && char <= '9' ||
			char == '.' || char == '-' || char == '_'
		if !isAllowed {
			return false
		}
	}

	return true
}

func normalizeUsername(raw string) (string, error) {
	username := strings.TrimSpace(raw)

	length := utf8.RuneCountInString(username)
	if length == 0 || length > maxUsernameLength {
		return "", ErrInvalidCredentials
	}

	return username, nil
}

func (s *Service) sealPassword(password string) ([]byte, error) {
	if password == "" || len(password) > maxPasswordLength {
		return nil, ErrInvalidCredentials
	}

	sealed, err := s.sealer.Seal([]byte(password))
	if err != nil {
		return nil, fmt.Errorf("sealing registry password: %w", err)
	}

	return sealed, nil
}

// registryWriteError turns database errors about registries into the
// package's errors.
func registryWriteError(err error, doing string) error {
	switch {
	case store.IsNotFound(err):
		return ErrRegistryNotFound
	case store.IsUniqueViolation(err):
		return ErrRegistryExists
	case store.IsForeignKeyViolation(err):
		return ErrUnknownGroup
	default:
		return fmt.Errorf("%s: %w", doing, err)
	}
}

func toRegistry(row store.Registry) Registry {
	return Registry{
		ID:        row.ID,
		GroupID:   row.GroupID,
		Name:      row.Name,
		Host:      row.Host,
		Username:  row.Username,
		UpdatedAt: row.UpdatedAt,
	}
}
