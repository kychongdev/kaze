package api

import (
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	testIndex  = `<!doctype html><title>Kaze</title><div id="root"></div>`
	testScript = `console.log("kaze")`
)

// newUIServer returns a Server that serves a small stand-in dashboard.
func newUIServer(t *testing.T, publicURL string) *Server {
	t.Helper()

	parsed, err := url.Parse(publicURL)
	require.NoError(t, err)

	return &Server{
		publicURL: parsed,
		isSecure:  parsed.Scheme == "https",
		logger:    slog.New(slog.DiscardHandler),
		ui: fstest.MapFS{
			"index.html":            {Data: []byte(testIndex)},
			"favicon.svg":           {Data: []byte("<svg/>")},
			"assets/index-abc12.js": {Data: []byte(testScript)},
		},
	}
}

func requestUI(t *testing.T, server *Server, method, target string) *httptest.ResponseRecorder {
	t.Helper()

	recorder := httptest.NewRecorder()
	server.serveUI(recorder, httptest.NewRequestWithContext(t.Context(), method, target, nil))

	return recorder
}

func TestServeUI_Pages(t *testing.T) {
	t.Parallel()

	server := newUIServer(t, "https://kaze.example.com")

	// The dashboard routes in the browser, so every address that is not a
	// file gets the page itself.
	pages := []string{
		"/",
		"/servers",
		"/servers/01a2535b-9237-7582-817f-be08051293e6/containers/web",
		"/setup/tdWO--8WphYjwMtVQ-5yjcPYJMKX0ERbrR3gF6KVvOA",
		"/login?redirect=%2Fservers",
	}

	for _, page := range pages {
		reply := requestUI(t, server, http.MethodGet, page)

		require.Equal(t, http.StatusOK, reply.Code, page)
		assert.Equal(t, testIndex, reply.Body.String(), page)
		assert.Contains(t, reply.Header().Get("Content-Type"), "text/html", page)
		// The page names files by their hash, so it must never be reused
		// from a cache without asking.
		assert.Equal(t, "no-cache", reply.Header().Get("Cache-Control"), page)

		policy := reply.Header().Get("Content-Security-Policy")
		assert.Contains(t, policy, "default-src 'none'", page)
		assert.Contains(t, policy, "script-src 'self'", page)
		assert.Contains(t, policy, "connect-src 'self' wss://kaze.example.com", page)
		assert.Contains(t, policy, "frame-ancestors 'none'", page)
		// security: scripts never run inline or from another site.
		assert.NotContains(t, policy, "script-src 'self' 'unsafe-inline'", page)
		assert.NotContains(t, policy, "unsafe-eval", page)
	}

	head := requestUI(t, server, http.MethodHead, "/servers")
	assert.Equal(t, http.StatusOK, head.Code)
	assert.Empty(t, head.Body.String())

	// The page has one address. Its file name leads back to it.
	byName := requestUI(t, server, http.MethodGet, "/index.html")
	assert.Equal(t, http.StatusMovedPermanently, byName.Code)
	assert.Equal(t, "./", byName.Header().Get("Location"))
}

func TestServeUI_PlainHTTPUsesPlainWebSockets(t *testing.T) {
	t.Parallel()

	reply := requestUI(t, newUIServer(t, "http://localhost:8080"), http.MethodGet, "/")

	assert.Contains(t, reply.Header().Get("Content-Security-Policy"), "connect-src 'self' ws://localhost:8080")
}

func TestServeUI_Files(t *testing.T) {
	t.Parallel()

	server := newUIServer(t, "https://kaze.example.com")

	script := requestUI(t, server, http.MethodGet, "/assets/index-abc12.js")
	require.Equal(t, http.StatusOK, script.Code)
	assert.Equal(t, testScript, script.Body.String())
	assert.Contains(t, script.Header().Get("Content-Type"), "javascript")
	assert.Equal(t, "public, max-age=31536000, immutable", script.Header().Get("Cache-Control"),
		"a file with a hash in its name never changes")

	icon := requestUI(t, server, http.MethodGet, "/favicon.svg")
	require.Equal(t, http.StatusOK, icon.Code)
	assert.Equal(t, "no-cache", icon.Header().Get("Cache-Control"), "a file without a hash can change")

	// A file that is missing is missing. Answering a script request with
	// the page would hide the problem behind a syntax error.
	for _, missing := range []string{"/assets/index-old99.js", "/assets/", "/robots.txt", "/servers/app.js.map"} {
		reply := requestUI(t, server, http.MethodGet, missing)

		assert.Equal(t, http.StatusNotFound, reply.Code, missing)
		assert.NotContains(t, reply.Body.String(), "root", missing)
	}
}

// security: a path must never reach files outside the dashboard.
func TestServeUI_PathsStayInsideTheDashboard(t *testing.T) {
	t.Parallel()

	server := newUIServer(t, "https://kaze.example.com")

	for _, target := range []string{
		"/../index.html",
		"/assets/../../etc/passwd",
		"/assets/..%2f..%2fetc%2fpasswd",
		"/..%2f..%2fetc/passwd",
		"//etc/passwd",
	} {
		request := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", nil)
		request.URL.Path, _ = url.PathUnescape(target)

		recorder := httptest.NewRecorder()
		server.serveUI(recorder, request)

		// The page itself, "not found" or "bad request": never another file.
		isPage := recorder.Code == http.StatusOK && recorder.Body.String() == testIndex
		isRefused := recorder.Code == http.StatusNotFound || recorder.Code == http.StatusBadRequest
		assert.True(t, isPage || isRefused, "%s answered %d: %s", target, recorder.Code, recorder.Body.String())
		assert.NotContains(t, recorder.Body.String(), "root:", target)
	}
}

func TestServeUI_NotTheAPI(t *testing.T) {
	t.Parallel()

	server := newUIServer(t, "https://kaze.example.com")

	// A mistyped API address gets an API answer, not a web page.
	for _, target := range []string{"/api", "/api/", "/api/v2/servers", "/api/servers"} {
		reply := requestUI(t, server, http.MethodGet, target)

		require.Equal(t, http.StatusNotFound, reply.Code, target)
		assert.Equal(t, "application/problem+json", reply.Header().Get("Content-Type"), target)
	}

	// The dashboard is only read. Anything else is refused.
	for _, method := range []string{http.MethodPost, http.MethodPut, http.MethodDelete, http.MethodPatch} {
		reply := requestUI(t, server, method, "/servers")

		require.Equal(t, http.StatusMethodNotAllowed, reply.Code, method)
		assert.Equal(t, "GET, HEAD", reply.Header().Get("Allow"), method)
	}
}

func TestServeUI_BuildWithoutDashboard(t *testing.T) {
	t.Parallel()

	server := newUIServer(t, "https://kaze.example.com")
	server.ui = nil

	reply := requestUI(t, server, http.MethodGet, "/")

	// Someone who opens the address must be told why nothing is there.
	require.Equal(t, http.StatusNotFound, reply.Code)
	assert.Contains(t, reply.Header().Get("Content-Type"), "text/plain")
	assert.Contains(t, reply.Body.String(), "no dashboard")
	assert.Contains(t, reply.Body.String(), "make build")
	assert.True(t, strings.HasSuffix(reply.Body.String(), "\n"))
}
