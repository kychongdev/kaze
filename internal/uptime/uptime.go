// Package uptime checks that apps answer: Kaze calls an address (HTTP) or
// opens a connection to a host and port (TCP) on an interval, records what
// it found, and says when a check is down.
//
// A check is down after a number of failures in a row, so one lost packet
// does not wake anyone, and up again at the first success. The calls run
// from the Kaze process, a few at a time. What they find is kept in the
// database: every call for 30 days, the sums of each hour for a year, and
// every time a check was down. The alert rules read the state of each
// check from there.
package uptime

import (
	"context"
	"crypto/x509"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/kychongdev/kaze/internal/store"
)

// The kinds of check.
const (
	KindHTTP = "http"
	KindTCP  = "tcp"
)

// The states of a check. A check that has not run since it was made,
// changed or turned on has none.
const (
	StateUp   = "up"
	StateDown = "down"
)

// Defaults for what a check leaves out.
const (
	DefaultMethod         = "GET"
	DefaultStatusMin      = 200
	DefaultStatusMax      = 399
	DefaultTimeout        = 10 * time.Second
	DefaultInterval       = time.Minute
	DefaultFailuresToDown = 2
)

// Limits of a check's settings.
const (
	minInterval       = 30 * time.Second
	maxInterval       = time.Hour
	maxTimeout        = time.Minute
	maxFailuresToDown = 10
	maxNameLength     = 64
	maxURLLength      = 2048
	maxContainLength  = 256
	maxHostLength     = 253
)

// Errors returned by this package. Callers match them with errors.Is.
var (
	// ErrNotFound is returned for a check that does not exist.
	ErrNotFound = errors.New("uptime: check not found")
	// ErrInvalid is returned for settings that cannot be used. The error is
	// an *InvalidError that says why, in words for people.
	ErrInvalid = errors.New("uptime: invalid settings")
	// ErrChanged is returned for a change to a check that someone else
	// changed since it was read.
	ErrChanged = errors.New("uptime: the check was changed")
)

// InvalidError says what is wrong with a check's settings. It matches
// ErrInvalid.
type InvalidError struct {
	Reason string
}

func (e *InvalidError) Error() string { return "uptime: " + e.Reason }

// Is reports whether target is ErrInvalid.
func (e *InvalidError) Is(target error) bool { return target == ErrInvalid }

func invalid(reason string) error { return &InvalidError{Reason: reason} }

// Check is an address Kaze calls, or a host and port it connects to.
type Check struct {
	ID      uuid.UUID
	GroupID uuid.UUID
	Name    string
	Kind    string
	// URL, Method, StatusMin, StatusMax and MustContain are for HTTP.
	URL       string
	Method    string
	StatusMin int
	StatusMax int
	// MustContain is a text the answer must hold; empty for none.
	MustContain string
	// Host and Port are for TCP.
	Host           string
	Port           int
	Timeout        time.Duration
	Interval       time.Duration
	FailuresToDown int
	IsEnabled      bool
	// State is StateUp, StateDown, or empty while unknown.
	State      string
	StateSince *time.Time
	// LastError is the last failure, in words.
	LastError *string
	// CertExpiresAt is when the certificate of an https address runs out.
	CertExpiresAt *time.Time
	CreatedAt     time.Time
	UpdatedAt     time.Time
}

// staleIntervals is how many intervals a check that is on may go without
// a call before what it found is out of date.
const staleIntervals = 3

// IsStale reports whether a check that is on has not been called for
// three intervals and its timeout, so that its state is out of date: Kaze
// stopped calling it, or the calls cannot be recorded. last is its newest
// call; without one, the time counts from when the check was changed.
func (c Check) IsStale(last *Result, now time.Time) bool {
	if !c.IsEnabled {
		return false
	}

	since := c.UpdatedAt
	if last != nil && last.At.After(since) {
		since = last.At
	}

	return now.Sub(since) > staleIntervals*c.Interval+c.Timeout
}

// Target is what the check calls, for people: the address, or host:port.
func (c Check) Target() string {
	if c.Kind == KindTCP {
		return net.JoinHostPort(c.Host, strconv.Itoa(c.Port))
	}

	return c.URL
}

// Params describes a check to create, or what a check becomes. Zero values
// take the defaults. The kind of a check cannot change.
type Params struct {
	GroupID        uuid.UUID
	Name           string
	Kind           string
	URL            string
	Method         string
	StatusMin      int
	StatusMax      int
	MustContain    string
	Host           string
	Port           int
	Timeout        time.Duration
	Interval       time.Duration
	FailuresToDown int
	IsEnabled      bool
}

