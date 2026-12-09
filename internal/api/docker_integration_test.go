//go:build integration

package api

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kychongdev/kaze/internal/api/openapi"
	"github.com/kychongdev/kaze/internal/fleet"
	"github.com/kychongdev/kaze/internal/hub"
)

func TestDocker_Servers(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	_, admin := h.superadmin()
	localRoute := "/servers/" + h.server.ID.String()

	var servers []openapi.Server

	admin.get("/servers").expect(http.StatusOK).decode(&servers)
	require.Len(t, servers, 1)
	assert.Equal(t, h.server.ID, servers[0].Id)
	assert.Equal(t, "local", servers[0].Name)
	assert.Equal(t, h.group.ID, servers[0].GroupId)
	assert.Equal(t, openapi.ServerStatusOnline, servers[0].Status)
	assert.Equal(t, "test", servers[0].AgentVersion)
	assert.NotNil(t, servers[0].LastSeenAt)

	var server openapi.Server

	admin.patch(localRoute, map[string]any{"name": "  box-1 "}).expect(http.StatusOK).decode(&server)
	assert.Equal(t, "box-1", server.Name)
	admin.get(localRoute).expect(http.StatusOK).decode(&server)
	assert.Equal(t, "box-1", server.Name)

	admin.patch(localRoute, map[string]any{"name": ""}).problem(http.StatusBadRequest)
	assert.Equal(t, "No such server.", admin.get("/servers/"+uuid.NewString()).problem(http.StatusNotFound))
	assert.Equal(t, "No such server.", admin.get("/servers/not-an-id").problem(http.StatusNotFound))

	// A second group with a server no connector serves: it is offline.
	var staging openapi.Group

	admin.post("/groups", map[string]any{"name": "Staging"}).expect(http.StatusCreated).decode(&staging)

	remote, err := h.fleet.RegisterServer(t.Context(), fleet.RegisterParams{GroupID: staging.Id, Name: "remote"})
	require.NoError(t, err)

	remoteRoute := "/servers/" + remote.ID.String()

	admin.patch(localRoute, map[string]any{"name": "remote"}).problem(http.StatusConflict)
	assert.Equal(t, "The server is offline.", admin.get(remoteRoute+"/docker/info").problem(http.StatusServiceUnavailable))

	// Without any grant Bob learns nothing: every server answers the same.
	bob := h.createUser(admin, "bob@example.com", false)
	bobBrowser := h.login(bob)

	bobBrowser.get("/servers").problem(http.StatusForbidden)
	bobBrowser.get(localRoute).problem(http.StatusForbidden)
	bobBrowser.get("/servers/" + uuid.NewString()).problem(http.StatusForbidden)

	// With server.view on Staging he sees that group's server only. The
	// other one looks exactly like a server that does not exist.
	h.setAccess(admin, bob, []grant{{groupID: staging.Id, permission: "server.view"}})

	bobBrowser.get("/servers").expect(http.StatusOK).decode(&servers)
	require.Len(t, servers, 1)
	assert.Equal(t, remote.ID, servers[0].Id)

	bobBrowser.get(remoteRoute).expect(http.StatusOK)
	assert.Equal(t, "No such server.", bobBrowser.get(localRoute).problem(http.StatusNotFound))

	// A permission he holds nowhere is refused before any server is looked
	// up, so that answer cannot tell a real server from a made-up one.
	bobBrowser.get(h.dockerRoute("/containers")).problem(http.StatusForbidden)
	bobBrowser.get("/servers/" + uuid.NewString() + "/docker/containers").problem(http.StatusForbidden)

	bobBrowser.patch(remoteRoute, map[string]any{"name": "mine"}).problem(http.StatusForbidden)
	bobBrowser.delete(remoteRoute).problem(http.StatusForbidden)

	// A permission in the group, but not the one the endpoint needs: Bob
	// knows the server is there, so the answer is "not allowed".
	h.setAccess(admin, bob, []grant{
		{groupID: staging.Id, permission: "server.view"},
		{groupID: h.group.ID, permission: "container.view"},
	})
	bobBrowser.get(localRoute).problem(http.StatusForbidden)
	bobBrowser.get(h.dockerRoute("/containers")).expect(http.StatusOK)
	bobBrowser.get(h.dockerRoute("/images")).problem(http.StatusForbidden)

	// A group cannot be deleted while it has servers.
	admin.delete("/groups/" + staging.Id.String()).problem(http.StatusConflict)
	admin.delete(remoteRoute).expect(http.StatusNoContent)
	admin.get(remoteRoute).problem(http.StatusNotFound)
	admin.delete("/groups/" + staging.Id.String()).expect(http.StatusNoContent)

	renamed := h.auditEntries(admin, "server.update")
	require.Len(t, renamed, 3)

	first := renamed[len(renamed)-1]
	assert.Equal(t, openapi.Ok, first.Result)
	assert.Equal(t, "server:"+h.server.ID.String(), first.Target)
	require.NotNil(t, first.ServerId)
	assert.Equal(t, h.server.ID, *first.ServerId)
	require.NotNil(t, first.GroupId)
	assert.Equal(t, h.group.ID, *first.GroupId)

	removed := h.auditEntries(admin, "server.remove")
	require.Len(t, removed, 2)
	assert.Equal(t, openapi.Ok, removed[0].Result)
	assert.Equal(t, "remote", removed[0].Detail["name"])
	assert.Equal(t, openapi.Denied, removed[1].Result)
	assert.Equal(t, bob.email, removed[1].UserEmail)
}

