//go:build integration

package api

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"testing"

	"github.com/coder/websocket"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kychongdev/kaze/internal/api/openapi"
	"github.com/kychongdev/kaze/internal/hub"
)

// previewURLPattern is a link under the harness's preview domain.
var previewURLPattern = regexp.MustCompile(`^http://[a-z2-7]{16}\.preview\.test$`)

// fakeDocker is the Docker daemon of a server whose containers are web
// apps on this machine. The harness's own daemon runs in a container of
// its own, where an agent outside of it cannot reach a container's port.
type fakeDocker struct {
	mu         sync.Mutex
	containers map[string]*fakeContainer
	// asked collects the container names and IDs Docker was asked about.
	asked []string
}

type fakeContainer struct {
	id        string
	isRunning bool
}

func (d *fakeDocker) set(name string, change func(*fakeContainer)) {
	d.mu.Lock()
	defer d.mu.Unlock()

	if d.containers[name] == nil {
		d.containers[name] = &fakeContainer{}
	}

	change(d.containers[name])
}

func (d *fakeDocker) askedFor() []string {
	d.mu.Lock()
	defer d.mu.Unlock()

	return append([]string{}, d.asked...)
}

func (d *fakeDocker) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Api-Version", "1.50")
	w.Header().Set("Ostype", "linux")

	if strings.HasSuffix(r.URL.Path, "/_ping") {
		_, _ = io.WriteString(w, "OK")

		return
	}

	w.Header().Set("Content-Type", "application/json")

	parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	isInspect := len(parts) >= 3 && parts[len(parts)-3] == "containers" && parts[len(parts)-1] == "json"

	if isInspect {
		ref := parts[len(parts)-2]

		d.mu.Lock()
		d.asked = append(d.asked, ref)

		for name, found := range d.containers {
			if ref != name && ref != found.id {
				continue
			}

			body := fmt.Sprintf(
				`{"Id":%q,"Name":%q,"State":{"Running":%t},"Config":{"Env":["SECRET=x"]},`+
					`"HostConfig":{"NetworkMode":"bridge"},`+
					`"NetworkSettings":{"Networks":{"bridge":{"IPAddress":"127.0.0.1"}}}}`,
				found.id, "/"+name, found.isRunning,
			)
			d.mu.Unlock()

			_, _ = io.WriteString(w, body)

			return
		}

		d.mu.Unlock()
	}

	w.WriteHeader(http.StatusNotFound)
	_, _ = io.WriteString(w, `{"message":"No such container"}`)
}

// previewWorld is a second server of a harness, "apps", with a fake Docker
// and one container, "web", whose port is a web app in this test.
type previewWorld struct {
	h        *harness
	docker   *fakeDocker
	serverID uuid.UUID
	// port is where the app listens: the port a preview is opened for.
	port int
	// stopAgent disconnects the server.
	stopAgent func()
	// dropConnections closes every connection to the app, as stopping or
	// removing its container does.
	dropConnections func()
}

// newPreviewWorld starts the app and the server it "runs" on.
func newPreviewWorld(h *harness, app http.Handler) *previewWorld {
	h.t.Helper()

	appServer := httptest.NewServer(app)
	h.t.Cleanup(appServer.Close)

	docker := &fakeDocker{containers: map[string]*fakeContainer{}}
	docker.set("web", func(c *fakeContainer) { c.id = "1111aaaa"; c.isRunning = true })

	dockerServer := httptest.NewServer(docker)
	h.t.Cleanup(dockerServer.Close)

	cfg := h.enrollServer("apps")
	cfg.DockerHost = "tcp://" + dockerServer.Listener.Addr().String()

	stop := h.startAgent(cfg)
	h.t.Cleanup(stop)
	h.awaitStatus(cfg.ServerID, hub.StatusOnline)

	return &previewWorld{
		h:         h,
		docker:    docker,
		serverID:  cfg.ServerID,
		port:      portOf(h.t, appServer.Listener),
		stopAgent: stop,

		dropConnections: appServer.CloseClientConnections,
	}
}

