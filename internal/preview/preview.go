// Package preview opens web apps that run in containers to anyone with a
// link, without publishing a port.
//
// A preview is a random hostname under the preview domain. A request for it
// is passed to the container's port through the tunnel of the server's
// agent. Nothing but the hostname protects a preview: it is for showing
// work, not for anything that must stay private.
package preview

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/kychongdev/kaze/internal/access"
	"github.com/kychongdev/kaze/internal/store"
	"github.com/kychongdev/kaze/internal/tunnel"
)

const (
	// nameLength is the length of the random first label of a preview's
	// hostname. Sixteen characters of thirty-two are 80 bits.
	nameLength = 16
	// nameAlphabet is what a name is made of: the lower-case base32 set.
	nameAlphabet = "abcdefghijklmnopqrstuvwxyz234567"

	minPort = 1
	maxPort = 65535

	// uniqueViolation is PostgreSQL's code for a broken UNIQUE rule.
	uniqueViolation = "23505"
	// nameAttempts is how often a new name is tried before giving up. Two
	// random names being equal is not expected to ever happen once.
	nameAttempts = 3
)

// Errors returned by this package. Callers match them with errors.Is.
var (
	// ErrDisabled is returned when no preview domain is configured.
	ErrDisabled = errors.New("preview: no preview domain is set")
	// ErrNotFound is returned when a preview does not exist.
	ErrNotFound = errors.New("preview: not found")
	// ErrInvalidPort is returned for a port outside 1 to 65535.
	ErrInvalidPort = errors.New("preview: invalid port")
	// ErrInvalidContainer is returned for a container name or ID Docker
	// would not accept.
	ErrInvalidContainer = errors.New("preview: invalid container")
)

// Opener connects to a port of a container on a server. The hub of
// connected agents is the one in production.
type Opener interface {
	OpenTCP(ctx context.Context, serverID uuid.UUID, target tunnel.TCPHeader) (net.Conn, error)
}

// Preview is an open preview.
type Preview struct {
	ID         uuid.UUID
	ServerID   uuid.UUID
	ServerName string
	GroupID    uuid.UUID
	// ContainerID is the container's ID when the preview was opened.
	ContainerID string
	// ContainerName is what the preview follows.
	ContainerName string
	Port          int
	// URL is the link to hand out.
	URL       string
	CreatedBy *uuid.UUID
	CreatedAt time.Time
}

// Service opens, lists and closes previews and serves their traffic. Create
// one with New. It is safe for use by several goroutines.
type Service struct {
	queries *store.Queries
	opener  Opener
	logger  *slog.Logger
	// domain is nil when previews are turned off.
	domain *url.URL
	proxy  *httputil.ReverseProxy
}

// New returns a Service. domain is where preview hostnames live: a scheme,
// a host and maybe a port. A nil domain turns previews off: none can be
// opened and no request is taken for one.
func New(pool *pgxpool.Pool, opener Opener, domain *url.URL, logger *slog.Logger) *Service {
	s := &Service{queries: store.New(pool), opener: opener, domain: domain, logger: logger}
	s.proxy = s.newProxy()

	return s
}

// IsEnabled reports whether a preview domain is configured.
func (s *Service) IsEnabled() bool {
	return s.domain != nil
}

// CreateParams describes a preview to open.
type CreateParams struct {
	ServerID uuid.UUID
	// ContainerID and ContainerName are the container as Docker knows it
	// right now.
	ContainerID   string
	ContainerName string
	Port          int
	CreatedBy     uuid.UUID
}

// Create opens a preview for a port of a container and returns it. Opening
// the same port of the same container again returns the preview that is
// already there, so a link that was handed out keeps working.
func (s *Service) Create(ctx context.Context, params CreateParams) (Preview, error) {
	if s.domain == nil {
		return Preview{}, ErrDisabled
	}

	if params.Port < minPort || params.Port > maxPort {
		return Preview{}, ErrInvalidPort
	}

	target := tunnel.TCPHeader{Container: params.ContainerName, Port: uint16(params.Port)} // #nosec G115 -- checked against maxPort above
	if !target.IsValid() {
		return Preview{}, ErrInvalidContainer
	}

	id, err := uuid.NewV7()
	if err != nil {
		return Preview{}, fmt.Errorf("generating preview id: %w", err)
	}

	for range nameAttempts {
		row, err := s.queries.CreatePreview(ctx, store.CreatePreviewParams{
			ID:            id,
			ServerID:      params.ServerID,
			ContainerID:   params.ContainerID,
			ContainerName: params.ContainerName,
			Port:          int32(params.Port), // #nosec G115 -- checked against maxPort above
			Name:          newName(),
			CreatedBy:     &params.CreatedBy,
		})
		if err == nil {
			return s.Get(ctx, row.ID)
		}

		violation, isViolation := errors.AsType[*pgconn.PgError](err)
		if !isViolation || violation.Code != uniqueViolation {
			return Preview{}, fmt.Errorf("storing preview: %w", err)
		}

		// Either this port already has a preview, or the new name is taken.
		existing, err := s.queries.GetPreviewOfContainerPort(ctx, store.GetPreviewOfContainerPortParams{
			ServerID:      params.ServerID,
			ContainerName: params.ContainerName,
			Port:          int32(params.Port), // #nosec G115 -- checked against maxPort above
		})
		if err == nil {
			return s.Get(ctx, existing.ID)
		}

		if !errors.Is(err, pgx.ErrNoRows) {
			return Preview{}, fmt.Errorf("looking for an existing preview: %w", err)
		}
	}

	return Preview{}, errors.New("preview: could not find a free name")
}

