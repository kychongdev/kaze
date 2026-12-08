// Package fleet keeps the servers Kaze manages and the private registry
// logins of their groups.
//
// It only stores them. Talking to a server's Docker daemon is package
// docker's job, and who may see a server is decided by package access.
package fleet

import (
	"errors"
	"strings"
	"unicode/utf8"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/kychongdev/kaze/internal/secret"
	"github.com/kychongdev/kaze/internal/store"
)

const (
	maxNameLength     = 64
	maxHostLength     = 255
	maxUsernameLength = 255
	maxPasswordLength = 4096
)

// Errors returned by Service. Callers match them with errors.Is.
var (
	// ErrServerNotFound is returned when no server has the given ID or name.
	ErrServerNotFound = errors.New("fleet: server not found")
	// ErrRegistryNotFound is returned when no registry has the given ID.
	ErrRegistryNotFound = errors.New("fleet: registry not found")
	// ErrNameTaken is returned when another server has the name.
	ErrNameTaken = errors.New("fleet: server name already in use")
	// ErrInvalidName is returned when a name is empty or too long.
	ErrInvalidName = errors.New("fleet: name must be 1 to 64 characters")
	// ErrUnknownGroup is returned when the group of a new server or registry
	// does not exist.
	ErrUnknownGroup = errors.New("fleet: group not found")
	// ErrRegistryExists is returned when the group already has a login for
	// the registry host.
	ErrRegistryExists = errors.New("fleet: group already has a login for this registry")
	// ErrInvalidHost is returned when a registry host is not a plain host
	// name with an optional port.
	ErrInvalidHost = errors.New("fleet: registry host is not valid")
	// ErrInvalidCredentials is returned when a registry username or password
	// is empty or too long.
	ErrInvalidCredentials = errors.New("fleet: registry username or password is not valid")
)

// Service stores servers and registry logins.
type Service struct {
	pool    *pgxpool.Pool
	queries *store.Queries
	sealer  *secret.Sealer
}

// New returns a Service. Registry passwords are sealed with sealer before
// they are stored.
func New(pool *pgxpool.Pool, sealer *secret.Sealer) *Service {
	return &Service{pool: pool, queries: store.New(pool), sealer: sealer}
}

// normalizeName trims a server or registry name and checks its length.
func normalizeName(raw string) (string, error) {
	name := strings.TrimSpace(raw)

	length := utf8.RuneCountInString(name)
	if length == 0 || length > maxNameLength {
		return "", ErrInvalidName
	}

	return name, nil
}
