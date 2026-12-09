//go:build integration

package api

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kychongdev/kaze/internal/api/openapi"
	"github.com/kychongdev/kaze/internal/docker"
)

// How long a test waits for Docker, or for a stream, to get something done.
const (
	waitFor   = 30 * time.Second
	waitCheck = 100 * time.Millisecond
)

// idleCommand runs until it is stopped, and stops at once when asked. A
// bare `sleep` ignores the stop signal and costs ten seconds.
var idleCommand = []string{"sh", "-c", `trap "exit 0" TERM; while :; do sleep 0.1; done`}

// uniqueName returns a name no other test uses. The tests of this package
// share one Docker daemon.
func uniqueName(prefix string) string {
	return "kaze-api-" + prefix + "-" + strings.ToLower(rand.Text()[:10])
}

// dockerRoute returns a route under the harness's own server.
func (h *harness) dockerRoute(suffix string) string {
	return "/servers/" + h.server.ID.String() + "/docker" + suffix
}

// grant is one permission in one group.
type grant struct {
	groupID    uuid.UUID
	permission string
}

// local returns grants for the harness's own group.
func (h *harness) local(permissions ...string) []grant {
	grants := make([]grant, 0, len(permissions))
	for _, permission := range permissions {
		grants = append(grants, grant{groupID: h.group.ID, permission: permission})
	}

	return grants
}

// setAccess replaces everything a user is allowed to do.
func (h *harness) setAccess(admin *client, who account, grants []grant) {
	h.t.Helper()

	permissions := make([]any, 0, len(grants))
	for _, item := range grants {
		permissions = append(permissions, map[string]any{"permission": item.permission, "group_id": item.groupID})
	}

	admin.put("/users/"+who.id.String()+"/access", map[string]any{
		"roles":       []any{},
		"permissions": permissions,
	}).expect(http.StatusOK)
}

// member creates a user with the given permissions in the harness's group
// and logs them in.
func (h *harness) member(admin *client, email string, permissions ...string) (account, *client) {
	h.t.Helper()

	who := h.createUser(admin, email, false)
	h.setAccess(admin, who, h.local(permissions...))

	return who, h.login(who)
}

// removeContainerLater deletes a container when the test ends, if it still
// exists.
func (h *harness) removeContainerLater(name string) {
	h.t.Helper()

	h.removeLater(func(ctx context.Context) error {
		return h.docker.RemoveContainer(ctx, h.server.ID, name, docker.RemoveParams{Force: true, WithVolumes: true})
	})
}

// removeLater runs a Docker clean-up when the test ends. The test's own
// context is already cancelled by then, so the clean-up cannot go through
// the API client. Something that is already gone is not a failure.
func (h *harness) removeLater(remove func(ctx context.Context) error) {
	h.t.Helper()

	h.t.Cleanup(func() {
		err := remove(context.WithoutCancel(h.t.Context()))
		if dockerErr, isDockerErr := errors.AsType[*docker.Error](err); isDockerErr && dockerErr.Kind == docker.KindNotFound {
			return
		}

		assert.NoError(h.t, err)
	})
}

// removeVolumeLater deletes a volume when the test ends.
func (h *harness) removeVolumeLater(name string) {
	h.t.Helper()

	h.removeLater(func(ctx context.Context) error {
		return h.docker.RemoveVolume(ctx, h.server.ID, name, true)
	})
}

// removeNetworkLater deletes a network when the test ends.
func (h *harness) removeNetworkLater(name string) {
	h.t.Helper()

	h.removeLater(func(ctx context.Context) error {
		return h.docker.RemoveNetwork(ctx, h.server.ID, name)
	})
}

// runContainer creates and starts a container through the API and returns
// its name. extra adds to or replaces fields of the request.
func (h *harness) runContainer(browser *client, extra map[string]any) string {
	h.t.Helper()

	name := uniqueName("c")
	body := map[string]any{"name": name, "image": testImage, "command": idleCommand}

	maps.Copy(body, extra)

	h.removeContainerLater(name)
	browser.post(h.dockerRoute("/containers"), body).expect(http.StatusCreated)

	return name
}

// auditEntries returns the audit entries of one action, newest first.
func (h *harness) auditEntries(admin *client, action string) []openapi.AuditEntry {
	h.t.Helper()

	var entries []openapi.AuditEntry

	admin.get("/audit?action=" + action).expect(http.StatusOK).decode(&entries)

	return entries
}

