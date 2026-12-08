package api

import (
	"errors"
	"io/fs"
	"net/http"
	"path"
	"strings"
)

const (
	uiIndex = "index.html"
	// uiAssets is where the dashboard's build puts files whose names
	// contain a hash of their content.
	uiAssets = "assets/"

	// A file with a hash in its name never changes, so browsers may keep
	// it for a year. The page that names those files must be asked for
	// again every time, or a new release would not be picked up.
	cacheForever = "public, max-age=31536000, immutable"
	cacheNever   = "no-cache"

	// routeDashboard is what the request log calls every request for the
	// dashboard's own files. The real path is not logged, because a setup
	// link's token is part of it.
	routeDashboard = "dashboard"

	noDashboard = "This build of Kaze has no dashboard.\n\n" +
		"Build it with `make build`, or run `npm run dev` in web/ while developing.\n" +
		"The API is at " + BasePath + ".\n"
)

// uiContentPolicy is the content security policy of the dashboard's pages.
// The API's own answers keep the stricter "nothing at all" policy.
//
// Scripts come from Kaze itself only: no inline script, no eval, no other
// site. Styles may also be inline, because the terminal and the toast
// library add style elements while running; an injected style can change
// how the page looks but cannot run code. Connections (fetch and
// WebSocket) go to Kaze only.
func (s *Server) uiContentPolicy() string {
	socketScheme := "ws"
	if s.isSecure {
		socketScheme = "wss"
	}

	return strings.Join([]string{
		"default-src 'none'",
		"script-src 'self'",
		"style-src 'self' 'unsafe-inline'",
		"img-src 'self' data:",
		"font-src 'self'",
		// Not every browser counts a WebSocket to the same host as 'self'.
		"connect-src 'self' " + socketScheme + "://" + s.publicURL.Host,
		"base-uri 'none'",
		"form-action 'self'",
		"frame-ancestors 'none'",
	}, "; ")
}

// serveUI answers every request that is not for the API with the
// dashboard: a file of the build when the path names one, and the page
// itself for everything else, because the dashboard does its own routing
// (/servers/..., /setup/...) in the browser.
func (s *Server) serveUI(w http.ResponseWriter, r *http.Request) {
	stateFrom(r.Context()).label = routeDashboard

	// A path under /api that reached this handler is a mistyped API
	// address. Answering it with a web page would only confuse a client.
	if r.URL.Path == "/api" || strings.HasPrefix(r.URL.Path, "/api/") {
		s.writeProblem(w, r, http.StatusNotFound, "No such endpoint.")

		return
	}

	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		s.writeProblem(w, r, http.StatusMethodNotAllowed, "")

		return
	}

	if s.ui == nil {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(http.StatusNotFound)
		s.write(w, r, []byte(noDashboard))

		return
	}

	// path.Clean on a rooted path removes every "..", so the name can
	// never point outside the dashboard's files.
	name := strings.TrimPrefix(path.Clean("/"+r.URL.Path), "/")

	if name != "" && s.isUIFile(name) {
		cache := cacheNever
		if strings.HasPrefix(name, uiAssets) {
			cache = cacheForever
		}

		w.Header().Set("Cache-Control", cache)
		// name was cleaned above, and it is opened inside the dashboard's
		// own file system, which accepts no path with ".." in it.
		http.ServeFileFS(w, r, s.ui, name) // #nosec G703 -- see above

		return
	}

	// Something that looks like a file but is not there is missing, not a
	// page of the dashboard: answering a script request with HTML would
	// hide the real problem.
	isAsset := strings.HasPrefix(name+"/", uiAssets)
	isOtherFile := path.Ext(name) != "" && name != uiIndex

	if isAsset || isOtherFile {
		http.NotFound(w, r)

		return
	}

	w.Header().Set("Content-Security-Policy", s.uiContentPolicy())
	w.Header().Set("Cache-Control", cacheNever)
	http.ServeFileFS(w, r, s.ui, uiIndex)
}

// isUIFile reports whether name is a file of the dashboard's build.
func (s *Server) isUIFile(name string) bool {
	info, err := fs.Stat(s.ui, name)
	if err != nil {
		// A missing file is the normal case for the dashboard's own
		// addresses. Anything else is treated the same: not a file.
		if !errors.Is(err, fs.ErrNotExist) {
			s.logger.Warn("checking dashboard file", "error", err)
		}

		return false
	}

	return !info.IsDir() && name != uiIndex
}