func (w *previewWorld) route() string {
	return "/servers/" + w.serverID.String() + "/previews"
}

// open opens a preview for the app as the given user.
func (w *previewWorld) open(browser *client) openapi.Preview {
	w.h.t.Helper()

	var opened openapi.Preview

	browser.post(w.route(), map[string]any{"container": "web", "port": w.port}).expect(http.StatusCreated).decode(&opened)
	require.Regexp(w.h.t, previewURLPattern, opened.Url)

	return opened
}

// visited is the whole answer to a visit.
type visited struct {
	status int
	header http.Header
	body   string
}

// visit sends a request to a preview link the way a stranger's browser
// would: no cookies, no login, only the link. Nothing is looked up in DNS:
// the request goes to the harness with the link's hostname as its Host.
func (h *harness) visit(method, link string, body io.Reader) visited {
	h.t.Helper()

	reply := h.visitLive(method, link, body)

	defer func() { require.NoError(h.t, reply.Body.Close()) }()

	content, err := io.ReadAll(reply.Body)
	require.NoError(h.t, err)

	return visited{status: reply.StatusCode, header: reply.Header, body: string(content)}
}

// visitLive is visit for an answer that is read piece by piece. The caller
// closes its body.
func (h *harness) visitLive(method, link string, body io.Reader) *http.Response {
	h.t.Helper()

	parsed, err := url.Parse(link)
	require.NoError(h.t, err)

	request, err := http.NewRequestWithContext(h.t.Context(), method, h.baseURL+parsed.RequestURI(), body)
	require.NoError(h.t, err)

	request.Host = parsed.Host

	reply, err := (&http.Client{
		// A redirect of the app is the visitor's to follow, not the test's.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}).Do(request)
	require.NoError(h.t, err)

	return reply
}

// portOf returns the port a test server listens on.
func portOf(t *testing.T, listener net.Listener) int {
	t.Helper()

	address, err := netip.ParseAddrPort(listener.Addr().String())
	require.NoError(t, err)

	return int(address.Port())
}

// echoApp answers with what it was asked, so a test can see what reached
// the container.
func echoApp() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)

		w.Header().Set("X-App", "yes")
		w.Header().Set("Set-Cookie", "app=1")
		// #nosec G705 -- a test app that repeats its request on purpose
		_, _ = fmt.Fprintf(w, "method=%s\npath=%s\nhost=%s\nproto=%s\nforwarded-host=%s\ncookie=%s\nbody=%s\n",
			r.Method, r.URL.RequestURI(), r.Host,
			r.Header.Get("X-Forwarded-Proto"), r.Header.Get("X-Forwarded-Host"), r.Header.Get("Cookie"), body)
	})
}