// Service manages checks and runs them. Create one with New and run the
// checks with Run.
type Service struct {
	pool    *pgxpool.Pool
	queries *store.Queries
	logger  *slog.Logger

	now        func() time.Time
	tick       time.Duration
	retryDelay time.Duration
	rootCAs    *x509.CertPool

	// reload tells Run that checks changed.
	reload chan struct{}

	// rounds is closed and replaced after every round of Run, for tests.
	roundsMu sync.Mutex
	rounds   chan struct{}
}

// Option changes how a Service behaves.
type Option func(*Service)

// WithClock replaces the clock, for tests.
func WithClock(now func() time.Time) Option {
	return func(s *Service) { s.now = now }
}

// WithTick changes how often Run looks for checks that are due, for tests.
func WithTick(tick time.Duration) Option {
	return func(s *Service) { s.tick = tick }
}

// WithRetryDelay changes how soon a check that failed is tried again, for
// tests.
func WithRetryDelay(delay time.Duration) Option {
	return func(s *Service) { s.retryDelay = delay }
}

// WithRootCAs makes HTTPS checks trust these certificates instead of the
// system's, for tests.
func WithRootCAs(pool *x509.CertPool) Option {
	return func(s *Service) { s.rootCAs = pool }
}

// New returns a Service.
func New(pool *pgxpool.Pool, logger *slog.Logger, opts ...Option) *Service {
	s := &Service{
		pool:       pool,
		queries:    store.New(pool),
		logger:     logger,
		now:        time.Now,
		tick:       time.Second,
		retryDelay: defaultRetryDelay,
		reload:     make(chan struct{}, 1),
		rounds:     make(chan struct{}),
	}

	for _, opt := range opts {
		opt(s)
	}

	return s
}

// ListChecks returns every check, by name.
func (s *Service) ListChecks(ctx context.Context) ([]Check, error) {
	rows, err := s.queries.ListUptimeChecks(ctx)
	if err != nil {
		return nil, fmt.Errorf("listing uptime checks: %w", err)
	}

	checks := make([]Check, 0, len(rows))
	for _, row := range rows {
		checks = append(checks, toCheck(row))
	}

	return checks, nil
}

// GetCheck returns one check.
func (s *Service) GetCheck(ctx context.Context, id uuid.UUID) (Check, error) {
	row, err := s.queries.GetUptimeCheck(ctx, id)
	if err != nil {
		return Check{}, notFoundOr(err, "getting uptime check")
	}

	return toCheck(row), nil
}

// CreateCheck adds a check. It runs within a second or so.
func (s *Service) CreateCheck(ctx context.Context, params Params, createdBy *uuid.UUID) (Check, error) {
	params, err := checkParams(params)
	if err != nil {
		return Check{}, err
	}

	row, err := s.queries.CreateUptimeCheck(ctx, store.CreateUptimeCheckParams{
		ID:              uuid.Must(uuid.NewV7()),
		GroupID:         params.GroupID,
		Name:            params.Name,
		Kind:            params.Kind,
		Url:             httpOnly(params, params.URL),
		Method:          httpOnly(params, params.Method),
		StatusMin:       httpNumber(params, params.StatusMin),
		StatusMax:       httpNumber(params, params.StatusMax),
		MustContain:     optional(params.MustContain),
		Host:            tcpOnly(params, params.Host),
		Port:            tcpNumber(params, params.Port),
		TimeoutSeconds:  seconds(params.Timeout),
		IntervalSeconds: seconds(params.Interval),
		FailuresToDown:  int32(params.FailuresToDown), // #nosec G115 -- checked to be at most 10
		IsEnabled:       params.IsEnabled,
		CreatedBy:       createdBy,
	})
	if err != nil {
		return Check{}, groupErrorOr(err, "creating uptime check")
	}

	s.changed()

	return toCheck(row), nil
}

