package terminal

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/kychongdev/kaze/internal/access"
	"github.com/kychongdev/kaze/internal/fleet"
	"github.com/kychongdev/kaze/internal/identity"
	"github.com/kychongdev/kaze/internal/store"
	"github.com/kychongdev/kaze/internal/tunnel"
)

// MaxShellsPerUser is how many kept shells one user may have open on one
// server, container shells included.
const MaxShellsPerUser = 5

const (
	// sweepInterval is how often Run compares the records with what the
	// agents keep, and checks that the owners may still have their shells.
	sweepInterval = time.Minute
	// endTimeout bounds asking an agent to end a shell: its hang-up grace,
	// the kill and the answer.
	endTimeout = 20 * time.Second
	// listTimeout bounds asking an agent which shells it keeps.
	listTimeout = 15 * time.Second
)

// Errors of the kept shells.
var (
	// ErrTooManyShells is returned by OpenKept when the user has
	// MaxShellsPerUser shells open on the server.
	ErrTooManyShells = errors.New("terminal: too many open shells on this server")
	// ErrNotFound is returned for a shell that is not open (any more).
	ErrNotFound = errors.New("terminal: no such open shell")
	// ErrNotKept is returned when the server's agent does not keep shells.
	ErrNotKept = errors.New("terminal: this server's agent does not keep shells")
)

// OpenParams describes a kept shell to open.
type OpenParams struct {
	// Record says who opens it, where. Record.Kind decides between a shell
	// on the server and one inside Record.ContainerID.
	Record Record
	Cols   uint
	Rows   uint
	// Idle is how long the shell may see no activity, attached or not,
	// before the agent ends it. Zero means DefaultIdle.
	Idle time.Duration
	// DetachedIdle is the shorter limit while nobody is connected to the
	// shell. Zero means DefaultDetachedIdle; it is never more than Idle.
	DetachedIdle time.Duration
	// Command and User are for a shell inside a container: the program
	// and its arguments, and who it runs as (empty for the container's
	// own user).
	Command []string
	User    string
}

// OpenShell is a kept shell that is open.
type OpenShell struct {
	ID uuid.UUID
	// UserID is nil when the owner's account was deleted.
	UserID      *uuid.UUID
	UserEmail   string
	Kind        Kind
	ContainerID string
	StartedAt   time.Time
	// LastActivityAt is when something was last typed or printed, as the
	// agent says.
	LastActivityAt time.Time
	// IsAttached is true while a stream is attached to it.
	IsAttached bool
}

// KeepsShells reports whether the server's agent keeps shells running when
// nobody is attached.
func (s *Service) KeepsShells(serverID uuid.UUID) bool {
	version, isConnected := s.opener.Protocol(serverID)

	return isConnected && version >= tunnel.ProtocolKeepsShells
}

// OpenKept records a new shell and opens it on the server's agent, which
// keeps it running between streams. The caller must Close the session,
// which lets go of the shell but does not end it.
//
// It returns ErrTooManyShells when the user has MaxShellsPerUser shells
// open on the server, ErrNotKept when the agent does not keep shells, and
// the opener's errors as they are.
func (s *Service) OpenKept(ctx context.Context, params OpenParams) (*Session, error) {
	header, err := s.openHeader(params)
	if err != nil {
		return nil, err
	}

	serverID := params.Record.ServerID

	unlock := s.lockServer(serverID)
	defer unlock()

	// Shells that ended while nobody was attached must not count.
	if _, err := s.reconcileLocked(ctx, serverID); err != nil {
		return nil, err
	}

	open, err := s.queries.CountOpenTerminalSessionsOfUser(ctx, store.CountOpenTerminalSessionsOfUserParams{
		ServerID: &serverID, UserID: &params.Record.UserID,
	})
	if err != nil {
		return nil, fmt.Errorf("counting open terminal sessions: %w", err)
	}

	if open >= MaxShellsPerUser {
		return nil, ErrTooManyShells
	}

	id, err := uuid.NewV7()
	if err != nil {
		return nil, fmt.Errorf("generating terminal session id: %w", err)
	}

	header.ID = id.String()
	// Before the record's start, so never later than the sweep's end.
	expiresAt := s.now().Add(s.maxAge)

	stream, err := s.opener.OpenShell(ctx, serverID, header)
	if err != nil {
		return nil, err //nolint:wrapcheck // callers match the opener's errors
	}

	// The record is written once the agent has the shell, so a refusal
	// leaves none; the server's lock keeps a check from ending the shell
	// before it is written.
	if err := s.begin(ctx, id, params.Record); err != nil {
		// security: a shell nobody can be shown to have had does not run.
		_ = stream.Close()

		if endErr := s.endOnAgent(context.WithoutCancel(ctx), serverID, id); endErr != nil {
			s.logger.ErrorContext(ctx, "ending a shell that could not be recorded", slog.Any("error", endErr))
		}

		return nil, err
	}

	return s.newKeptSession(stream, id, expiresAt), nil
}