func TestDocker_System(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	_, admin := h.superadmin()

	var info struct {
		ServerVersion string
		// MemTotal is larger than a float64 can hold exactly on big
		// machines; here it only has to come through as a number.
		MemTotal json.Number
	}

	reply := admin.get(h.dockerRoute("/info")).expect(http.StatusOK)
	assert.Equal(t, "application/json", reply.header.Get("Content-Type"))
	reply.decode(&info)
	assert.NotEmpty(t, info.ServerVersion)
	assert.NotEmpty(t, info.MemTotal.String())

	var version struct {
		Version string
	}

	admin.get(h.dockerRoute("/version")).expect(http.StatusOK).decode(&version)
	assert.Equal(t, info.ServerVersion, version.Version)

	var usage []openapi.DiskUsage

	admin.get(h.dockerRoute("/df")).expect(http.StatusOK).decode(&usage)
	require.Len(t, usage, 4)
	assert.Equal(t, openapi.Images, usage[0].Kind)
	assert.Positive(t, usage[0].Size)

	// Docker events arrive as they happen. There is no way to know when
	// the subscription is live, so volumes are made until one shows up.
	events := admin.stream(http.MethodGet, h.dockerRoute("/events"), nil)
	prefix := uniqueName("ev")
	attempt := 0

	require.Eventually(t, func() bool {
		attempt++
		name := prefix + "-" + strings.Repeat("x", attempt)

		h.removeVolumeLater(name)
		admin.post(h.dockerRoute("/volumes"), map[string]any{"name": name}).expect(http.StatusCreated)

		for {
			select {
			case event := <-events.events:
				var decoded openapi.DockerEvent

				event.decode(t, &decoded)

				if event.name == "event" && decoded.Type == "volume" && strings.HasPrefix(decoded.Id, prefix) {
					assert.Equal(t, "create", decoded.Action)
					assert.WithinDuration(t, time.Now(), decoded.At, time.Minute)

					return true
				}
			default:
				return false
			}
		}
	}, waitFor, 250*time.Millisecond)

	events.close()
}