// awaitAudit waits for an entry of the action with the wanted result. The
// entry of a stream is written when the stream ends on the server, which
// can be a moment after the client saw its last message.
func (h *harness) awaitAudit(admin *client, action string, result openapi.AuditEntryResult) openapi.AuditEntry {
	h.t.Helper()

	var found openapi.AuditEntry

	require.Eventually(h.t, func() bool {
		for _, entry := range h.auditEntries(admin, action) {
			if entry.Result == result {
				found = entry

				return true
			}
		}

		return false
	}, waitFor, waitCheck, "no %s audit entry with result %s", action, result)

	return found
}

// sseEvent is one server-sent event.
type sseEvent struct {
	name string
	data string
}

// decode reads the event's JSON payload.
func (e sseEvent) decode(t *testing.T, target any) {
	t.Helper()
	require.NoError(t, json.Unmarshal([]byte(e.data), target), "event %s: %s", e.name, e.data)
}

// eventStream is an open server-sent events response.
type eventStream struct {
	t      *testing.T
	events chan sseEvent
	// pings counts the comment lines that keep the stream open.
	pings  chan struct{}
	cancel context.CancelFunc
}

// open sends a request that may answer with an event stream. When the
// answer is anything else, such as a problem, it is returned instead.
func (c *client) open(method, route string, body any) (*eventStream, *response) {
	c.t.Helper()

	var payload io.Reader = http.NoBody

	if body != nil {
		encoded, err := json.Marshal(body)
		require.NoError(c.t, err)

		payload = bytes.NewReader(encoded)
	}

	ctx, cancel := context.WithCancel(c.t.Context())
	c.t.Cleanup(cancel)

	request, err := http.NewRequestWithContext(ctx, method, c.baseURL+BasePath+route, payload)
	require.NoError(c.t, err)

	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}

	// A stream has no fixed length, so this client has no overall timeout.
	streaming := &http.Client{Jar: c.http.Jar}

	reply, err := streaming.Do(request)
	require.NoError(c.t, err)

	isStream := reply.StatusCode == http.StatusOK &&
		strings.HasPrefix(reply.Header.Get("Content-Type"), "text/event-stream")
	if !isStream {
		content, err := io.ReadAll(reply.Body)
		require.NoError(c.t, err)
		require.NoError(c.t, reply.Body.Close())

		cancel()

		return nil, &response{
			t:      c.t,
			what:   method + " " + route,
			status: reply.StatusCode,
			header: reply.Header,
			body:   content,
		}
	}

	stream := &eventStream{
		t:      c.t,
		events: make(chan sseEvent, 4096),
		pings:  make(chan struct{}, 4096),
		cancel: cancel,
	}

	go stream.read(reply.Body)

	return stream, nil
}

// stream opens an event stream and fails the test when the answer is
// anything else.
func (c *client) stream(method, route string, body any) *eventStream {
	c.t.Helper()

	stream, other := c.open(method, route, body)
	if other != nil {
		require.FailNow(c.t, "expected an event stream", "%s answered %d: %s", other.what, other.status, other.body)
	}

	return stream
}

// read parses the stream until it ends, then closes the events channel.
func (s *eventStream) read(body io.ReadCloser) {
	defer close(s.events)
	defer func() {
		// The stream is over or abandoned; a close error says nothing new.
		_ = body.Close()
	}()

	scanner := bufio.NewScanner(body)
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)

	var current sseEvent

	for scanner.Scan() {
		line := scanner.Text()

		switch {
		case line == "":
			if current.name != "" {
				s.events <- current
			}

			current = sseEvent{}
		case strings.HasPrefix(line, ":"):
			select {
			case s.pings <- struct{}{}:
			default:
			}
		case strings.HasPrefix(line, "event: "):
			current.name = strings.TrimPrefix(line, "event: ")
		case strings.HasPrefix(line, "data: "):
			current.data = strings.TrimPrefix(line, "data: ")
		}
	}
}

// next returns the next event. isOpen is false when the stream has ended.
func (s *eventStream) next() (event sseEvent, isOpen bool) {
	s.t.Helper()

	select {
	case event, isOpen = <-s.events:
		return event, isOpen
	case <-time.After(waitFor):
		require.FailNow(s.t, "no event arrived in time")

		return sseEvent{}, false
	}
}

// until collects events up to and including the first one with this name.
func (s *eventStream) until(name string) []sseEvent {
	s.t.Helper()

	var seen []sseEvent

	for {
		event, isOpen := s.next()
		if !isOpen {
			require.FailNow(s.t, "the stream ended early", "wanted a %q event, saw %+v", name, seen)
		}

		seen = append(seen, event)

		if event.name == name {
			return seen
		}
	}
}

// requireEnd checks that the server closes the stream without sending more.
func (s *eventStream) requireEnd() {
	s.t.Helper()

	event, isOpen := s.next()
	require.False(s.t, isOpen, "unexpected event after the end: %+v", event)
}

// close leaves the stream, the way a browser tab being closed does.
func (s *eventStream) close() {
	s.cancel()
}

