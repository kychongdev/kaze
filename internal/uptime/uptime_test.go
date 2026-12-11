package uptime

import (
	"crypto/x509"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCheckParams(t *testing.T) {
	t.Parallel()

	group := uuid.New()

	t.Run("http takes the defaults", func(t *testing.T) {
		t.Parallel()

		params, err := checkParams(Params{GroupID: group, Name: " Site ", Kind: KindHTTP, URL: " https://example.com/health "})
		require.NoError(t, err)

		assert.Equal(t, "Site", params.Name)
		assert.Equal(t, "https://example.com/health", params.URL)
		assert.Equal(t, "GET", params.Method)
		assert.Equal(t, 200, params.StatusMin)
		assert.Equal(t, 399, params.StatusMax)
		assert.Equal(t, 10*time.Second, params.Timeout)
		assert.Equal(t, time.Minute, params.Interval)
		assert.Equal(t, 2, params.FailuresToDown)
	})

	t.Run("tcp drops what is for http", func(t *testing.T) {
		t.Parallel()

		params, err := checkParams(Params{
			GroupID: group, Name: "DB", Kind: KindTCP, Host: "[::1]", Port: 5432, URL: "https://x", Method: "GET",
		})
		require.NoError(t, err)

		assert.Equal(t, "::1", params.Host)
		assert.Empty(t, params.URL)
		assert.Empty(t, params.Method)
		assert.Equal(t, "[::1]:5432", Check{Kind: KindTCP, Host: params.Host, Port: params.Port}.Target())
	})

	tests := []struct {
		name   string
		params Params
		reason string
	}{
		{name: "no name", params: Params{GroupID: group, Kind: KindHTTP, URL: "https://x"}, reason: "name"},
		{name: "no group", params: Params{Name: "a", Kind: KindHTTP, URL: "https://x"}, reason: "group"},
		{name: "unknown kind", params: Params{GroupID: group, Name: "a", Kind: "icmp"}, reason: "http or tcp"},
		{name: "not http", params: Params{GroupID: group, Name: "a", Kind: KindHTTP, URL: "ftp://x"}, reason: "https://"},
		{name: "password in address", params: Params{GroupID: group, Name: "a", Kind: KindHTTP, URL: "https://u:p@x"}, reason: "password"},
		{name: "unknown method", params: Params{GroupID: group, Name: "a", Kind: KindHTTP, URL: "https://x", Method: "POST"}, reason: "GET or HEAD"},
		{name: "status range upside down", params: Params{GroupID: group, Name: "a", Kind: KindHTTP, URL: "https://x", StatusMin: 300, StatusMax: 200}, reason: "status"},
		{name: "text with HEAD", params: Params{GroupID: group, Name: "a", Kind: KindHTTP, URL: "https://x", Method: "HEAD", MustContain: "ok"}, reason: "HEAD"},
		{name: "no host", params: Params{GroupID: group, Name: "a", Kind: KindTCP, Port: 22}, reason: "host"},
		{name: "host with a port", params: Params{GroupID: group, Name: "a", Kind: KindTCP, Host: "db/5432", Port: 22}, reason: "host"},
		{name: "host with a colon and port", params: Params{GroupID: group, Name: "a", Kind: KindTCP, Host: "db:5432", Port: 5432}, reason: "without a port"},
		{name: "no port", params: Params{GroupID: group, Name: "a", Kind: KindTCP, Host: "db"}, reason: "port"},
		{name: "too often", params: Params{GroupID: group, Name: "a", Kind: KindTCP, Host: "db", Port: 1, Interval: 10 * time.Second}, reason: "30 seconds"},
		{name: "timeout as long as the interval", params: Params{GroupID: group, Name: "a", Kind: KindTCP, Host: "db", Port: 1, Interval: 30 * time.Second, Timeout: 30 * time.Second}, reason: "timeout"},
		{name: "too many failures", params: Params{GroupID: group, Name: "a", Kind: KindTCP, Host: "db", Port: 1, FailuresToDown: 11}, reason: "failures"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			_, err := checkParams(tt.params)
			require.ErrorIs(t, err, ErrInvalid)
			assert.Contains(t, err.Error(), tt.reason)
		})
	}
}

func newProbeService(opts ...Option) *Service {
	return New(nil, slog.New(slog.DiscardHandler), opts...)
}

func httpCheck(address string) Check {
	return Check{Kind: KindHTTP, URL: address, Method: "GET", StatusMin: 200, StatusMax: 399, Timeout: 2 * time.Second}
}