func TestDocker_Containers(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	_, admin := h.superadmin()
	_, viewer := h.member(admin, "viewer@example.com", "container.view", "container.logs")

	name := uniqueName("web")
	h.removeContainerLater(name)

	var created openapi.ContainerCreated

	admin.post(h.dockerRoute("/containers"), map[string]any{
		"name":           name,
		"image":          testImage,
		"command":        []string{"sh", "-c", `trap "exit 0" TERM; echo started; echo oops >&2; while :; do sleep 0.1; done`},
		"env":            []string{"API_TOKEN=very-secret-value"},
		"labels":         map[string]string{"team": "web"},
		"restart_policy": map[string]any{"name": "on-failure", "max_retries": 2},
	}).expect(http.StatusCreated).decode(&created)
	require.NotEmpty(t, created.Id)
	assert.Empty(t, created.Warnings)
	assert.JSONEq(t, "[]", jsonField(t, admin.get(h.dockerRoute("/containers?all=true")).body, name, "ports"))

	route := h.dockerRoute("/containers/" + name)

	var containers []openapi.Container

	admin.get(h.dockerRoute("/containers")).expect(http.StatusOK).decode(&containers)

	index := slices.IndexFunc(containers, func(item openapi.Container) bool { return item.Name == name })
	require.GreaterOrEqual(t, index, 0)
	assert.Equal(t, created.Id, containers[index].Id)
	assert.Equal(t, "running", containers[index].State)
	assert.Equal(t, testImage, containers[index].Image)
	assert.Equal(t, "web", containers[index].Labels["team"])

	// Environment values often hold passwords: only container.view_env
	// shows them.
	hidden := string(viewer.get(route).expect(http.StatusOK).body)
	assert.NotContains(t, hidden, "very-secret-value")
	assert.Contains(t, hidden, "API_TOKEN=********")

	shown := string(admin.get(route).expect(http.StatusOK).body)
	assert.Contains(t, shown, "API_TOKEN=very-secret-value")

	// What the viewer may not do is refused and written down.
	viewer.post(route+"/stop", nil).problem(http.StatusForbidden)
	viewer.delete(route).problem(http.StatusForbidden)
	viewer.get(route + "/exec").problem(http.StatusForbidden)

	var processes openapi.Processes

	viewer.get(route + "/top").expect(http.StatusOK).decode(&processes)
	assert.Contains(t, processes.Titles, "PID")
	assert.NotEmpty(t, processes.Rows)

	// The log is a stream of lines that says when it is complete.
	logs := viewer.stream(http.MethodGet, route+"/logs", nil)
	lines := logs.until("end")
	logs.requireEnd()

	var texts []string

	for _, event := range lines[:len(lines)-1] {
		var line openapi.LogLine

		require.Equal(t, "log", event.name)
		event.decode(t, &line)
		texts = append(texts, string(line.Stream)+":"+line.Text)
	}

	assert.ElementsMatch(t, []string{"stdout:started", "stderr:oops"}, texts)

	// A stream that cannot start answers like any other failed request.
	missing := h.dockerRoute("/containers/" + uniqueName("missing"))

	_, failed := viewer.open(http.MethodGet, missing+"/logs", nil)
	require.NotNil(t, failed)
	assert.Contains(t, failed.problem(http.StatusNotFound), "No such container")

	_, failed = viewer.open(http.MethodGet, missing+"/stats", nil)
	require.NotNil(t, failed)
	failed.problem(http.StatusNotFound)

	stats := viewer.stream(http.MethodGet, route+"/stats", nil)

	var sample openapi.ContainerStats

	first, isOpen := stats.next()
	require.True(t, isOpen)
	require.Equal(t, "stats", first.name)
	first.decode(t, &sample)
	assert.Positive(t, sample.MemoryLimit)
	assert.Positive(t, sample.Processes)
	stats.close()

	admin.post(route+"/pause", nil).expect(http.StatusNoContent)
	assert.Equal(t, "paused", h.containerState(admin, name))
	admin.post(route+"/unpause", nil).expect(http.StatusNoContent)
	admin.post(route+"/stop?timeout=5", nil).expect(http.StatusNoContent)
	assert.Equal(t, "exited", h.containerState(admin, name))
	admin.post(route+"/start", nil).expect(http.StatusNoContent)
	admin.post(route+"/restart?timeout=5", nil).expect(http.StatusNoContent)
	assert.Equal(t, "running", h.containerState(admin, name))
	admin.post(route+"/kill?signal=SIGKILL", nil).expect(http.StatusNoContent)
	require.Eventually(t, func() bool { return h.containerState(admin, name) == "exited" }, waitFor, waitCheck)

	renamed := uniqueName("renamed")
	h.removeContainerLater(renamed)
	admin.post(route+"/rename", map[string]any{"name": renamed}).expect(http.StatusNoContent)
	admin.get(route).problem(http.StatusNotFound)

	route = h.dockerRoute("/containers/" + renamed)

	admin.post(route+"/stop?timeout=5000", nil).problem(http.StatusBadRequest)
	admin.post(h.dockerRoute("/containers"), map[string]any{"name": renamed, "image": testImage}).
		problem(http.StatusConflict)
	admin.post(h.dockerRoute("/containers"), map[string]any{"image": testImage, "env": []string{"NOT_AN_ENTRY"}}).
		problem(http.StatusBadRequest)
	admin.get(h.dockerRoute("/containers/has%20space")).problem(http.StatusBadRequest)

	admin.delete(route + "?force=true&volumes=true").expect(http.StatusNoContent)
	admin.delete(route).problem(http.StatusNotFound)

	// Every change is in the audit log, with the container but never with
	// what its environment holds.
	createdEntry := h.auditEntries(admin, "container.create")
	require.NotEmpty(t, createdEntry)
	assert.Equal(t, "container:"+name, createdEntry[len(createdEntry)-1].Target)
	assert.Equal(t, testImage, createdEntry[len(createdEntry)-1].Detail["image"])
	require.NotNil(t, createdEntry[len(createdEntry)-1].ServerId)

	denied := h.auditEntries(admin, "container.stop")
	assert.Equal(t, openapi.Denied, denied[len(denied)-1].Result)

	for _, action := range []string{"container.start", "container.restart", "container.kill", "container.pause", "container.unpause", "container.rename", "container.remove"} {
		assert.NotEmpty(t, h.auditEntries(admin, action), action)
	}

	assert.NotContains(t, string(admin.get("/audit?limit=500").body), "very-secret-value")
}