// newKeptSession is the session of a stream attached to a kept shell.
func (s *Service) newKeptSession(stream net.Conn, id uuid.UUID, expiresAt time.Time) *Session {
	session := newSession(stream, id, true)
	session.expiresAt = expiresAt
	session.now = s.now

	return session
}

func (s *Service) openHeader(params OpenParams) (tunnel.ShellHeader, error) {
	if !s.KeepsShells(params.Record.ServerID) {
		return tunnel.ShellHeader{}, ErrNotKept
	}

	cols, rows, err := checkSize(params.Cols, params.Rows)
	if err != nil {
		return tunnel.ShellHeader{}, err
	}

	limit := params.Idle
	if limit <= 0 {
		limit = DefaultIdle
	}

	idle := max(2, seconds(limit))
	warn := min(max(1, seconds(IdleWarning(limit))), idle-1)

	detached := params.DetachedIdle
	if detached <= 0 {
		detached = DefaultDetachedIdle
	}

	header := tunnel.ShellHeader{
		Action:              tunnel.ShellOpen,
		Cols:                cols,
		Rows:                rows,
		IdleSeconds:         idle,
		WarnSeconds:         warn,
		DetachedIdleSeconds: min(max(1, seconds(detached)), idle),
	}

	if params.Record.Kind == KindExec {
		header.Container = params.Record.ContainerID
		header.Command = params.Command
		header.User = params.User
	}

	return header, nil
}

// seconds rounds a duration to whole seconds, for the agent.
func seconds(d time.Duration) uint32 {
	return uint32(min(max(d.Round(time.Second)/time.Second, 0), math.MaxUint32)) // #nosec G115 -- clamped
}

func checkSize(cols, rows uint) (uint16, uint16, error) {
	if cols < 1 || cols > tunnel.MaxTerminalSide || rows < 1 || rows > tunnel.MaxTerminalSide {
		return 0, 0, ErrInvalidSize
	}

	return uint16(cols), uint16(rows), nil // #nosec G115 -- checked against MaxTerminalSide above
}

// Get returns an open kept shell of the server from the records. It
// returns ErrNotFound when there is none with the ID.
func (s *Service) Get(ctx context.Context, serverID, id uuid.UUID) (OpenShell, error) {
	row, err := s.queries.GetTerminalSession(ctx, id)
	if store.IsNotFound(err) {
		return OpenShell{}, ErrNotFound
	}

	if err != nil {
		return OpenShell{}, fmt.Errorf("reading terminal session %s: %w", id, err)
	}

	if row.ServerID == nil || *row.ServerID != serverID || row.EndedAt != nil {
		return OpenShell{}, ErrNotFound
	}

	return toOpenShell(row), nil
}

// isTooOld reports whether the server's agent is connected and does not
// keep shells. An agent that is not connected is left to the opener, whose
// error says that the server is offline: its shells may well be running.
func (s *Service) isTooOld(serverID uuid.UUID) bool {
	version, isConnected := s.opener.Protocol(serverID)

	return isConnected && version < tunnel.ProtocolKeepsShells
}

// Attach attaches a new stream to a kept shell. The agent first sends what
// the shell printed lately. A stream that was attached before is told that
// it was taken over.
//
// It returns ErrNotFound when the shell has ended; its record is then
// ended too. It returns ErrNotKept when the agent does not keep shells,
// and the opener's errors as they are, as when the server is offline.
func (s *Service) Attach(ctx context.Context, serverID uuid.UUID, shell OpenShell, cols, rows uint) (*Session, error) {
	id := shell.ID

	if s.isTooOld(serverID) {
		return nil, ErrNotKept
	}

	sideCols, sideRows, err := checkSize(cols, rows)
	if err != nil {
		return nil, err
	}

	stream, err := s.opener.OpenShell(ctx, serverID, tunnel.ShellHeader{
		Action: tunnel.ShellAttach, ID: id.String(), Cols: sideCols, Rows: sideRows,
	})
	if _, isRefused := errors.AsType[*tunnel.RefusedError](err); isRefused {
		// The agent no longer has it: it ended while nobody watched.
		s.endRecord(ctx, id)

		return nil, ErrNotFound
	}

	if err != nil {
		return nil, err //nolint:wrapcheck // callers match the opener's errors
	}

	return s.newKeptSession(stream, id, shell.StartedAt.Add(s.maxAge)), nil
}