func TestPreview_OpensAnAppToAnyoneWithTheLink(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	_, admin := h.superadmin()
	world := newPreviewWorld(h, echoApp())

	opened := world.open(admin)
	assert.Equal(t, "web", opened.ContainerName)
	assert.Equal(t, "1111aaaa", opened.ContainerId)
	assert.Equal(t, "apps", opened.ServerName)
	assert.Equal(t, world.port, opened.Port)

	host := strings.TrimPrefix(opened.Url, "http://")

	// A stranger with the link, and nothing else, sees the app.
	reply := h.visit(http.MethodPost, opened.Url+"/orders/7?x=1&y=two", strings.NewReader("hello app"))
	body := reply.body

	require.Equal(t, http.StatusOK, reply.status, body)
	assert.Equal(t, "yes", reply.header.Get("X-App"), "the app's own headers come through")
	assert.Equal(t, "app=1", reply.header.Get("Set-Cookie"))
	assert.Empty(t, reply.header.Get("Content-Security-Policy"), "the app decides its own policy")
	assert.Contains(t, body, "method=POST\n")
	assert.Contains(t, body, "path=/orders/7?x=1&y=two\n")
	assert.Contains(t, body, "host="+host+"\n", "the app sees the hostname the visitor used")
	assert.Contains(t, body, "proto=http\n")
	assert.Contains(t, body, "forwarded-host="+host+"\n")
	assert.Contains(t, body, "body=hello app\n")

	// The preview is listed, with its link.
	var list openapi.PreviewList

	admin.get("/previews").expect(http.StatusOK).decode(&list)
	assert.True(t, list.IsEnabled)
	require.Len(t, list.Previews, 1)
	assert.Equal(t, opened, list.Previews[0])

	// Opening the same port again keeps the link that was handed out.
	again := world.open(admin)
	assert.Equal(t, opened.Id, again.Id)
	assert.Equal(t, opened.Url, again.Url)

	created := h.awaitAudit(admin, "preview.create", openapi.Ok)
	assert.Equal(t, "container:web", created.Target)
	assert.NotContains(t, fmt.Sprint(created.Detail), host, "the link is a secret and not written to the log")

	// Closing it ends the link at once.
	admin.delete("/previews/" + opened.Id.String()).expect(http.StatusNoContent)

	reply = h.visit(http.MethodGet, opened.Url, nil)
	assert.Equal(t, http.StatusNotFound, reply.status)
	assert.Contains(t, reply.body, "There is no preview at this address")

	admin.get("/previews").expect(http.StatusOK).decode(&list)
	assert.Empty(t, list.Previews)

	closed := h.awaitAudit(admin, "preview.remove", openapi.Ok)
	assert.Equal(t, "preview:"+opened.Id.String(), closed.Target)
	assert.Equal(t, "web", closed.Detail["container"])

	admin.delete("/previews/" + opened.Id.String()).problem(http.StatusNotFound)
}

func TestPreview_CarriesWebSocketsAndStreams(t *testing.T) {
	t.Parallel()

	release := make(chan struct{})

	app := http.NewServeMux()
	app.HandleFunc("/socket", func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
		if err != nil {
			return
		}

		defer func() { _ = conn.CloseNow() }()

		for {
			kind, data, err := conn.Read(r.Context())
			if err != nil {
				return
			}

			if err := conn.Write(r.Context(), kind, append([]byte("echo: "), data...)); err != nil {
				return
			}
		}
	})
	app.HandleFunc("/events", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "first\n")
		_ = http.NewResponseController(w).Flush()

		<-release

		_, _ = io.WriteString(w, "second\n")
	})

	h := newHarness(t)
	_, admin := h.superadmin()
	world := newPreviewWorld(h, app)
	opened := world.open(admin)
	host := strings.TrimPrefix(opened.Url, "http://")

	// A WebSocket, as a live-reloading dev server uses.
	//nolint:bodyclose // the library owns the body: it is the connection on success and closed on failure
	conn, _, err := websocket.Dial(t.Context(), "ws"+strings.TrimPrefix(h.baseURL, "http")+"/socket", &websocket.DialOptions{Host: host})
	require.NoError(t, err)

	defer func() { _ = conn.CloseNow() }()

	ctx, cancel := context.WithTimeout(t.Context(), waitFor)
	defer cancel()

	for _, word := range []string{"one", "two"} {
		require.NoError(t, conn.Write(ctx, websocket.MessageText, []byte(word)))

		_, data, err := conn.Read(ctx)
		require.NoError(t, err)
		assert.Equal(t, "echo: "+word, string(data))
	}

	require.NoError(t, conn.Close(websocket.StatusNormalClosure, ""))

	// A stream: the first part arrives while the app still holds the
	// answer open, so nothing in between waits for the whole of it.
	reply := h.visitLive(http.MethodGet, opened.Url+"/events", nil)

	defer func() { _ = reply.Body.Close() }()

	require.Equal(t, http.StatusOK, reply.StatusCode)

	lines := bufio.NewReader(reply.Body)

	first, err := lines.ReadString('\n')
	require.NoError(t, err)
	assert.Equal(t, "first\n", first)

	close(release)

	second, err := lines.ReadString('\n')
	require.NoError(t, err)
	assert.Equal(t, "second\n", second)
}

