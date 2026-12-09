// Package audit keeps the audit log: who did what, to what, from where, and
// whether it was allowed. Entries are append-only and are kept for a fixed
// time, after which whole months are dropped.
package audit

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/netip"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/kychongdev/kaze/internal/store"
)

const (
	// defaultRetention is how long entries are kept when no option sets it.
	defaultRetention = 365 * 24 * time.Hour
	// minRetention keeps the current month's partition from being dropped.
	minRetention = 24 * time.Hour
	// recordTimeout bounds one write of an entry.
	recordTimeout = 5 * time.Second

	defaultListLimit = 100
	// areaSuffix ends an action filter that matches a whole area, such as
	// "container.*".
	areaSuffix   = ".*"
	maxListLimit = 500
)

// ErrInvalidOption is returned by New when an option has a bad value.
var ErrInvalidOption = errors.New("audit: invalid option")

// Result says how the audited action ended.
type Result string

// Results an entry can carry. The zero value is not a valid result.
const (
	ResultOK     Result = "ok"
	ResultDenied Result = "denied"
	ResultError  Result = "error"
)

// Entry is one line of the audit log. Detail must never contain secrets:
// no passwords, codes, tokens or environment values.
type Entry struct {
	// ID and At are set by the database; they are ignored by Record.
	ID int64
	At time.Time

	UserID *uuid.UUID
	// UserEmail is stored next to the ID so the entry still reads well after
	// the user is deleted.
	UserEmail string
	IP        *netip.Addr
	Action    string
	GroupID   *uuid.UUID
	ServerID  *uuid.UUID
	Target    string
	Detail    map[string]any
	Result    Result
}

// Filter narrows down List.
type Filter struct {
	// IncludeGlobal adds entries that belong to no group: logins and user,
	// role and group management.
	IncludeGlobal bool
	// AllGroups adds the entries of every group; otherwise only the groups
	// in GroupIDs are included.
	AllGroups bool
	GroupIDs  []uuid.UUID

	UserID *uuid.UUID
	// Action matches one action name exactly, or every action of an area
	// when written as "container.*". Empty matches all.
	Action string
	From   *time.Time
	To     *time.Time
	// BeforeID returns entries older than this entry, for paging.
	BeforeID *int64
	// Limit caps the number of entries; 0 means 100, and 500 is the most.
	Limit int
}

// Log writes and reads audit entries and looks after the table's monthly
// partitions.
type Log struct {
	pool      *pgxpool.Pool
	queries   *store.Queries
	logger    *slog.Logger
	retention time.Duration
}

// Option changes how a Log behaves.
type Option func(*Log) error

// WithRetention sets how long entries are kept. The default is one year.
func WithRetention(retention time.Duration) Option {
	return func(l *Log) error {
		if retention < minRetention {
			return errors.Join(ErrInvalidOption, errors.New("retention must be at least 24h"))
		}

		l.retention = retention

		return nil
	}
}

// New returns a Log storing entries through pool. Failures to write an entry
// are reported to logger.
func New(pool *pgxpool.Pool, logger *slog.Logger, opts ...Option) (*Log, error) {
	l := &Log{
		pool:      pool,
		queries:   store.New(pool),
		logger:    logger,
		retention: defaultRetention,
	}

	for _, opt := range opts {
		if err := opt(l); err != nil {
			return nil, err
		}
	}

	return l, nil
}

// Record writes one entry. It does not return an error: the action the entry
// describes has already happened, so a failed write must not fail the
// request. The failure is logged instead, without the entry's details.
func (l *Log) Record(ctx context.Context, entry Entry) {
	// The request may already be cancelled (the client went away); the entry
	// must still be written.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), recordTimeout)
	defer cancel()

	if err := l.insert(ctx, entry); err != nil {
		l.logger.ErrorContext(ctx, "audit entry was not written",
			"error", err,
			"action", entry.Action,
			"result", string(entry.Result),
		)
	}
}

func (l *Log) insert(ctx context.Context, entry Entry) error {
	if entry.Result == "" {
		return errors.New("audit: entry has no result")
	}

	detail := []byte("{}")

	if len(entry.Detail) > 0 {
		encoded, err := json.Marshal(entry.Detail)
		if err != nil {
			return fmt.Errorf("encoding audit detail: %w", err)
		}

		detail = encoded
	}

	err := l.queries.InsertAudit(ctx, store.InsertAuditParams{
		UserID:    entry.UserID,
		UserEmail: entry.UserEmail,
		Ip:        entry.IP,
		Action:    entry.Action,
		GroupID:   entry.GroupID,
		ServerID:  entry.ServerID,
		Target:    entry.Target,
		Detail:    detail,
		Result:    string(entry.Result),
	})
	if err != nil {
		return fmt.Errorf("inserting audit entry: %w", err)
	}

	return nil
}

// List returns entries matching filter, newest first.
func (l *Log) List(ctx context.Context, filter Filter) ([]Entry, error) {
	limit := filter.Limit
	if limit <= 0 {
		limit = defaultListLimit
	}

	limit = min(limit, maxListLimit)

	var action, prefix *string

	switch {
	case strings.HasSuffix(filter.Action, areaSuffix):
		// "container.*" keeps its dot: "container" alone would also match
		// "containers.list".
		prefix = new(strings.TrimSuffix(filter.Action, "*"))
	case filter.Action != "":
		action = &filter.Action
	}

	groupIDs := filter.GroupIDs
	if groupIDs == nil {
		groupIDs = []uuid.UUID{}
	}

	rows, err := l.queries.ListAudit(ctx, store.ListAuditParams{
		IncludeGlobal: filter.IncludeGlobal,
		AllGroups:     filter.AllGroups,
		GroupIds:      groupIDs,
		UserID:        filter.UserID,
		Action:        action,
		ActionPrefix:  prefix,
		FromAt:        filter.From,
		ToAt:          filter.To,
		BeforeID:      filter.BeforeID,
		MaxRows:       int32(limit), // limit is clamped to maxListLimit above
	})
	if err != nil {
		return nil, fmt.Errorf("listing audit entries: %w", err)
	}

	entries := make([]Entry, 0, len(rows))

	for _, row := range rows {
		entry, err := toEntry(row)
		if err != nil {
			return nil, err
		}

		entries = append(entries, entry)
	}

	return entries, nil
}

func toEntry(row store.AuditLog) (Entry, error) {
	detail := map[string]any{}

	if len(row.Detail) > 0 {
		if err := json.Unmarshal(row.Detail, &detail); err != nil {
			return Entry{}, fmt.Errorf("decoding audit detail: %w", err)
		}
	}

	return Entry{
		ID:        row.ID,
		At:        row.At,
		UserID:    row.UserID,
		UserEmail: row.UserEmail,
		IP:        row.Ip,
		Action:    row.Action,
		GroupID:   row.GroupID,
		ServerID:  row.ServerID,
		Target:    row.Target,
		Detail:    detail,
		Result:    Result(row.Result),
	}, nil
}