func TestDocker_PublicPorts(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	_, admin := h.superadmin()
	dev, devBrowser := h.member(admin, "dev@example.com", "container.view", "container.create", "container.edit")

	publicPort := map[string]any{"container_port": 80, "protocol": "tcp", "host_ip": "0.0.0.0"}
	privatePort := map[string]any{"container_port": 80, "protocol": "tcp", "host_ip": "127.0.0.1"}

	// Creating containers does not include opening ports to the internet.
	refused := uniqueName("refused")
	h.removeContainerLater(refused)

	detail := devBrowser.post(h.dockerRoute("/containers"), map[string]any{
		"name": refused, "image": testImage, "command": idleCommand, "ports": []any{publicPort},
	}).problem(http.StatusForbidden)
	assert.Equal(t, "You are not allowed to open a port to the internet.", detail)
	devBrowser.get(h.dockerRoute("/containers/" + refused)).problem(http.StatusNotFound)

	// A port left without an address is bound to every address too.
	devBrowser.post(h.dockerRoute("/containers"), map[string]any{
		"name": refused, "image": testImage, "command": idleCommand,
		"ports": []any{map[string]any{"container_port": 80, "protocol": "tcp"}},
	}).problem(http.StatusForbidden)

	// A port on this machine only is fine, and gives no warning.
	private := h.runContainer(devBrowser, map[string]any{"ports": []any{privatePort}})

	// Editing a port open is refused the same way.
	devBrowser.post(h.dockerRoute("/containers/"+private+"/recreate"), map[string]any{"ports": []any{publicPort}}).
		problem(http.StatusForbidden)

	h.setAccess(admin, dev, h.local("container.view", "container.create", "container.edit", "container.publish_ports"))

	public := uniqueName("public")
	h.removeContainerLater(public)

	var created openapi.ContainerCreated

	devBrowser.post(h.dockerRoute("/containers"), map[string]any{
		"name": public, "image": testImage, "command": idleCommand, "ports": []any{publicPort},
	}).expect(http.StatusCreated).decode(&created)
	require.Len(t, created.Warnings, 1)
	assert.Contains(t, created.Warnings[0], "open to every machine")
	assert.Contains(t, created.Warnings[0], "0.0.0.0:any->80/tcp")

	// One list shows every published port, and says which are public.
	var offline openapi.Group

	admin.post("/groups", map[string]any{"name": "Elsewhere"}).expect(http.StatusCreated).decode(&offline)

	unreachable, err := h.fleet.RegisterServer(t.Context(), fleet.RegisterParams{GroupID: offline.Id, Name: "far-away"})
	require.NoError(t, err)

	var ports openapi.PublishedPorts

	admin.get("/ports").expect(http.StatusOK).decode(&ports)
	assert.Equal(t, []uuid.UUID{unreachable.ID}, ports.Unreachable, "a server that did not answer is named")

	find := func(containerName string) openapi.PublishedPort {
		index := slices.IndexFunc(ports.Ports, func(port openapi.PublishedPort) bool {
			return port.ContainerName == containerName && port.HostIp != "::"
		})
		require.GreaterOrEqual(t, index, 0, "no port of %s in %+v", containerName, ports.Ports)

		return ports.Ports[index]
	}

	open := find(public)
	assert.True(t, open.Public)
	assert.Equal(t, "0.0.0.0", open.HostIp)
	assert.Equal(t, 80, open.ContainerPort)
	assert.Positive(t, open.HostPort)
	assert.Equal(t, h.server.ID, open.ServerId)
	assert.Equal(t, "local", open.ServerName)

	closed := find(private)
	assert.False(t, closed.Public)
	assert.Equal(t, "127.0.0.1", closed.HostIp)

	// Dev sees the ports of the group, and nothing about the other server.
	devBrowser.get("/ports").expect(http.StatusOK).decode(&ports)
	assert.Empty(t, ports.Unreachable)
	find(public)

	_, outsider := h.member(admin, "outsider@example.com")
	outsider.get("/ports").problem(http.StatusForbidden)

	entries := h.auditEntries(admin, "container.create")
	last := entries[0]
	assert.Equal(t, openapi.Ok, last.Result)
	assert.Equal(t, []any{"0.0.0.0:any->80/tcp"}, last.Detail["public_ports"])

	first := entries[len(entries)-1]
	assert.Equal(t, openapi.Denied, first.Result)
	assert.Equal(t, []any{"0.0.0.0:any->80/tcp"}, first.Detail["public_ports"])
}