func TestPreview_SaysWhyThereIsNothingToShow(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	_, admin := h.superadmin()
	world := newPreviewWorld(h, echoApp())
	opened := world.open(admin)

	// expectPage reads a page of Kaze's own and checks it is one.
	expectPage := func(link string, status int, message string) {
		t.Helper()

		reply := h.visit(http.MethodGet, link, nil)

		assert.Equal(t, status, reply.status, reply.body)
		assert.Contains(t, reply.body, message)
		assert.Contains(t, reply.body, "This page is from Kaze")
		assert.Contains(t, reply.header.Get("Content-Security-Policy"), "default-src 'none'")
		assert.Equal(t, "no-store", reply.header.Get("Cache-Control"))
	}

	// Hostnames under the preview domain that are no preview.
	expectPage("http://abcdefghijklmnop.preview.test", http.StatusNotFound, "There is no preview at this address")
	expectPage("http://preview.test", http.StatusNotFound, "There is no preview at this address")
	expectPage("http://short.preview.test", http.StatusNotFound, "There is no preview at this address")
	expectPage("http://a.b.preview.test", http.StatusNotFound, "There is no preview at this address")

	// A stopped container: the preview stays, the page says what is wrong.
	world.docker.set("web", func(c *fakeContainer) { c.isRunning = false })
	expectPage(opened.Url, http.StatusBadGateway, "The container is not running.")

	// The container is edited and recreated: a new ID, the same name. The
	// link keeps working, because the preview follows the name.
	world.docker.set("web", func(c *fakeContainer) { c.id = "2222bbbb"; c.isRunning = true })

	reply := h.visit(http.MethodGet, opened.Url+"/again", nil)
	assert.Equal(t, http.StatusOK, reply.status)
	assert.Contains(t, reply.body, "path=/again\n")
	assert.NotContains(t, world.docker.askedFor(), "2222bbbb")

	// Nothing listens on the port of a second preview.
	var silent openapi.Preview

	admin.post(world.route(), map[string]any{"container": "web", "port": 1}).expect(http.StatusCreated).decode(&silent)
	expectPage(silent.Url, http.StatusBadGateway, "Nothing answers on that port of the container.")

	// The container is removed.
	world.docker.mu.Lock()
	delete(world.docker.containers, "web")
	world.docker.mu.Unlock()
	world.dropConnections()

	expectPage(opened.Url, http.StatusBadGateway, "There is no such container on this server.")

	// The server goes away. Its previews stay listed.
	world.stopAgent()
	h.awaitStatus(world.serverID, hub.StatusOffline)
	expectPage(opened.Url, http.StatusBadGateway, "not connected right now")

	var list openapi.PreviewList

	admin.get("/previews").expect(http.StatusOK).decode(&list)
	assert.Len(t, list.Previews, 2)
}

func TestPreview_WhatCanBeOpened(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	_, admin := h.superadmin()
	world := newPreviewWorld(h, echoApp())

	admin.post(world.route(), map[string]any{"container": "ghost", "port": 80}).problem(http.StatusNotFound)
	admin.post(world.route(), map[string]any{"container": "web", "port": 0}).problem(http.StatusBadRequest)
	admin.post(world.route(), map[string]any{"container": "web", "port": 70000}).problem(http.StatusBadRequest)
	admin.post(world.route(), map[string]any{"container": "10.0.0.1:22", "port": 22}).problem(http.StatusBadRequest)
	admin.post(world.route(), map[string]any{"port": 80}).problem(http.StatusBadRequest)

	// A container named by its ID gets a preview that follows its name.
	var byID openapi.Preview

	admin.post(world.route(), map[string]any{"container": "1111aaaa", "port": world.port}).expect(http.StatusCreated).decode(&byID)
	assert.Equal(t, "web", byID.ContainerName)

	// A server without an agent connected.
	offline := h.enrollServer("dark")
	admin.post("/servers/"+offline.ServerID.String()+"/previews", map[string]any{"container": "web", "port": 80}).
		problem(http.StatusServiceUnavailable)

	failed := h.auditEntries(admin, "preview.create")
	require.NotEmpty(t, failed)
}