// EndKept ends a kept shell and its record. It returns once the agent says
// the shell is gone. A stream attached to it is told that it was ended.
//
// It returns ErrNotKept when the agent does not keep shells, and the
// opener's errors as they are: while the server is offline the shell
// cannot be ended, and its record stays open.
func (s *Service) EndKept(ctx context.Context, serverID, id uuid.UUID) error {
	if s.isTooOld(serverID) {
		return ErrNotKept
	}

	if err := s.endOnAgent(ctx, serverID, id); err != nil {
		return err
	}

	s.endRecord(ctx, id)

	return nil
}

func (s *Service) endOnAgent(ctx context.Context, serverID, id uuid.UUID) error {
	ctx, cancel := context.WithTimeout(ctx, endTimeout)
	defer cancel()

	stream, err := s.opener.OpenShell(ctx, serverID, tunnel.ShellHeader{Action: tunnel.ShellEnd, ID: id.String()})
	if err != nil {
		return err //nolint:wrapcheck // callers match the opener's errors
	}

	defer func() { _ = stream.Close() }()

	stop := context.AfterFunc(ctx, func() { _ = stream.Close() })
	defer stop()

	// The agent closes the stream once the shell is gone.
	if _, err := io.Copy(io.Discard, stream); err != nil && ctx.Err() == nil {
		return fmt.Errorf("ending shell %s: %w", id, err)
	}

	return ctx.Err() //nolint:wrapcheck // the deadline, as it is
}

// ListOpen returns the kept shells open on the server, oldest first, with
// what the agent says about each. It also ends the records of shells that
// ended while nobody was attached. A server whose agent does not keep
// shells has none.
func (s *Service) ListOpen(ctx context.Context, serverID uuid.UUID) ([]OpenShell, error) {
	if !s.KeepsShells(serverID) {
		return []OpenShell{}, nil
	}

	unlock := s.lockServer(serverID)
	infos, err := s.reconcileLocked(ctx, serverID)

	unlock()

	if err != nil {
		return nil, err
	}

	rows, err := s.queries.ListOpenTerminalSessionsOfServer(ctx, &serverID)
	if err != nil {
		return nil, fmt.Errorf("listing open terminal sessions: %w", err)
	}

	shells := make([]OpenShell, 0, len(rows))

	for _, row := range rows {
		info, isKept := infos[row.ID.String()]
		if !isKept {
			// Opened after the agent was asked.
			continue
		}

		shell := toOpenShell(row)
		shell.LastActivityAt = info.LastActivityAt
		shell.IsAttached = info.IsAttached

		shells = append(shells, shell)
	}

	return shells, nil
}

// OpenCounts returns, for each server that has any, how many terminal
// sessions are open on it, kept or not.
func (s *Service) OpenCounts(ctx context.Context) (map[uuid.UUID]int, error) {
	rows, err := s.queries.CountOpenTerminalSessionsByServer(ctx)
	if err != nil {
		return nil, fmt.Errorf("counting open terminal sessions: %w", err)
	}

	counts := make(map[uuid.UUID]int, len(rows))
	for _, row := range rows {
		counts[row.ServerID] = int(row.OpenSessions)
	}

	return counts, nil
}

// AgentConnected brings the records of a server up to date when its agent
// connects. An agent that keeps shells is asked which it has; with any
// other agent, no shell can have outlived the connection before.
func (s *Service) AgentConnected(ctx context.Context, serverID uuid.UUID) error {
	if s.KeepsShells(serverID) {
		unlock := s.lockServer(serverID)
		defer unlock()

		_, err := s.reconcileLocked(ctx, serverID)

		return err
	}

	return s.EndOpenOf(ctx, serverID)
}

// EndOpenOf ends every open record of a server. It is for a server whose
// shells cannot have survived, such as the development server when Kaze
// starts.
func (s *Service) EndOpenOf(ctx context.Context, serverID uuid.UUID) error {
	_, err := s.queries.EndOpenTerminalSessionsOfServer(ctx, store.EndOpenTerminalSessionsOfServerParams{
		ServerID: &serverID, Now: new(s.now()),
	})
	if err != nil {
		return fmt.Errorf("ending terminal sessions of server %s: %w", serverID, err)
	}

	return nil
}