func TestDocker_Recreate(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	_, admin := h.superadmin()
	name := h.runContainer(admin, map[string]any{"env": []string{"MODE=old"}, "labels": map[string]string{"team": "web"}})
	route := h.dockerRoute("/containers/" + name)

	var before struct {
		ID string `json:"Id"`
	}

	admin.get(route).expect(http.StatusOK).decode(&before)

	var created openapi.ContainerCreated

	admin.post(route+"/recreate", map[string]any{
		"env":            []string{"MODE=new", "DB_PASSWORD=do-not-log-me"},
		"restart_policy": map[string]any{"name": "always"},
	}).expect(http.StatusOK).decode(&created)
	assert.NotEqual(t, before.ID, created.Id)
	assert.Empty(t, created.Warnings)

	var after struct {
		ID     string `json:"Id"`
		Config struct {
			Env    []string
			Labels map[string]string
		}
		HostConfig struct {
			RestartPolicy struct{ Name string }
		}
		State struct{ Running bool }
	}

	admin.get(route).expect(http.StatusOK).decode(&after)
	assert.Equal(t, created.Id, after.ID)
	assert.Contains(t, after.Config.Env, "MODE=new")
	assert.NotContains(t, after.Config.Env, "MODE=old")
	assert.Equal(t, "web", after.Config.Labels["team"], "what the edit does not name is kept")
	assert.Equal(t, "always", after.HostConfig.RestartPolicy.Name)
	assert.True(t, after.State.Running)

	// An edit that cannot work leaves the container as it was.
	admin.post(route+"/recreate", map[string]any{"env": []string{"NOT_AN_ENTRY"}}).problem(http.StatusBadRequest)
	admin.post(route+"/recreate", map[string]any{"image": "localhost:1/kaze/missing:1"}).expect(http.StatusBadGateway)
	admin.get(route).expect(http.StatusOK).decode(&after)
	assert.Equal(t, created.Id, after.ID)
	assert.True(t, after.State.Running)

	admin.post(h.dockerRoute("/containers/"+uniqueName("missing")+"/recreate"), map[string]any{}).
		problem(http.StatusNotFound)

	entries := h.auditEntries(admin, "container.recreate")
	require.Len(t, entries, 4)

	first := entries[len(entries)-1]
	assert.Equal(t, openapi.Ok, first.Result)
	assert.Equal(t, "container:"+name, first.Target)
	assert.Equal(t, []any{"env", "restart_policy"}, first.Detail["changed"])
	assert.Equal(t, created.Id, first.Detail["new_id"])
	assert.NotContains(t, string(admin.get("/audit?limit=500").body), "do-not-log-me")
}