// UpdateCheck changes a check. readUpdatedAt is the check's UpdatedAt
// when it was read: a check changed since is ErrChanged.
//
// A change to what is called, or how, forgets what the check found so far
// and ends an open outage: it was about the old settings. A new name or
// group alone keeps it.
func (s *Service) UpdateCheck(ctx context.Context, id uuid.UUID, params Params, readUpdatedAt time.Time) (Check, error) {
	var updated store.UptimeCheck

	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		queries := s.queries.WithTx(tx)

		current, err := queries.GetUptimeCheck(ctx, id)
		if err != nil {
			return notFoundOr(err, "getting uptime check")
		}

		params.Kind = current.Kind

		if params, err = checkParams(params); err != nil {
			return err
		}

		if !current.UpdatedAt.Equal(readUpdatedAt) {
			return ErrChanged
		}

		if isSameCalling(toCheck(current), params) {
			updated, err = queries.RenameUptimeCheck(ctx, store.RenameUptimeCheckParams{
				ID: id, GroupID: params.GroupID, Name: params.Name, ReadUpdatedAt: readUpdatedAt,
			})

			return changedOr(err, "renaming uptime check")
		}

		updated, err = queries.UpdateUptimeCheck(ctx, store.UpdateUptimeCheckParams{
			ID:              id,
			GroupID:         params.GroupID,
			Name:            params.Name,
			Url:             httpOnly(params, params.URL),
			Method:          httpOnly(params, params.Method),
			StatusMin:       httpNumber(params, params.StatusMin),
			StatusMax:       httpNumber(params, params.StatusMax),
			MustContain:     optional(params.MustContain),
			Host:            tcpOnly(params, params.Host),
			Port:            tcpNumber(params, params.Port),
			TimeoutSeconds:  seconds(params.Timeout),
			IntervalSeconds: seconds(params.Interval),
			FailuresToDown:  int32(params.FailuresToDown), // #nosec G115 -- checked to be at most 10
			IsEnabled:       params.IsEnabled,
			ReadUpdatedAt:   readUpdatedAt,
		})
		if err != nil {
			return changedOr(err, "updating uptime check")
		}

		if err := queries.EndUptimeOutage(ctx, store.EndUptimeOutageParams{CheckID: id, EndedAt: new(s.now())}); err != nil {
			return fmt.Errorf("ending the outage of an uptime check: %w", err)
		}

		return nil
	})
	if err != nil {
		return Check{}, err
	}

	s.changed()

	return toCheck(updated), nil
}

// isSameCalling reports whether new settings call the same thing in the
// same way, and judge it the same, as a check does now: only the name or
// group differ.
func isSameCalling(current Check, params Params) bool {
	return current.URL == params.URL &&
		current.Method == params.Method &&
		current.StatusMin == params.StatusMin &&
		current.StatusMax == params.StatusMax &&
		current.MustContain == params.MustContain &&
		current.Host == params.Host &&
		current.Port == params.Port &&
		current.Timeout == params.Timeout &&
		current.Interval == params.Interval &&
		current.FailuresToDown == params.FailuresToDown &&
		current.IsEnabled == params.IsEnabled
}

// changedOr is ErrChanged for an update that found no row: the check
// changed since it was read in the same transaction.
func changedOr(err error, doing string) error {
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrChanged
	}

	if err != nil {
		return groupErrorOr(err, doing)
	}

	return nil
}

// DeleteCheck removes a check and everything it found.
func (s *Service) DeleteCheck(ctx context.Context, id uuid.UUID) error {
	deleted, err := s.queries.DeleteUptimeCheck(ctx, id)
	if err != nil {
		return fmt.Errorf("deleting uptime check: %w", err)
	}

	if deleted == 0 {
		return ErrNotFound
	}

	s.changed()

	return nil
}

// changed tells Run to read the checks again.
func (s *Service) changed() {
	select {
	case s.reload <- struct{}{}:
	default:
	}
}

// checkParams checks a check's settings, puts in the defaults and returns
// them cleaned up.
func checkParams(params Params) (Params, error) {
	params.Name = strings.TrimSpace(params.Name)
	if params.Name == "" || len([]rune(params.Name)) > maxNameLength {
		return params, invalid(fmt.Sprintf("Enter a name of at most %d characters.", maxNameLength))
	}

	if params.GroupID == uuid.Nil {
		return params, invalid("Choose the group the check belongs to.")
	}

	var err error

	switch params.Kind {
	case KindHTTP:
		params, err = checkHTTP(params)
	case KindTCP:
		params, err = checkTCP(params)
	default:
		err = invalid("The kind of check must be http or tcp.")
	}

	if err != nil {
		return params, err
	}

	return checkTiming(params)
}

func checkHTTP(params Params) (Params, error) {
	params.URL = strings.TrimSpace(params.URL)
	params.Host, params.Port = "", 0

	if err := checkURL(params.URL); err != nil {
		return params, err
	}

	if params.Method == "" {
		params.Method = DefaultMethod
	}

	if params.Method != http.MethodGet && params.Method != http.MethodHead {
		return params, invalid("The method must be GET or HEAD.")
	}

	return checkAnswer(params)
}

func checkURL(address string) error {
	parsed, err := url.Parse(address)
	if address == "" || len(address) > maxURLLength || err != nil ||
		parsed.Host == "" || (parsed.Scheme != "https" && parsed.Scheme != "http") {
		return invalid("The address must start with https:// or http://.")
	}

	if parsed.User != nil {
		return invalid("Put no user name or password in the address: it is shown to everyone who may see the check.")
	}

	return nil
}

// checkAnswer checks what an HTTP check expects of the answer.
func checkAnswer(params Params) (Params, error) {
	if params.StatusMin == 0 && params.StatusMax == 0 {
		params.StatusMin, params.StatusMax = DefaultStatusMin, DefaultStatusMax
	}

	if params.StatusMin < 100 || params.StatusMax > 599 || params.StatusMin > params.StatusMax {
		return params, invalid("The expected status codes are a range between 100 and 599, such as 200 to 399.")
	}

	if len([]rune(params.MustContain)) > maxContainLength {
		return params, invalid(fmt.Sprintf("The text the answer must contain is at most %d characters.", maxContainLength))
	}

	if params.MustContain != "" && params.Method != http.MethodGet {
		return params, invalid("A HEAD request gets no body, so it cannot look for a text. Use GET.")
	}

	return params, nil
}