// Get returns one preview. It returns ErrNotFound when there is none.
func (s *Service) Get(ctx context.Context, id uuid.UUID) (Preview, error) {
	// The list is short: a preview is something a person opens by hand.
	rows, err := s.queries.ListPreviews(ctx)
	if err != nil {
		return Preview{}, fmt.Errorf("loading preview %s: %w", id, err)
	}

	for _, row := range rows {
		if row.Preview.ID == id {
			return s.fromRow(row), nil
		}
	}

	return Preview{}, ErrNotFound
}

// List returns the open previews on the servers of the groups in scope,
// newest first.
func (s *Service) List(ctx context.Context, scope access.Scope) ([]Preview, error) {
	rows, err := s.queries.ListPreviews(ctx)
	if err != nil {
		return nil, fmt.Errorf("listing previews: %w", err)
	}

	previews := make([]Preview, 0, len(rows))

	for _, row := range rows {
		if scope.Contains(row.GroupID) {
			previews = append(previews, s.fromRow(row))
		}
	}

	return previews, nil
}

// Delete closes a preview. Its link stops working at once. It returns
// ErrNotFound when there is no such preview.
func (s *Service) Delete(ctx context.Context, id uuid.UUID) error {
	deleted, err := s.queries.DeletePreview(ctx, id)
	if err != nil {
		return fmt.Errorf("deleting preview %s: %w", id, err)
	}

	if deleted == 0 {
		return ErrNotFound
	}

	return nil
}

// IsOpen reports whether hostname is the hostname of an open preview. The
// web server in front of Kaze asks this before it gets a certificate for a
// name, so that nobody can make it fetch certificates for made-up names.
func (s *Service) IsOpen(ctx context.Context, hostname string) (bool, error) {
	name, isPreviewName := s.nameOf(hostname)
	if !isPreviewName {
		return false, nil
	}

	_, err := s.queries.GetPreviewByName(ctx, name)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}

	if err != nil {
		return false, fmt.Errorf("looking up preview name: %w", err)
	}

	return true, nil
}

func (s *Service) fromRow(row store.ListPreviewsRow) Preview {
	return Preview{
		ID:            row.Preview.ID,
		ServerID:      row.Preview.ServerID,
		ServerName:    row.ServerName,
		GroupID:       row.GroupID,
		ContainerID:   row.Preview.ContainerID,
		ContainerName: row.Preview.ContainerName,
		Port:          int(row.Preview.Port),
		URL:           s.urlOf(row.Preview.Name),
		CreatedBy:     row.Preview.CreatedBy,
		CreatedAt:     row.Preview.CreatedAt,
	}
}

// urlOf returns the link of the preview with the given name.
func (s *Service) urlOf(name string) string {
	if s.domain == nil {
		// Previews were turned off after this one was opened.
		return ""
	}

	return s.domain.Scheme + "://" + name + "." + s.domain.Host
}

// Owns reports whether a request for host belongs to the preview domain:
// the domain itself or anything under it. Such a request never reaches the
// dashboard or the API.
func (s *Service) Owns(host string) bool {
	if s.domain == nil {
		return false
	}

	hostname := hostnameOf(host)
	domain := s.domain.Hostname()

	return hostname == domain || strings.HasSuffix(hostname, "."+domain)
}

// nameOf returns the preview name in host: the one label in front of the
// preview domain, if it looks like a name this package makes.
func (s *Service) nameOf(host string) (string, bool) {
	if s.domain == nil {
		return "", false
	}

	name, isUnder := strings.CutSuffix(hostnameOf(host), "."+s.domain.Hostname())
	if !isUnder || len(name) != nameLength {
		return "", false
	}

	for _, char := range name {
		if !strings.ContainsRune(nameAlphabet, char) {
			return "", false
		}
	}

	return name, true
}

// hostnameOf returns the host of a Host header in lower case, without a
// port and without the dot a fully qualified name may end with.
func hostnameOf(host string) string {
	if withoutPort, _, err := net.SplitHostPort(host); err == nil {
		host = withoutPort
	}

	return strings.TrimSuffix(strings.ToLower(host), ".")
}

// newName returns a random preview name.
func newName() string {
	// rand.Text is 26 characters of the upper-case base32 set, from the
	// operating system's random source.
	return strings.ToLower(rand.Text())[:nameLength]
}

// ensure the Service serves HTTP.
var _ http.Handler = (*Service)(nil)