// EndOrphans ends the open records of servers that were removed: their
// shells cannot be reached any more. It returns how many there were.
func (s *Service) EndOrphans(ctx context.Context) (int64, error) {
	ended, err := s.queries.EndOrphanTerminalSessions(ctx, new(s.now()))
	if err != nil {
		return 0, fmt.Errorf("ending terminal sessions of removed servers: %w", err)
	}

	return ended, nil
}

// reconcileLocked asks the agent which shells it keeps and compares that
// with the records of the server: a record whose shell is gone is ended,
// and a shell without an open record is ended on the agent. It returns
// what the agent said, by shell ID. The server's lock is held.
func (s *Service) reconcileLocked(ctx context.Context, serverID uuid.UUID) (map[string]tunnel.ShellInfo, error) {
	infos, err := s.listAgent(ctx, serverID)
	if err != nil {
		return nil, err
	}

	rows, err := s.queries.ListOpenTerminalSessionsOfServer(ctx, &serverID)
	if err != nil {
		return nil, fmt.Errorf("listing open terminal sessions: %w", err)
	}

	recorded := make(map[string]bool, len(rows))

	for _, row := range rows {
		recorded[row.ID.String()] = true

		if _, isKept := infos[row.ID.String()]; !isKept {
			s.endRecord(ctx, row.ID)
		}
	}

	for id := range infos {
		if recorded[id] {
			continue
		}

		// security: a shell with no open record has nobody who may reach
		// it, and nobody can be shown to have it. It does not run on.
		s.logger.WarnContext(ctx, "ending a shell kaze has no open record of",
			slog.String("server_id", serverID.String()), slog.String("shell", id))

		if shellID, err := uuid.Parse(id); err == nil {
			if err := s.endOnAgent(ctx, serverID, shellID); err != nil {
				s.logger.WarnContext(ctx, "ending a shell without a record", slog.Any("error", err))
			}
		}

		delete(infos, id)
	}

	return infos, nil
}

func (s *Service) listAgent(ctx context.Context, serverID uuid.UUID) (map[string]tunnel.ShellInfo, error) {
	ctx, cancel := context.WithTimeout(ctx, listTimeout)
	defer cancel()

	stream, err := s.opener.OpenShell(ctx, serverID, tunnel.ShellHeader{Action: tunnel.ShellList})
	if err != nil {
		return nil, err //nolint:wrapcheck // callers match the opener's errors
	}

	defer func() { _ = stream.Close() }()

	stop := context.AfterFunc(ctx, func() { _ = stream.Close() })
	defer stop()

	shells, err := tunnel.ReadShellList(stream)
	if err != nil {
		return nil, fmt.Errorf("asking server %s for its shells: %w", serverID, err)
	}

	infos := make(map[string]tunnel.ShellInfo, len(shells))
	for _, shell := range shells {
		infos[shell.ID] = shell
	}

	return infos, nil
}

// endRecord ends a record after its shell is gone. The caller's request
// may be over, so it does not use its cancellation.
func (s *Service) endRecord(ctx context.Context, id uuid.UUID) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), listTimeout)
	defer cancel()

	if err := s.End(ctx, id); err != nil {
		s.logger.ErrorContext(ctx, "ending terminal session record", slog.Any("error", err))
	}
}

func (s *Service) lockServer(serverID uuid.UUID) (unlock func()) {
	lock, _ := s.serverLocks.LoadOrStore(serverID, &sync.Mutex{})
	mu, _ := lock.(*sync.Mutex)
	mu.Lock()

	return mu.Unlock
}

// Nudge asks Run to sweep now rather than at the next minute: call it after
// anything that may take a permission away.
func (s *Service) Nudge() {
	select {
	case s.nudge <- struct{}{}:
	default:
	}
}

// Run sweeps once a minute and whenever nudged, until ctx ends.
func (s *Service) Run(ctx context.Context) {
	ticker := time.NewTicker(sweepInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		case <-s.nudge:
		}

		s.Sweep(ctx)
	}
}

// Sweep brings the records of every server whose agent keeps shells up to
// date with the agent, and ends the shells that were open for MaxAge and
// those whose owner may no longer have them: their account was disabled or
// deleted, or they lost the permission.
// Problems are logged; the next sweep tries again.
func (s *Service) Sweep(ctx context.Context) {
	servers, err := s.queries.ListServersWithOpenTerminalSessions(ctx)
	if err != nil {
		if ctx.Err() == nil {
			s.logger.ErrorContext(ctx, "listing servers with open terminals", slog.Any("error", err))
		}

		return
	}

	for _, serverID := range servers {
		if ctx.Err() != nil {
			return
		}

		if !s.KeepsShells(serverID) {
			continue
		}

		if err := s.sweepServer(ctx, serverID); err != nil && ctx.Err() == nil {
			s.logger.WarnContext(ctx, "checking the open terminals of a server",
				slog.String("server_id", serverID.String()), slog.Any("error", err))
		}
	}
}