func checkTCP(params Params) (Params, error) {
	params.Host = strings.TrimSpace(params.Host)
	params.URL, params.Method, params.MustContain = "", "", ""
	params.StatusMin, params.StatusMax = 0, 0

	// An IPv6 address may be typed in brackets, as in an address.
	params.Host = strings.TrimSuffix(strings.TrimPrefix(params.Host, "["), "]")

	if params.Host == "" || len(params.Host) > maxHostLength || strings.ContainsAny(params.Host, " /\t") || hasPort(params.Host) {
		return params, invalid("Enter the host name or IP address to connect to, without a port.")
	}

	if params.Port < 1 || params.Port > 65535 {
		return params, invalid("The port is a number from 1 to 65535.")
	}

	return params, nil
}

// hasPort reports whether a host was typed with a port, as in db:5432. An
// IPv6 address has several colons and is no host with a port.
func hasPort(host string) bool {
	before, after, isFound := strings.Cut(host, ":")
	if !isFound || before == "" || strings.Contains(after, ":") {
		return false
	}

	_, err := strconv.Atoi(after)

	return err == nil
}

func checkTiming(params Params) (Params, error) {
	if params.Timeout == 0 {
		params.Timeout = DefaultTimeout
	}

	if params.Interval == 0 {
		params.Interval = DefaultInterval
	}

	if params.FailuresToDown == 0 {
		params.FailuresToDown = DefaultFailuresToDown
	}

	params.Timeout = params.Timeout.Truncate(time.Second)
	params.Interval = params.Interval.Truncate(time.Second)

	if params.Interval < minInterval || params.Interval > maxInterval {
		return params, invalid("A check runs every 30 seconds to every hour.")
	}

	if params.Timeout < time.Second || params.Timeout > maxTimeout || params.Timeout >= params.Interval {
		return params, invalid("The timeout is 1 to 60 seconds, and shorter than the interval.")
	}

	if params.FailuresToDown < 1 || params.FailuresToDown > maxFailuresToDown {
		return params, invalid(fmt.Sprintf("A check is down after 1 to %d failures in a row.", maxFailuresToDown))
	}

	return params, nil
}

func groupErrorOr(err error, doing string) error {
	if store.IsForeignKeyViolation(err) {
		return invalid("That group does not exist anymore.")
	}

	return notFoundOr(err, doing)
}

func notFoundOr(err error, doing string) error {
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}

	return fmt.Errorf("%s: %w", doing, err)
}

func toCheck(row store.UptimeCheck) Check {
	check := Check{
		ID:             row.ID,
		GroupID:        row.GroupID,
		Name:           row.Name,
		Kind:           row.Kind,
		URL:            deref(row.Url),
		Method:         deref(row.Method),
		StatusMin:      int(deref(row.StatusMin)),
		StatusMax:      int(deref(row.StatusMax)),
		MustContain:    deref(row.MustContain),
		Host:           deref(row.Host),
		Port:           int(deref(row.Port)),
		Timeout:        time.Duration(row.TimeoutSeconds) * time.Second,
		Interval:       time.Duration(row.IntervalSeconds) * time.Second,
		FailuresToDown: int(row.FailuresToDown),
		IsEnabled:      row.IsEnabled,
		State:          deref(row.State),
		StateSince:     row.StateSince,
		LastError:      row.LastError,
		CertExpiresAt:  row.CertExpiresAt,
		CreatedAt:      row.CreatedAt,
		UpdatedAt:      row.UpdatedAt,
	}

	return check
}

func deref[T any](value *T) T {
	if value == nil {
		var zero T

		return zero
	}

	return *value
}

func optional(value string) *string {
	if value == "" {
		return nil
	}

	return &value
}

func httpOnly(params Params, value string) *string {
	if params.Kind != KindHTTP {
		return nil
	}

	return &value
}

func tcpOnly(params Params, value string) *string {
	if params.Kind != KindTCP {
		return nil
	}

	return &value
}

func httpNumber(params Params, value int) *int32 {
	if params.Kind != KindHTTP {
		return nil
	}

	return new(int32(value)) // #nosec G115 -- a status code, checked
}

func tcpNumber(params Params, value int) *int32 {
	if params.Kind != KindTCP {
		return nil
	}

	return new(int32(value)) // #nosec G115 -- a port, checked
}

func seconds(span time.Duration) int32 {
	return int32(span / time.Second) // #nosec G115 -- checked to be at most an hour
}
