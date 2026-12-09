package api

import (
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kychongdev/kaze/internal/tunnel"
)

func TestResolveClientIP(t *testing.T) {
	t.Parallel()

	proxies := []netip.Prefix{
		netip.MustParsePrefix("10.0.0.0/8"),
		netip.MustParsePrefix("127.0.0.1/32"),
	}

	tests := []struct {
		name       string
		remoteAddr string
		forwarded  []string
		trusted    []netip.Prefix
		expected   string
	}{
		{
			name:       "direct connection",
			remoteAddr: "203.0.113.7:51000",
			expected:   "203.0.113.7",
		},
		{
			// The attack this function exists to stop: a client that is not
			// behind our proxy makes up its own address.
			name:       "header from an untrusted client is ignored",
			remoteAddr: "203.0.113.7:51000",
			forwarded:  []string{"1.2.3.4"},
			trusted:    proxies,
			expected:   "203.0.113.7",
		},
		{
			name:       "header is ignored when no proxy is configured",
			remoteAddr: "10.0.0.5:51000",
			forwarded:  []string{"1.2.3.4"},
			expected:   "10.0.0.5",
		},
		{
			name:       "client behind one trusted proxy",
			remoteAddr: "10.0.0.5:51000",
			forwarded:  []string{"203.0.113.7"},
			trusted:    proxies,
			expected:   "203.0.113.7",
		},
		{
			// The client put 1.2.3.4 in the header itself; the proxy then
			// added the real address on the right.
			name:       "client-supplied entries on the left are ignored",
			remoteAddr: "10.0.0.5:51000",
			forwarded:  []string{"1.2.3.4, 203.0.113.7"},
			trusted:    proxies,
			expected:   "203.0.113.7",
		},
		{
			name:       "two trusted proxies in a row",
			remoteAddr: "10.0.0.5:51000",
			forwarded:  []string{"203.0.113.7, 10.0.0.9"},
			trusted:    proxies,
			expected:   "203.0.113.7",
		},
		{
			name:       "header split over several lines",
			remoteAddr: "10.0.0.5:51000",
			forwarded:  []string{"1.2.3.4", "203.0.113.7"},
			trusted:    proxies,
			expected:   "203.0.113.7",
		},
		{
			name:       "garbage in the header falls back to the proxy address",
			remoteAddr: "10.0.0.5:51000",
			forwarded:  []string{"not-an-address"},
			trusted:    proxies,
			expected:   "10.0.0.5",
		},
		{
			name:       "only proxies in the chain",
			remoteAddr: "10.0.0.5:51000",
			forwarded:  []string{"10.0.0.9"},
			trusted:    proxies,
			expected:   "10.0.0.5",
		},
		{
			name:       "ipv4 mapped in ipv6 is unwrapped",
			remoteAddr: "[::ffff:127.0.0.1]:51000",
			forwarded:  []string{"2001:db8::1"},
			trusted:    proxies,
			expected:   "2001:db8::1",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			request := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", http.NoBody)
			request.RemoteAddr = tt.remoteAddr

			for _, value := range tt.forwarded {
				request.Header.Add("X-Forwarded-For", value)
			}

			got := resolveClientIP(request, tt.trusted)

			assert.Equal(t, tt.expected, got.String())
		})
	}
}

func TestResolveClientIP_UnreadableRemoteAddr(t *testing.T) {
	t.Parallel()

	request := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", http.NoBody)
	request.RemoteAddr = "@"

	assert.False(t, resolveClientIP(request, nil).IsValid())
}

func TestServer_SecurityHeaders(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name         string
		publicURL    string
		expectedHSTS string
	}{
		{name: "https", publicURL: "https://kaze.example.com", expectedHSTS: hstsMaxAge},
		{name: "http on localhost", publicURL: "http://localhost:8080"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			publicURL, err := url.Parse(tt.publicURL)
			require.NoError(t, err)

			server := &Server{publicURL: publicURL, isSecure: publicURL.Scheme == "https"}
			handler := server.securityHeaders(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusNoContent)
			}))

			recorder := httptest.NewRecorder()
			handler.ServeHTTP(recorder, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", http.NoBody))

			header := recorder.Header()
			assert.Equal(t, "default-src 'none'; frame-ancestors 'none'", header.Get("Content-Security-Policy"))
			assert.Equal(t, "nosniff", header.Get("X-Content-Type-Options"))
			assert.Equal(t, "DENY", header.Get("X-Frame-Options"))
			assert.Equal(t, "no-referrer", header.Get("Referrer-Policy"))
			assert.Equal(t, "no-store", header.Get("Cache-Control"))
			assert.NotEmpty(t, header.Get("Permissions-Policy"))
			assert.Equal(t, tt.expectedHSTS, header.Get("Strict-Transport-Security"))
		})
	}
}

func TestSetupURL(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		publicURL string
		expected  string
	}{
		{name: "plain host", publicURL: "https://kaze.example.com", expected: "https://kaze.example.com/setup/tok"},
		{name: "trailing slash", publicURL: "https://kaze.example.com/", expected: "https://kaze.example.com/setup/tok"},
		{name: "under a path", publicURL: "https://example.com/kaze", expected: "https://example.com/kaze/setup/tok"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			publicURL, err := url.Parse(tt.publicURL)
			require.NoError(t, err)

			assert.Equal(t, tt.expected, SetupURL(publicURL, "tok"))
		})
	}
}

func TestBodyLimitFor(t *testing.T) {
	t.Parallel()

	assert.Equal(t, int64(maxBodyBytes), bodyLimitFor("/api/v1/auth/login"))
	assert.Equal(t, int64(maxBodyBytes), bodyLimitFor("/api/v1/servers/x/compose"))

	// A Compose file and a .env file of 1 MiB each do not fit in 1 MiB,
	// least of all as JSON.
	for _, path := range []string{
		"/api/v1/servers/x/compose/shop",
		"/api/v1/servers/x/compose/shop/import",
	} {
		assert.Equal(t, int64(maxComposeBodyBytes), bodyLimitFor(path), path)
	}

	assert.Greater(t, int64(maxComposeBodyBytes), int64(2*2*tunnel.MaxCommandFileBytes),
		"two files, each twice as long as JSON")
}

func TestUnescapePathParams(t *testing.T) {
	t.Parallel()

	decoded, err := unescapePathParams(map[string]string{
		"iid": "sha256%3Aabc",
		"cid": "web",
	})
	require.NoError(t, err)
	assert.Equal(t, map[string]string{"iid": "sha256:abc", "cid": "web"}, decoded)

	_, err = unescapePathParams(map[string]string{"cid": "bad%zz"})
	require.Error(t, err)
}