// dialExec opens the exec WebSocket of a container. It returns the HTTP
// status of the answer as well, which says why a refused request failed.
func (c *client) dialExec(route string, header http.Header) (conn *websocket.Conn, status int, err error) {
	c.t.Helper()

	target := "ws" + strings.TrimPrefix(c.baseURL, "http") + BasePath + route

	//nolint:bodyclose // the library owns the body: it is the connection on success and closed on failure
	conn, reply, err := websocket.Dial(c.t.Context(), target, &websocket.DialOptions{
		HTTPClient: &http.Client{Jar: c.http.Jar},
		HTTPHeader: header,
	})
	if reply != nil {
		status = reply.StatusCode
	}

	if err != nil {
		return nil, status, err
	}

	c.t.Cleanup(func() {
		// Tests close the connection themselves; this frees it if they failed first.
		_ = conn.CloseNow()
	})

	return conn, status, nil
}

// shellClient is the client side of a terminal: a container shell or a
// host terminal.
type shellClient struct {
	t    *testing.T
	conn *websocket.Conn
	// output is everything the command printed so far.
	output strings.Builder
	// warnings are the idle warnings readExit passed over.
	warnings []execMessage
	// opened is the first message of the server, once it was read.
	opened *execMessage
	// replayedAt is how much output had come when the server said that
	// the kept output was through; nil until it did.
	replayedAt *int
}

// note keeps a text message that comes before the end: the opened message
// and idle warnings. It returns false for any other.
func (term *shellClient) note(message execMessage) bool {
	switch message.Type {
	case execMessageOpened:
		term.opened = &message
	case execMessageIdleWarning:
		term.warnings = append(term.warnings, message)
	case execMessageReplayed:
		term.replayedAt = new(term.output.Len())
	default:
		return false
	}

	return true
}

// id reads until the opened message and returns the shell's ID.
func (term *shellClient) id() uuid.UUID {
	term.t.Helper()

	ctx, cancel := context.WithTimeout(term.t.Context(), waitFor)
	defer cancel()

	for term.opened == nil {
		kind, data, err := term.conn.Read(ctx)
		require.NoError(term.t, err, "waiting for the opened message")

		if kind == websocket.MessageBinary {
			term.output.Write(data)

			continue
		}

		var message execMessage

		require.NoError(term.t, json.Unmarshal(data, &message))
		require.True(term.t, term.note(message), "unexpected text message: %s", data)
	}

	id, err := uuid.Parse(term.opened.ID)
	require.NoError(term.t, err)

	return id
}

// readUntil reads terminal output until it contains text.
func (term *shellClient) readUntil(text string) {
	term.t.Helper()

	ctx, cancel := context.WithTimeout(term.t.Context(), waitFor)
	defer cancel()

	for !strings.Contains(term.output.String(), text) {
		kind, data, err := term.conn.Read(ctx)
		require.NoError(term.t, err, "waiting for %q, got so far: %q", text, term.output.String())

		if kind == websocket.MessageText {
			var message execMessage

			require.NoError(term.t, json.Unmarshal(data, &message))
			require.True(term.t, term.note(message), "unexpected text message: %s", data)

			continue
		}

		term.output.Write(data)
	}
}

// readExit reads until the server reports how the command ended.
func (term *shellClient) readExit() execMessage {
	term.t.Helper()

	ctx, cancel := context.WithTimeout(term.t.Context(), waitFor)
	defer cancel()

	for {
		kind, data, err := term.conn.Read(ctx)
		require.NoError(term.t, err, "waiting for the exit message, got so far: %q", term.output.String())

		if kind == websocket.MessageBinary {
			term.output.Write(data)

			continue
		}

		var message execMessage

		require.NoError(term.t, json.Unmarshal(data, &message))

		// The opened message comes first, and a warning before an idle
		// terminal closes; the end is next.
		if term.note(message) {
			continue
		}

		return message
	}
}

func (term *shellClient) send(text string) {
	term.t.Helper()
	require.NoError(term.t, term.conn.Write(term.t.Context(), websocket.MessageBinary, []byte(text)))
}

func (term *shellClient) control(message string) {
	term.t.Helper()
	require.NoError(term.t, term.conn.Write(term.t.Context(), websocket.MessageText, []byte(message)))
}

// readClose reads until the server closes the connection and returns the
// status it closed with. Output the shell wrote before that is skipped.
func (term *shellClient) readClose() websocket.StatusCode {
	term.t.Helper()

	ctx, cancel := context.WithTimeout(term.t.Context(), waitFor)
	defer cancel()

	for {
		if _, _, err := term.conn.Read(ctx); err != nil {
			return websocket.CloseStatus(err)
		}
	}
}