func (s *Service) sweepServer(ctx context.Context, serverID uuid.UUID) error {
	shells, err := s.ListOpen(ctx, serverID)
	if err != nil {
		return err
	}

	shells = s.endExpired(ctx, serverID, shells)

	if s.allowed == nil {
		return nil
	}

	for _, shell := range shells {
		isAllowed, err := s.allowed(ctx, shell.UserID, serverID, shell.Kind)
		if err != nil {
			return err
		}

		if isAllowed {
			continue
		}

		if err := s.EndKept(ctx, serverID, shell.ID); err != nil {
			return err
		}

		s.logger.InfoContext(ctx, "ended a terminal whose owner may no longer have it",
			slog.String("server_id", serverID.String()), slog.String("shell", shell.ID.String()))
	}

	return nil
}

// endExpired ends the shells that have been open for maxAge, and returns
// the others. A shell that cannot be ended now is tried again next time.
func (s *Service) endExpired(ctx context.Context, serverID uuid.UUID, shells []OpenShell) []OpenShell {
	remaining := shells[:0]

	for _, shell := range shells {
		if s.now().Sub(shell.StartedAt) < s.maxAge {
			remaining = append(remaining, shell)

			continue
		}

		if err := s.EndKept(ctx, serverID, shell.ID); err != nil {
			s.logger.WarnContext(ctx, "ending a terminal that was open too long",
				slog.String("server_id", serverID.String()), slog.String("shell", shell.ID.String()),
				slog.Any("error", err))

			continue
		}

		s.logger.InfoContext(ctx, "ended a terminal that was open as long as it may be",
			slog.String("server_id", serverID.String()), slog.String("shell", shell.ID.String()))
	}

	return remaining
}

func toOpenShell(row store.TerminalSession) OpenShell {
	return OpenShell{
		ID:          row.ID,
		UserID:      row.UserID,
		UserEmail:   row.UserEmail,
		Kind:        Kind(row.Kind),
		ContainerID: row.ContainerID,
		StartedAt:   row.StartedAt,
	}
}

// UserGetter is what Permitted needs from the identity service.
type UserGetter interface {
	Get(ctx context.Context, id uuid.UUID) (identity.User, error)
}

// ServerGetter is what Permitted needs from the fleet service.
type ServerGetter interface {
	GetServer(ctx context.Context, id uuid.UUID) (fleet.Server, error)
}

// PermissionChecker is what Permitted needs from the access service.
type PermissionChecker interface {
	Can(ctx context.Context, subject access.Subject, p access.Permission, groupID uuid.UUID) (bool, error)
}

// Permitted returns the Allowed that holds while the owner's account exists
// and is enabled, the server is still there, and the owner holds the
// permission for its group: terminal.open for a shell on the server,
// container.exec for one inside a container.
func Permitted(users UserGetter, servers ServerGetter, permissions PermissionChecker) Allowed {
	return func(ctx context.Context, userID *uuid.UUID, serverID uuid.UUID, kind Kind) (bool, error) {
		if userID == nil {
			return false, nil
		}

		user, err := users.Get(ctx, *userID)
		if errors.Is(err, identity.ErrNotFound) {
			return false, nil
		}

		if err != nil {
			return false, fmt.Errorf("reading the owner of a terminal: %w", err)
		}

		if user.IsDisabled {
			return false, nil
		}

		server, err := servers.GetServer(ctx, serverID)
		if errors.Is(err, fleet.ErrServerNotFound) {
			return false, nil
		}

		if err != nil {
			return false, fmt.Errorf("reading the server of a terminal: %w", err)
		}

		subject := access.Subject{ID: user.ID, IsSuperadmin: user.IsSuperadmin}

		isAllowed, err := permissions.Can(ctx, subject, PermissionFor(kind), server.GroupID)
		if err != nil {
			return false, fmt.Errorf("checking the permission of a terminal's owner: %w", err)
		}

		return isAllowed, nil
	}
}

// PermissionFor is the permission a shell of the given kind needs.
func PermissionFor(kind Kind) access.Permission {
	if kind == KindExec {
		return access.ContainerExec
	}

	return access.TerminalOpen
}