func TestDocker_Images(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	_, admin := h.superadmin()

	var images []openapi.Image

	admin.get(h.dockerRoute("/images")).expect(http.StatusOK).decode(&images)

	index := slices.IndexFunc(images, func(image openapi.Image) bool { return slices.Contains(image.Tags, testImage) })
	require.GreaterOrEqual(t, index, 0)

	image := images[index]
	assert.Positive(t, image.Size)
	assert.True(t, strings.HasPrefix(image.Id, "sha256:"))

	route := h.dockerRoute("/images/" + image.Id)

	var inspected struct {
		ID string `json:"Id"`
	}

	admin.get(route).expect(http.StatusOK).decode(&inspected)
	assert.Equal(t, image.Id, inspected.ID)

	// Browsers send the colon of an ID as %3A. It is the same ID.
	escaped := h.dockerRoute("/images/" + strings.Replace(image.Id, ":", "%3A", 1))
	admin.get(escaped).expect(http.StatusOK)

	// A pull reports progress and says when it is done.
	pull := admin.stream(http.MethodPost, h.dockerRoute("/images/pull"), map[string]any{"image": testImage})
	updates := pull.until("done")
	pull.requireEnd()
	require.Greater(t, len(updates), 1)

	var progress openapi.PullProgress

	require.Equal(t, "progress", updates[0].name)
	updates[0].decode(t, &progress)
	assert.NotEmpty(t, progress.Status)

	pulled := h.awaitAudit(admin, "image.pull", openapi.Ok)
	assert.Equal(t, "image:"+testImage, pulled.Target)
	assert.Equal(t, false, pulled.Detail["with_login"])

	// A pull that fails says why, and the audit log says that it failed.
	stream, failed := admin.open(http.MethodPost, h.dockerRoute("/images/pull"), map[string]any{"image": "localhost:1/kaze/missing:1"})
	if stream != nil {
		events := stream.until("error")
		stream.requireEnd()

		var problem problemBody

		events[len(events)-1].decode(t, &problem)
		assert.GreaterOrEqual(t, problem.Status, http.StatusBadRequest)
	} else {
		assert.GreaterOrEqual(t, failed.status, http.StatusBadRequest)
	}

	h.awaitAudit(admin, "image.pull", openapi.Error)

	admin.post(h.dockerRoute("/images/pull"), map[string]any{"image": "Not A Name"}).problem(http.StatusBadRequest)

	// An image can carry several names. One name can be taken off again
	// without touching the image.
	tag := "kaze-api/" + uniqueName("tag") + ":v1"

	admin.post(route+"/tag", map[string]any{"name": tag}).expect(http.StatusNoContent)
	admin.post(route+"/tag", map[string]any{"name": "Not A Name"}).problem(http.StatusBadRequest)
	admin.delete(route).problem(http.StatusConflict)

	var removed []openapi.RemovedImage

	admin.delete(route + "?tag=" + tag).expect(http.StatusOK).decode(&removed)
	require.NotEmpty(t, removed)
	require.NotNil(t, removed[0].Untagged)
	assert.Equal(t, tag, *removed[0].Untagged)

	// A name the image does not have is refused: the endpoint must not be
	// a way to delete some other image.
	admin.delete(route + "?tag=" + tag).problem(http.StatusNotFound)
	admin.get(route).expect(http.StatusOK)

	admin.get(h.dockerRoute("/images/" + strings.Repeat("a", 64))).problem(http.StatusNotFound)
	admin.get(h.dockerRoute("/images/not-an-id")).problem(http.StatusBadRequest)

	untagged := h.auditEntries(admin, "image.remove")
	assert.Equal(t, tag, untagged[len(untagged)-2].Detail["tag"])
	assert.NotEmpty(t, h.auditEntries(admin, "image.tag"))
}