func TestProbe_HTTP(t *testing.T) {
	t.Parallel()

	mux := http.NewServeMux()
	mux.HandleFunc("/ok", func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "all is well") })
	mux.HandleFunc("/broken", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusServiceUnavailable) })
	mux.HandleFunc("/loop", func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, "/loop", http.StatusFound) })
	mux.HandleFunc("/moved", func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, "/ok", http.StatusMovedPermanently) })
	mux.HandleFunc("/slow", func(_ http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-time.After(5 * time.Second):
		}
	})

	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)

	service := newProbeService()

	t.Run("up", func(t *testing.T) {
		t.Parallel()

		found := service.probe(t.Context(), httpCheck(server.URL+"/ok"))
		assert.True(t, found.isUp, found.problem)
		assert.True(t, found.hasAnswer)
		assert.Equal(t, http.StatusOK, found.statusCode)
		assert.Nil(t, found.certExpiresAt, "a plain http address has no certificate")
	})

	t.Run("redirect is followed", func(t *testing.T) {
		t.Parallel()

		check := httpCheck(server.URL + "/moved")
		check.MustContain = "is well"

		found := service.probe(t.Context(), check)
		assert.True(t, found.isUp, found.problem)
	})

	t.Run("text missing", func(t *testing.T) {
		t.Parallel()

		check := httpCheck(server.URL + "/ok")
		check.MustContain = "ready"

		found := service.probe(t.Context(), check)
		assert.False(t, found.isUp)
		assert.Equal(t, `the answer does not contain "ready"`, found.problem)
	})

	t.Run("status outside the range", func(t *testing.T) {
		t.Parallel()

		found := service.probe(t.Context(), httpCheck(server.URL+"/broken"))
		assert.False(t, found.isUp)
		assert.True(t, found.hasAnswer, "an answer with the wrong status still has a response time")
		assert.Equal(t, "answered 503 Service Unavailable, expected 200 to 399", found.problem)
	})

	t.Run("a wider range takes it", func(t *testing.T) {
		t.Parallel()

		check := httpCheck(server.URL + "/broken")
		check.StatusMax = 599

		assert.True(t, service.probe(t.Context(), check).isUp)
	})

	t.Run("too many redirects", func(t *testing.T) {
		t.Parallel()

		found := service.probe(t.Context(), httpCheck(server.URL+"/loop"))
		assert.False(t, found.isUp)
		assert.Equal(t, "more than 5 redirects", found.problem)
	})

	t.Run("no answer in time", func(t *testing.T) {
		t.Parallel()

		check := httpCheck(server.URL + "/slow")
		check.Timeout = time.Second

		found := service.probe(t.Context(), check)
		assert.False(t, found.isUp)
		assert.False(t, found.hasAnswer)
		assert.Equal(t, "no answer within 1 second", found.problem)
	})
}

func TestProbe_HTTPS(t *testing.T) {
	t.Parallel()

	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "ok")
	}))
	t.Cleanup(server.Close)

	t.Run("the certificate's last day is read", func(t *testing.T) {
		t.Parallel()

		roots := x509.NewCertPool()
		roots.AddCert(server.Certificate())

		found := newProbeService(WithRootCAs(roots)).probe(t.Context(), httpCheck(server.URL))
		assert.True(t, found.isUp, found.problem)
		require.NotNil(t, found.certExpiresAt)
		assert.True(t, server.Certificate().NotAfter.Equal(*found.certExpiresAt))
	})

	t.Run("an unknown signer fails", func(t *testing.T) {
		t.Parallel()

		found := newProbeService().probe(t.Context(), httpCheck(server.URL))
		assert.False(t, found.isUp)
		assert.Equal(t, "the certificate is not signed by a known authority", found.problem)
	})
}

func TestProbe_TCP(t *testing.T) {
	t.Parallel()

	var config net.ListenConfig

	listener, err := config.Listen(t.Context(), "tcp", "127.0.0.1:0")
	require.NoError(t, err)

	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}

			_ = conn.Close()
		}
	}()

	address, ok := listener.Addr().(*net.TCPAddr)
	require.True(t, ok)

	service := newProbeService()
	check := Check{Kind: KindTCP, Host: "127.0.0.1", Port: address.Port, Timeout: 2 * time.Second}

	found := service.probe(t.Context(), check)
	assert.True(t, found.isUp, found.problem)

	require.NoError(t, listener.Close())

	found = service.probe(t.Context(), check)
	assert.False(t, found.isUp)
	assert.Equal(t, "connection refused", found.problem, "port "+strconv.Itoa(address.Port))
}

func TestStartDue_LongestWaitingFirst(t *testing.T) {
	t.Parallel()

	service := newProbeService()
	now := time.Now()
	r := &runner{slots: map[uuid.UUID]*slot{}, results: make(chan finished, parallel+2)}

	// Nine checks are due, at addresses nobody answers on; the one waiting
	// longest must be among the eight that start.
	oldest := uuid.New()

	for index := range parallel + 1 {
		id := uuid.New()
		if index == parallel {
			id = oldest
		}

		r.slots[id] = &slot{
			check: Check{ID: id, Kind: KindTCP, Host: "127.0.0.1", Port: 1, Timeout: time.Second, Interval: time.Minute},
			next:  now.Add(-time.Duration(index) * time.Second),
		}
	}

	service.startDue(t.Context(), r, now)
	r.calls.Wait()

	assert.Equal(t, parallel, r.running)
	assert.True(t, r.slots[oldest].isRunning, "the longest waiting starts first")
}

func TestCheck_IsStale(t *testing.T) {
	t.Parallel()

	changed := time.Date(2026, 12, 11, 3, 0, 0, 0, time.UTC)
	check := Check{IsEnabled: true, Interval: time.Minute, Timeout: 10 * time.Second, UpdatedAt: changed}
	last := &Result{At: changed.Add(time.Hour)}

	assert.False(t, check.IsStale(last, last.At.Add(3*time.Minute)))
	assert.True(t, check.IsStale(last, last.At.Add(4*time.Minute)))
	assert.True(t, check.IsStale(nil, changed.Add(4*time.Minute)), "never called since it was changed")

	check.IsEnabled = false
	assert.False(t, check.IsStale(last, last.At.Add(time.Hour)), "a check that is off is not stale")
}

func TestCertProblem(t *testing.T) {
	t.Parallel()

	failed := "the certificate is for another name"
	other := "connection refused"

	assert.Equal(t, failed, CertProblem(&Result{Error: &failed}))
	assert.Empty(t, CertProblem(&Result{Error: &other}))
	assert.Empty(t, CertProblem(&Result{IsUp: true}))
	assert.Empty(t, CertProblem(nil))
}
