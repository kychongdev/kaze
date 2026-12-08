package preview

import (
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// serviceFor returns a Service for the pure parts: it has no database.
func serviceFor(t *testing.T, domain string) *Service {
	t.Helper()

	service := &Service{logger: slog.New(slog.DiscardHandler)}

	if domain != "" {
		parsed, err := url.Parse(domain)
		require.NoError(t, err)

		service.domain = parsed
	}

	service.proxy = service.newProxy()

	return service
}

func TestNewName(t *testing.T) {
	t.Parallel()

	seen := map[string]bool{}

	for range 200 {
		name := newName()

		require.Len(t, name, nameLength)
		require.Empty(t, strings.Trim(name, nameAlphabet), "only characters of the alphabet: %q", name)
		require.False(t, seen[name], "a name came twice")

		seen[name] = true
	}
}

func TestService_Owns(t *testing.T) {
	t.Parallel()

	service := serviceFor(t, "https://preview.example.com")

	owned := []string{
		"preview.example.com",
		"abcdefghijklmnop.preview.example.com",
		"anything.at.all.preview.example.com",
		"ABCDEFGHIJKLMNOP.Preview.Example.COM",
		"abcdefghijklmnop.preview.example.com:443",
		"abcdefghijklmnop.preview.example.com.",
	}
	for _, host := range owned {
		assert.True(t, service.Owns(host), host)
	}

	// security: a hostname that only looks alike belongs to somebody else,
	// and the dashboard's own must never be taken for a preview.
	foreign := []string{
		"kaze.example.com",
		"example.com",
		"notpreview.example.com",
		"preview.example.com.evil.test",
		"evilpreview.example.com",
		"",
	}
	for _, host := range foreign {
		assert.False(t, service.Owns(host), host)
	}
}

func TestService_NameOf(t *testing.T) {
	t.Parallel()

	service := serviceFor(t, "http://203.0.113.10.sslip.io")

	name, isName := service.nameOf("k3f5x2ab7q2m5z4w.203.0.113.10.sslip.io:80")
	assert.True(t, isName)
	assert.Equal(t, "k3f5x2ab7q2m5z4w", name)

	name, isName = service.nameOf("K3F5X2AB7Q2M5Z4W.203.0.113.10.SSLIP.IO")
	assert.True(t, isName, "hostnames are not case sensitive")
	assert.Equal(t, "k3f5x2ab7q2m5z4w", name)

	notNames := []string{
		"203.0.113.10.sslip.io",
		"short.203.0.113.10.sslip.io",
		"k3f5x2ab7q2m5z4wx.203.0.113.10.sslip.io",
		"a.k3f5x2ab7q2m5z4w.203.0.113.10.sslip.io",
		"k3f5x2ab7q1m8z4w.203.0.113.10.sslip.io", // 1 and 8 are not in the alphabet
		"k3f5x2ab_q2m5z4w.203.0.113.10.sslip.io",
		"k3f5x2ab7q2m5z4w.203.0.113.11.sslip.io",
	}
	for _, host := range notNames {
		_, isName := service.nameOf(host)
		assert.False(t, isName, host)
	}
}

func TestService_URLOf(t *testing.T) {
	t.Parallel()

	assert.Equal(t, "http://abc.203.0.113.10.sslip.io", serviceFor(t, "http://203.0.113.10.sslip.io").urlOf("abc"))
	assert.Equal(t, "https://abc.preview.example.com", serviceFor(t, "https://preview.example.com").urlOf("abc"))
	// A port in the domain is part of every link: the visitor needs it.
	assert.Equal(t, "http://abc.preview.localhost:8080", serviceFor(t, "http://preview.localhost:8080").urlOf("abc"))
}

func TestService_TurnedOff(t *testing.T) {
	t.Parallel()

	service := serviceFor(t, "")

	assert.False(t, service.IsEnabled())
	assert.False(t, service.Owns("abcdefghijklmnop.preview.example.com"))
	assert.Empty(t, service.urlOf("abc"))

	_, err := service.Create(t.Context(), CreateParams{ContainerName: "web", Port: 80})
	require.ErrorIs(t, err, ErrDisabled)

	isOpen, err := service.IsOpen(t.Context(), "abcdefghijklmnop.preview.example.com")
	require.NoError(t, err)
	assert.False(t, isOpen)

	// With previews off every request goes on to Kaze itself.
	reached := false
	handler := service.Route(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { reached = true }))

	handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequestWithContext(t.Context(), http.MethodGet, "http://anything.example.com/", nil))
	assert.True(t, reached)
}

func TestService_Create_RefusesBeforeTheDatabase(t *testing.T) {
	t.Parallel()

	service := serviceFor(t, "http://preview.test")

	for _, port := range []int{0, -1, 65536} {
		_, err := service.Create(t.Context(), CreateParams{ContainerName: "web", Port: port})
		require.ErrorIs(t, err, ErrInvalidPort, "%d", port)
	}

	for _, name := range []string{"", "a/b", "host:22", "-dash"} {
		_, err := service.Create(t.Context(), CreateParams{ContainerName: name, Port: 80})
		require.ErrorIs(t, err, ErrInvalidContainer, "%q", name)
	}
}

func TestWritePage_EscapesAndLocksDown(t *testing.T) {
	t.Parallel()

	recorder := httptest.NewRecorder()

	// The message can be an agent's words, so it is treated as text.
	writePage(recorder, http.StatusBadGateway, `<script>alert("x")</script>`)

	body := recorder.Body.String()

	assert.Equal(t, http.StatusBadGateway, recorder.Code)
	assert.NotContains(t, body, "<script>")
	assert.Contains(t, body, "&lt;script&gt;")
	assert.Contains(t, body, "502 Bad Gateway")
	assert.Contains(t, recorder.Header().Get("Content-Security-Policy"), "default-src 'none'")
	assert.Equal(t, "nosniff", recorder.Header().Get("X-Content-Type-Options"))
	assert.Equal(t, "no-store", recorder.Header().Get("Cache-Control"))
}