func TestDocker_VolumesAndNetworks(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	_, admin := h.superadmin()
	containerName := h.runContainer(admin, nil)

	volumeName := uniqueName("vol")
	volumeRoute := h.dockerRoute("/volumes/" + volumeName)

	var volume openapi.Volume

	h.removeVolumeLater(volumeName)
	admin.post(h.dockerRoute("/volumes"), map[string]any{"name": volumeName, "labels": map[string]string{"team": "db"}}).
		expect(http.StatusCreated).decode(&volume)
	assert.Equal(t, volumeName, volume.Name)
	assert.Equal(t, "local", volume.Driver)

	admin.get(volumeRoute).expect(http.StatusOK).decode(&volume)
	assert.Equal(t, "db", volume.Labels["team"])

	var volumes []openapi.Volume

	admin.get(h.dockerRoute("/volumes")).expect(http.StatusOK).decode(&volumes)
	assert.True(t, slices.ContainsFunc(volumes, func(item openapi.Volume) bool { return item.Name == volumeName }))

	admin.delete(volumeRoute).expect(http.StatusNoContent)
	admin.get(volumeRoute).problem(http.StatusNotFound)
	admin.delete(volumeRoute).problem(http.StatusNotFound)

	networkName := uniqueName("net")

	var network openapi.NetworkCreated

	admin.post(h.dockerRoute("/networks"), map[string]any{"name": networkName, "internal": true}).
		expect(http.StatusCreated).decode(&network)
	require.NotEmpty(t, network.Id)
	h.removeNetworkLater(network.Id)

	admin.post(h.dockerRoute("/networks"), map[string]any{"name": networkName}).problem(http.StatusConflict)

	networkRoute := h.dockerRoute("/networks/" + network.Id)

	var networks []openapi.Network

	admin.get(h.dockerRoute("/networks")).expect(http.StatusOK).decode(&networks)

	index := slices.IndexFunc(networks, func(item openapi.Network) bool { return item.Id == network.Id })
	require.GreaterOrEqual(t, index, 0)
	assert.Equal(t, networkName, networks[index].Name)
	assert.True(t, networks[index].Internal)
	assert.NotEmpty(t, networks[index].Subnets)

	admin.post(networkRoute+"/connect", map[string]any{"container": containerName}).expect(http.StatusNoContent)
	assert.Contains(t, string(admin.get(networkRoute).expect(http.StatusOK).body), containerName)
	admin.post(networkRoute+"/disconnect", map[string]any{"container": containerName}).expect(http.StatusNoContent)
	admin.post(networkRoute+"/connect", map[string]any{"container": uniqueName("missing")}).problem(http.StatusNotFound)

	admin.delete(networkRoute).expect(http.StatusNoContent)
	admin.get(networkRoute).problem(http.StatusNotFound)

	for _, action := range []string{"volume.create", "volume.remove", "network.create", "network.connect", "network.disconnect", "network.remove"} {
		assert.NotEmpty(t, h.auditEntries(admin, action), action)
	}

	created := h.auditEntries(admin, "volume.create")
	assert.Equal(t, "volume:"+volumeName, created[0].Target)
}

func TestDocker_Exec(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	_, admin := h.superadmin()
	name := h.runContainer(admin, nil)
	route := h.dockerRoute("/containers/" + name + "/exec")

	conn, status, err := admin.dialExec(route+"?cols=100&rows=30", nil)
	require.NoError(t, err)
	require.Equal(t, http.StatusSwitchingProtocols, status)

	// The session is in the audit log as soon as it is open, not only when
	// it ends.
	opened := h.awaitAudit(admin, "container.exec", openapi.Ok)
	assert.Equal(t, "container:"+name, opened.Target)
	assert.Equal(t, "/bin/sh", opened.Detail["command"])

	term := &shellClient{t: t, conn: conn}

	// The terminal echoes what is typed, so the marker is computed by the
	// shell: "marker-42" can only come from the command having run.
	term.send("echo marker-$((40+2)); stty size\n")
	term.readUntil("marker-42")
	term.readUntil("30 100")

	term.control(`{"type":"resize","cols":132,"rows":43}`)
	term.send("stty size\n")
	term.readUntil("43 132")

	term.send("exit 7\n")

	exit := term.readExit()
	assert.Equal(t, "exit", exit.Type)
	require.NotNil(t, exit.Code)
	assert.Equal(t, 7, *exit.Code)

	// The server closes the connection once the command has ended.
	assert.Equal(t, websocket.StatusNormalClosure, term.readClose())

	// A message that is not part of the protocol ends the session.
	conn, _, err = admin.dialExec(route+"?command=sh&user=root", nil)
	require.NoError(t, err)

	term = &shellClient{t: t, conn: conn}
	term.control(`{"type":"resize","cols":0,"rows":43}`)
	assert.Equal(t, websocket.StatusUnsupportedData, term.readClose())

	// Only a WebSocket request from the dashboard itself gets a terminal.
	assert.Equal(t, "This endpoint needs a WebSocket connection.", admin.get(route).problem(http.StatusUpgradeRequired))

	_, status, err = admin.dialExec(route, http.Header{"Origin": []string{"https://evil.example"}})
	require.Error(t, err)
	require.Equal(t, http.StatusForbidden, status)

	_, status, err = h.newClient().dialExec(route, nil)
	require.Error(t, err)
	require.Equal(t, http.StatusUnauthorized, status)

	_, viewer := h.member(admin, "viewer@example.com", "container.view")

	_, status, err = viewer.dialExec(route, nil)
	require.Error(t, err)
	require.Equal(t, http.StatusForbidden, status)

	// What could not start is answered before the connection is switched.
	_, status, err = admin.dialExec(h.dockerRoute("/containers/"+uniqueName("missing")+"/exec"), nil)
	require.Error(t, err)
	require.Equal(t, http.StatusNotFound, status)

	entries := h.auditEntries(admin, "container.exec")
	results := make([]openapi.AuditEntryResult, 0, len(entries))

	for _, entry := range entries {
		results = append(results, entry.Result)
	}

	assert.ElementsMatch(t, []openapi.AuditEntryResult{
		openapi.Ok, openapi.Ok, openapi.Error, openapi.Denied, openapi.Denied, openapi.Error,
	}, results, "%+v", entries)
}