func TestPreview_WhoMayDoWhat(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	_, admin := h.superadmin()
	world := newPreviewWorld(h, echoApp())
	opened := world.open(admin)

	// Somebody who may only look.
	_, viewer := h.member(admin, "viewer@example.com", "preview.view")

	var list openapi.PreviewList

	viewer.get("/previews").expect(http.StatusOK).decode(&list)
	require.Len(t, list.Previews, 1)

	viewer.post(world.route(), map[string]any{"container": "web", "port": 81}).problem(http.StatusForbidden)
	viewer.delete("/previews/" + opened.Id.String()).problem(http.StatusForbidden)

	// Somebody with every preview permission, but in another group: the
	// preview does not exist for them.
	var other openapi.Group

	admin.post("/groups", map[string]any{"name": "Elsewhere"}).expect(http.StatusCreated).decode(&other)

	outsider := h.createUser(admin, "outsider@example.com", false)
	h.setAccess(admin, outsider, []grant{
		{groupID: other.Id, permission: "preview.view"},
		{groupID: other.Id, permission: "preview.create"},
		{groupID: other.Id, permission: "preview.remove"},
	})

	elsewhere := h.login(outsider)

	elsewhere.get("/previews").expect(http.StatusOK).decode(&list)
	assert.Empty(t, list.Previews)
	assert.Equal(t, "No such preview.", elsewhere.delete("/previews/"+opened.Id.String()).problem(http.StatusNotFound))
	// The server itself is hidden from them.
	elsewhere.post(world.route(), map[string]any{"container": "web", "port": 81}).problem(http.StatusNotFound)

	// Nobody at all.
	h.newClient().get("/previews").problem(http.StatusUnauthorized)
	h.newClient().delete("/previews/" + opened.Id.String()).problem(http.StatusUnauthorized)

	// After all that the preview is still open.
	assert.Equal(t, http.StatusOK, h.visit(http.MethodGet, opened.Url, nil).status)

	// Somebody who may close previews here.
	_, closer := h.member(admin, "closer@example.com", "preview.remove")
	closer.delete("/previews/" + opened.Id.String()).expect(http.StatusNoContent)
}

func TestPreview_HostnamesAndKazeStayApart(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	_, admin := h.superadmin()
	world := newPreviewWorld(h, echoApp())
	opened := world.open(admin)
	host := strings.TrimPrefix(opened.Url, "http://")

	// security: a request for a preview hostname never reaches the API,
	// whatever its path and whatever cookies it carries.
	for _, path := range []string{"/api/v1/auth/me", "/api/v1/users", "/healthz", "/login"} {
		reply := h.visit(http.MethodGet, opened.Url+path, nil)

		assert.Contains(t, reply.body, "path="+path+"\n", "the app answered, not Kaze")
		assert.NotContains(t, reply.body, "admin@example.com")
	}

	// And a request for Kaze's own hostname never reaches an app.
	var me openapi.Me

	admin.get("/auth/me").expect(http.StatusOK).decode(&me)
	assert.True(t, me.User.IsSuperadmin)

	// The web server in front asks whether a hostname deserves a
	// certificate. It needs no login, and only open previews do.
	nobody := h.newClient()

	nobody.get("/previews/tls-check?domain=" + host).expect(http.StatusOK)
	nobody.get("/previews/tls-check?domain=" + strings.ToUpper(host)).expect(http.StatusOK)
	nobody.get("/previews/tls-check?domain=abcdefghijklmnop.preview.test").problem(http.StatusNotFound)
	nobody.get("/previews/tls-check?domain=preview.test").problem(http.StatusNotFound)
	nobody.get("/previews/tls-check?domain=example.com").problem(http.StatusNotFound)
	nobody.get("/previews/tls-check").problem(http.StatusBadRequest)

	admin.delete("/previews/" + opened.Id.String()).expect(http.StatusNoContent)
	nobody.get("/previews/tls-check?domain=" + host).problem(http.StatusNotFound)

	// Removing a server closes its previews.
	again := world.open(admin)
	admin.delete("/servers/" + world.serverID.String()).expect(http.StatusNoContent)

	reply := h.visit(http.MethodGet, again.Url, nil)
	assert.Equal(t, http.StatusNotFound, reply.status)
}
