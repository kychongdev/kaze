package preview

import (
	"context"
	"errors"
	"fmt"
	"html"
	"log/slog"
	"net"
	"net/http"
	"net/http/httputil"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/kychongdev/kaze/internal/docker"
	"github.com/kychongdev/kaze/internal/hub"
	"github.com/kychongdev/kaze/internal/tunnel"
)

const (
	// idleConnTimeout is how long an unused connection to a container is
	// kept for the next request.
	idleConnTimeout = 30 * time.Second
	// maxIdleConnsPerPreview caps the unused connections kept per preview.
	maxIdleConnsPerPreview = 8
	// responseHeaderTimeout is how long an app may take to start answering.
	responseHeaderTimeout = 2 * time.Minute

	// The messages of the pages Kaze itself shows instead of an app.
	messageNoPreview = "There is no preview at this address. It may have been closed."
	messageOffline   = "The server this preview is on is not connected right now."
	messageNoAgent   = "The server this preview is on cannot serve previews."
	messageBroken    = "The app behind this preview did not answer."
)

// ServeHTTP serves a request for a hostname under the preview domain: it
// passes the request to the container's port, or says in plain words why
// there is nothing to show.
//
// security: nobody is logged in here and nothing of Kaze is reachable. The
// visitor talks to the app, and the app decides what it shows.
func (s *Service) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	name, isPreviewName := s.nameOf(r.Host)
	if !isPreviewName {
		writePage(w, http.StatusNotFound, messageNoPreview)

		return
	}

	if _, err := s.queries.GetPreviewByName(r.Context(), name); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			writePage(w, http.StatusNotFound, messageNoPreview)

			return
		}

		s.logger.ErrorContext(r.Context(), "looking up preview", slog.Any("error", err))
		writePage(w, http.StatusInternalServerError, "Kaze could not look this preview up. Try again.")

		return
	}

	// The server's read and write timeouts are meant for the API's short
	// requests. An app may stream, hold a WebSocket open or take an upload.
	controller := http.NewResponseController(w)
	_ = controller.SetReadDeadline(time.Time{})
	_ = controller.SetWriteDeadline(time.Time{})

	s.proxy.ServeHTTP(w, r)
}

// Route returns a handler that sends requests for hostnames under the
// preview domain to the previews and everything else to rest, which is the
// API and the dashboard.
//
// security: the split is by hostname alone and happens before anything
// else, so a request for a preview never meets a session, a cookie or a
// route of Kaze itself.
func (s *Service) Route(rest http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.Owns(r.Host) {
			s.ServeHTTP(w, r)

			return
		}

		rest.ServeHTTP(w, r)
	})
}

func (s *Service) newProxy() *httputil.ReverseProxy {
	scheme := "http"
	if s.domain != nil {
		scheme = s.domain.Scheme
	}

	return &httputil.ReverseProxy{
		Rewrite: func(request *httputil.ProxyRequest) {
			name, _ := s.nameOf(request.In.Host)

			// The app is spoken to in plain HTTP. The "host" here never
			// reaches DNS: it only tells dial which preview is meant and
			// keeps the connections of two previews apart.
			request.Out.URL.Scheme = "http"
			request.Out.URL.Host = name
			// The app sees the hostname the visitor used, as it would
			// behind any reverse proxy.
			request.Out.Host = request.In.Host

			request.SetXForwarded()
			// The visitor's scheme is the preview domain's, whatever the
			// last hop to Kaze used.
			request.Out.Header.Set("X-Forwarded-Proto", scheme)
		},
		Transport: &http.Transport{
			DialContext:           s.dial,
			MaxIdleConnsPerHost:   maxIdleConnsPerPreview,
			IdleConnTimeout:       idleConnTimeout,
			ResponseHeaderTimeout: responseHeaderTimeout,
			// The answer is passed on as the app sent it.
			DisableCompression: true,
		},
		// Every chunk goes out at once: apps stream events and logs.
		FlushInterval: -1,
		ErrorHandler:  s.handleProxyError,
		ErrorLog:      slog.NewLogLogger(s.logger.Handler(), slog.LevelDebug),
	}
}

// dial connects to the container port of the preview named by address.
// The HTTP transport calls it for every new connection, so a container
// that was recreated since the last one is found again by its name.
func (s *Service) dial(ctx context.Context, _, address string) (net.Conn, error) {
	name, _, err := net.SplitHostPort(address)
	if err != nil {
		return nil, fmt.Errorf("preview address %q: %w", address, err)
	}

	row, err := s.queries.GetPreviewByName(ctx, name)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}

	if err != nil {
		return nil, fmt.Errorf("looking up preview: %w", err)
	}

	target := tunnel.TCPHeader{Container: row.ContainerName, Port: uint16(row.Port)} // #nosec G115 -- the table only holds ports from 1 to 65535

	conn, err := s.opener.OpenTCP(ctx, row.ServerID, target)
	if err != nil {
		return nil, err //nolint:wrapcheck // handleProxyError matches the opener's errors
	}

	return conn, nil
}

// handleProxyError answers a request the app could not be reached for.
func (s *Service) handleProxyError(w http.ResponseWriter, r *http.Request, err error) {
	refused, isRefused := errors.AsType[*tunnel.RefusedError](err)

	switch {
	case isRefused:
		// The agent's own words: "The container is not running."
		writePage(w, http.StatusBadGateway, refused.Reason)
	case errors.Is(err, ErrNotFound):
		writePage(w, http.StatusNotFound, messageNoPreview)
	case errors.Is(err, docker.ErrOffline):
		writePage(w, http.StatusBadGateway, messageOffline)
	case errors.Is(err, hub.ErrNoAgent):
		writePage(w, http.StatusBadGateway, messageNoAgent)
	case errors.Is(err, context.Canceled):
		// The visitor left; there is nobody to answer.
	default:
		s.logger.DebugContext(r.Context(), "preview request failed", slog.Any("error", err))
		writePage(w, http.StatusBadGateway, messageBroken)
	}
}

// writePage answers with a small page of Kaze's own. It must look like
// nothing in particular: a visitor should not take it for part of the app.
func writePage(w http.ResponseWriter, status int, message string) {
	header := w.Header()
	header.Set("Content-Type", "text/html; charset=utf-8")
	header.Set("Cache-Control", "no-store")
	header.Set("X-Content-Type-Options", "nosniff")
	header.Set("Referrer-Policy", "no-referrer")
	// The page has no script and loads nothing.
	header.Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; frame-ancestors 'none'")
	w.WriteHeader(status)

	title := strconv.Itoa(status) + " " + http.StatusText(status)

	_, _ = fmt.Fprintf(w, pageTemplate, html.EscapeString(title), html.EscapeString(message))
}

// pageTemplate takes the title and the message, both already escaped.
const pageTemplate = `<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<meta name="robots" content="noindex">
<title>Kaze preview: %[1]s</title>
<style>
html { color-scheme: light dark; }
body { margin: 0; min-height: 100vh; display: flex; align-items: center; justify-content: center;
  font: 16px/1.5 system-ui, sans-serif; }
main { max-width: 32rem; padding: 2rem; }
h1 { font-size: 1.25rem; margin: 0 0 0.5rem; }
p { margin: 0 0 0.5rem; }
.small { font-size: 0.875rem; opacity: 0.75; }
</style>
</head>
<body>
<main>
<h1>This preview cannot be shown</h1>
<p>%[2]s</p>
<p class="small">This page is from Kaze, which serves the preview, not from the app itself. %[1]s.</p>
</main>
</body>
</html>
`