// TestDocker_StreamsOutliveServerTimeouts reaches the API through an HTTP
// server with read and write timeouts like the real server has, only much
// shorter. Streams, the terminal and the agent's tunnel stay open far
// longer than any normal request, so they must not be cut off by them.
func TestDocker_StreamsOutliveServerTimeouts(t *testing.T) {
	t.Parallel()

	const (
		readTimeout  = 500 * time.Millisecond
		writeTimeout = time.Second
		longEnough   = 3 * time.Second
	)

	h := newHarness(t, withTimeouts(readTimeout, writeTimeout))
	_, admin := h.superadmin()
	name := h.runContainer(admin, nil)
	route := h.dockerRoute("/containers/" + name)

	// From here on everything goes through the server with the timeouts.
	// The agent of this harness has been connected through it all along.
	timed := admin.at(h.timedURL)

	conn, _, err := timed.dialExec(route+"/exec", nil)
	require.NoError(t, err)

	term := &shellClient{t: t, conn: conn}
	stats := timed.stream(http.MethodGet, route+"/stats", nil)
	started := time.Now()

	for time.Since(started) < longEnough {
		event, isOpen := stats.next()
		require.True(t, isOpen, "the stats stream was cut off after %s", time.Since(started))
		require.Equal(t, "stats", event.name)
	}

	stats.close()

	// The terminal sat idle all that time and still works.
	term.send("echo still-$((40+2))\n")
	term.readUntil("still-42")
	term.send("exit\n")
	assert.Equal(t, "exit", term.readExit().Type)

	// A quiet stream is kept open by pings, and they get through as well.
	logs := timed.stream(http.MethodGet, route+"/logs?follow=true", nil)

	select {
	case <-logs.pings:
	case <-time.After(waitFor):
		require.FailNow(t, "no ping arrived on a quiet stream")
	}

	logs.close()

	// The terminal above ran inside the agent's tunnel. It would have died
	// with the tunnel, so the tunnel outlived the timeouts as well.
	assert.Equal(t, hub.StatusOnline, h.hub.Status(h.server.ID))
}

// containerState returns Docker's state word for a container.
func (h *harness) containerState(browser *client, name string) string {
	h.t.Helper()

	var inspected struct {
		State struct{ Status string }
	}

	browser.get(h.dockerRoute("/containers/" + name)).expect(http.StatusOK).decode(&inspected)

	return inspected.State.Status
}

// jsonField returns one field of the container with this name from a
// container list, as raw JSON, to check how it is written.
func jsonField(t *testing.T, list []byte, name, field string) string {
	t.Helper()

	var containers []map[string]json.RawMessage

	require.NoError(t, json.Unmarshal(list, &containers))

	for _, container := range containers {
		var containerName string

		require.NoError(t, json.Unmarshal(container["name"], &containerName))

		if containerName == name {
			return string(container[field])
		}
	}

	require.FailNow(t, "container not in list", name)

	return ""
}
