//go:build integration

package api

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"testing"

	"github.com/google/uuid"
	dockerclient "github.com/moby/moby/client"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/crypto/bcrypt"

	"github.com/kychongdev/kaze/internal/api/openapi"
)

// registryImage is the registry server the private registry test runs
// inside the test daemon.
const registryImage = "registry:3"

func TestDocker_Registries(t *testing.T) {
	t.Parallel()

	const (
		firstPassword  = "first-registry-password"
		secondPassword = "second-registry-password"
		// A password inside a pasted URL, where the host belongs.
		pastedPassword = "pasted-url-password"
	)

	h := newHarness(t)
	_, admin := h.superadmin()
	groupRoute := "/groups/" + h.group.ID.String() + "/registries"

	var registries []openapi.Registry

	admin.get(groupRoute).expect(http.StatusOK).decode(&registries)
	assert.Empty(t, registries)
	assert.JSONEq(t, "[]", string(admin.get(groupRoute).body))

	var created openapi.Registry

	reply := admin.post(groupRoute, map[string]any{
		"name": "GitHub", "host": "https://GHCR.io/", "username": "bot", "password": firstPassword,
	}).expect(http.StatusCreated)
	reply.decode(&created)
	assert.Equal(t, "ghcr.io", created.Host, "the host is stored the way image names write it")
	assert.Equal(t, "GitHub", created.Name)
	assert.Equal(t, "bot", created.Username)
	assert.Equal(t, h.group.ID, created.GroupId)
	assert.NotContains(t, string(reply.body), firstPassword)
	assert.NotContains(t, string(reply.body), "password")

	route := "/registries/" + created.Id.String()

	// One login per registry and group, and nothing that is not a host.
	assert.Equal(t, `This group has a login for ghcr.io already: "GitHub". Change that one, or remove it first.`,
		admin.post(groupRoute, map[string]any{"name": "Again", "host": "ghcr.io", "username": "x", "password": "y"}).
			problem(http.StatusConflict))
	admin.post(groupRoute, map[string]any{
		"name": "Bad", "host": "https://user:" + pastedPassword + "@ghcr.io", "username": "x", "password": "y",
	}).problem(http.StatusBadRequest)
	admin.post(groupRoute, map[string]any{"name": "Bad", "host": "quay.io", "username": "x", "password": ""}).
		problem(http.StatusBadRequest)
	assert.Equal(t, "No such group.", admin.get("/groups/"+uuid.NewString()+"/registries").problem(http.StatusNotFound))

	var updated openapi.Registry

	admin.patch(route, map[string]any{"name": "GitHub packages"}).expect(http.StatusOK).decode(&updated)
	assert.Equal(t, "GitHub packages", updated.Name)
	assert.Equal(t, "bot", updated.Username)

	reply = admin.patch(route, map[string]any{"username": "deploy", "password": secondPassword}).expect(http.StatusOK)
	reply.decode(&updated)
	assert.Equal(t, "deploy", updated.Username)
	assert.NotContains(t, string(reply.body), secondPassword)

	// Seeing the logins is not changing them.
	_, viewer := h.member(admin, "viewer@example.com", "registry.view")

	viewer.get(groupRoute).expect(http.StatusOK).decode(&registries)
	require.Len(t, registries, 1)
	assert.Equal(t, "ghcr.io", registries[0].Host)
	viewer.post(groupRoute, map[string]any{"name": "Mine", "host": "quay.io", "username": "x", "password": "y"}).
		problem(http.StatusForbidden)
	viewer.patch(route, map[string]any{"name": "Mine"}).problem(http.StatusForbidden)
	viewer.delete(route).problem(http.StatusForbidden)
	viewer.post(route+"/test", nil).problem(http.StatusForbidden)

	// Someone who manages registries of another group cannot tell this
	// login from one that does not exist.
	var other openapi.Group

	admin.post("/groups", map[string]any{"name": "Other"}).expect(http.StatusCreated).decode(&other)

	manager := h.createUser(admin, "manager@example.com", false)
	h.setAccess(admin, manager, []grant{
		{groupID: other.Id, permission: "registry.view"},
		{groupID: other.Id, permission: "registry.manage"},
	})

	managerBrowser := h.login(manager)

	assert.Equal(t, "No such registry login.", managerBrowser.patch(route, map[string]any{"name": "Mine"}).problem(http.StatusNotFound))
	assert.Equal(t, "No such registry login.", managerBrowser.delete(route).problem(http.StatusNotFound))
	assert.Equal(t, "No such registry login.", managerBrowser.delete("/registries/"+uuid.NewString()).problem(http.StatusNotFound))
	assert.Equal(t, "No such group.", managerBrowser.get(groupRoute).problem(http.StatusNotFound))

	// The same host can have its own login in another group.
	managerBrowser.post("/groups/"+other.Id.String()+"/registries", map[string]any{
		"name": "GitHub", "host": "ghcr.io", "username": "other-bot", "password": firstPassword,
	}).expect(http.StatusCreated)

	admin.delete(route).expect(http.StatusNoContent)
	admin.delete(route).problem(http.StatusNotFound)
	admin.patch(route, map[string]any{"name": "Gone"}).problem(http.StatusNotFound)
	assert.JSONEq(t, "[]", string(admin.get(groupRoute).body))

	// The audit log says who changed which login, and never the password.
	createdEntries := h.auditEntries(admin, "registry.create")
	first := createdEntries[len(createdEntries)-1]
	assert.Equal(t, openapi.Ok, first.Result)
	assert.Equal(t, "registry:"+created.Id.String(), first.Target)
	assert.Equal(t, "ghcr.io", first.Detail["host"])
	assert.Equal(t, "bot", first.Detail["username"])
	require.NotNil(t, first.GroupId)
	assert.Equal(t, h.group.ID, *first.GroupId)

	updatedEntries := h.auditEntries(admin, "registry.update")

	changes := make([]any, 0, len(updatedEntries))
	for _, entry := range updatedEntries {
		if entry.Result == openapi.Ok {
			changes = append(changes, entry.Detail["password_changed"])
		}
	}

	assert.Equal(t, []any{true, false}, changes)
	assert.NotEmpty(t, h.auditEntries(admin, "registry.delete"))

	everything := string(admin.get("/audit?limit=500").body)
	assert.NotContains(t, everything, firstPassword)
	assert.NotContains(t, everything, secondPassword)
	assert.NotContains(t, everything, pastedPassword)
}

// TestDocker_PrivateRegistry runs a real registry that wants a login, and
// checks that a group's stored login is what lets its servers pull from it.
func TestDocker_PrivateRegistry(t *testing.T) {
	t.Parallel()

	const (
		username = "puller"
		password = "private-registry-password"
	)

	h := newHarness(t)
	_, admin := h.superadmin()
	host := h.startRegistry(admin, username, password)
	image := host + "/kaze/" + uniqueName("app") + ":v1"
	localID := h.imageID(admin, testImage)
	imageRoute := h.dockerRoute("/images/" + localID)

	// Put an image into the registry, then forget it locally, so that only
	// a pull can bring it back.
	admin.post(imageRoute+"/tag", map[string]any{"name": image}).expect(http.StatusNoContent)
	h.push(image, username, password)
	admin.delete(imageRoute + "?tag=" + url.QueryEscape(image)).expect(http.StatusOK)

	pull := func(browser *client) (isDone bool, detail string) {
		t.Helper()

		return h.pullImage(browser, image)
	}

	isDone, detail := pull(admin)
	require.False(t, isDone, "the registry let a pull through without a login")
	assert.Equal(t, host+" refused the pull. The image does not exist, or it is private and this group has no registry login for "+
		host+".", detail)
	assert.Equal(t, false, h.awaitAudit(admin, "image.pull", openapi.Error).Detail["with_login"])

	// A login of another group is not used for this group's servers.
	var other openapi.Group

	admin.post("/groups", map[string]any{"name": "Other"}).expect(http.StatusCreated).decode(&other)

	var otherLogin openapi.Registry

	admin.post("/groups/"+other.Id.String()+"/registries", map[string]any{
		"name": "Private", "host": host, "username": username, "password": password,
	}).expect(http.StatusCreated).decode(&otherLogin)

	// A group with no server online cannot try its login.
	assert.Contains(t, admin.post("/registries/"+otherLogin.Id.String()+"/test", nil).problem(http.StatusConflict),
		"No server of this group is online")

	isDone, _ = pull(admin)
	require.False(t, isDone, "another group's login was used")

	// A wrong password is sent, and refused by the registry.
	var registry openapi.Registry

	admin.post("/groups/"+h.group.ID.String()+"/registries", map[string]any{
		"name": "Private", "host": host, "username": username, "password": "not-the-password",
	}).expect(http.StatusCreated).decode(&registry)

	isDone, detail = pull(admin)
	require.False(t, isDone, "the registry accepted a wrong password")
	assert.Contains(t, detail, host+" refused the registry login of this group.")
	assert.Equal(t, true, h.awaitAudit(admin, "image.pull", openapi.Error).Detail["with_login"])

	// "Test" says so too, from the group's own server.
	var tested openapi.RegistryTest

	testRoute := "/registries/" + registry.Id.String() + "/test"
	reply := admin.post(testRoute, nil).expect(http.StatusOK)
	reply.decode(&tested)
	assert.False(t, tested.Works)
	assert.Contains(t, tested.Message, host+" refused the login: ")
	assert.Equal(t, h.server.Name, tested.ServerName)
	assert.NotContains(t, string(reply.body), "not-the-password")

	admin.patch("/registries/"+registry.Id.String(), map[string]any{"password": password}).expect(http.StatusOK)

	admin.post(testRoute, nil).expect(http.StatusOK).decode(&tested)
	assert.True(t, tested.Works)
	assert.Equal(t, "The login works.", tested.Message)

	tests := h.auditEntries(admin, "registry.test")
	require.Len(t, tests, 3)
	assert.Equal(t, true, tests[0].Detail["works"])
	assert.Equal(t, false, tests[1].Detail["works"])
	assert.Equal(t, h.server.ID.String(), tests[0].Detail["server_id"])

	// With the right login anyone who may pull can pull, without ever
	// seeing the password.
	_, puller := h.member(admin, "puller@example.com", "image.pull", "image.view", "container.create")

	puller.get("/groups/" + h.group.ID.String() + "/registries").problem(http.StatusForbidden)

	isDone, detail = pull(puller)
	require.True(t, isDone, detail)

	pulled := h.awaitAudit(admin, "image.pull", openapi.Ok)
	assert.Equal(t, "image:"+image, pulled.Target)
	assert.Equal(t, true, pulled.Detail["with_login"])

	var images []openapi.Image

	puller.get(h.dockerRoute("/images")).expect(http.StatusOK).decode(&images)
	assert.True(t, slices.ContainsFunc(images, func(item openapi.Image) bool { return slices.Contains(item.Tags, image) }))

	name := uniqueName("private")
	h.removeContainerLater(name)
	puller.post(h.dockerRoute("/containers"), map[string]any{"name": name, "image": image, "command": idleCommand}).
		expect(http.StatusCreated)

	// What came back from the registry is an image of its own, so the name
	// is taken off that one.
	admin.delete(h.dockerRoute("/containers/" + name + "?force=true")).expect(http.StatusNoContent)
	admin.delete(h.dockerRoute("/images/"+h.imageID(admin, image)) + "?tag=" + url.QueryEscape(image)).
		expect(http.StatusOK)

	everything := string(admin.get("/audit?limit=500").body)
	assert.NotContains(t, everything, password)
	assert.NotContains(t, everything, "not-the-password")
}

func TestDocker_Prune(t *testing.T) { //nolint:paralleltest // prunes the whole daemon
	h := newHarness(t)
	_, admin := h.superadmin()

	detail := admin.post(h.dockerRoute("/prune"), map[string]any{}).problem(http.StatusBadRequest)
	assert.Equal(t, "Choose at least one kind of object to prune.", detail)

	_, operator := h.member(admin, "operator@example.com", "container.view", "container.remove", "volume.remove")

	operator.post(h.dockerRoute("/prune"), map[string]any{"containers": true}).problem(http.StatusForbidden)
	operator.post(h.dockerRoute("/volumes/prune"), nil).problem(http.StatusForbidden)

	createUnused := func() (container, volume, network string) {
		t.Helper()

		container = uniqueName("stopped")
		h.removeContainerLater(container)
		admin.post(h.dockerRoute("/containers"), map[string]any{"name": container, "image": testImage, "start": false}).
			expect(http.StatusCreated)

		volume = uniqueName("unused")
		h.removeVolumeLater(volume)
		admin.post(h.dockerRoute("/volumes"), map[string]any{"name": volume}).expect(http.StatusCreated)

		network = uniqueName("unused")
		h.removeNetworkLater(network)
		admin.post(h.dockerRoute("/networks"), map[string]any{"name": network}).expect(http.StatusCreated)

		return container, volume, network
	}

	// Something in use must survive every prune.
	running := h.runContainer(admin, nil)
	container, volume, _ := createUnused()

	var report openapi.PruneReport

	admin.post(h.dockerRoute("/prune"), map[string]any{
		"containers": true, "images": true, "volumes": true, "networks": true, "build_cache": true,
	}).expect(http.StatusOK).decode(&report)
	assert.Equal(t, 1, report.Containers)
	assert.Equal(t, 1, report.Volumes)
	assert.Equal(t, 1, report.Networks)
	assert.Zero(t, report.Images, "the test image has a name, so it stays")

	admin.get(h.dockerRoute("/containers/" + container)).problem(http.StatusNotFound)
	admin.get(h.dockerRoute("/volumes/" + volume)).problem(http.StatusNotFound)
	assert.Equal(t, "running", h.containerState(admin, running))

	entries := h.auditEntries(admin, "docker.prune")
	require.Len(t, entries, 3)
	assert.Equal(t, openapi.Ok, entries[0].Result)
	assert.Equal(t, "server:"+h.server.ID.String(), entries[0].Target)
	assert.InDelta(t, 1, entries[0].Detail["containers"], 0)
	assert.InDelta(t, 1, entries[0].Detail["volumes"], 0)
	assert.Equal(t, openapi.Denied, entries[1].Result)
	assert.Equal(t, openapi.Error, entries[2].Result)

	// Each kind can be pruned on its own.
	container, _, _ = createUnused()

	admin.post(h.dockerRoute("/volumes/prune"), nil).expect(http.StatusOK).decode(&report)
	assert.Equal(t, 1, report.Volumes)
	assert.Zero(t, report.Containers)
	assert.Zero(t, report.Networks)

	admin.post(h.dockerRoute("/networks/prune"), nil).expect(http.StatusOK).decode(&report)
	assert.Equal(t, 1, report.Networks)
	assert.Zero(t, report.Volumes)

	admin.post(h.dockerRoute("/images/prune"), map[string]any{}).expect(http.StatusOK).decode(&report)
	assert.Zero(t, report.Images)
	assert.Zero(t, report.Containers)
	admin.get(h.dockerRoute("/containers/" + container)).expect(http.StatusOK)
	admin.get(h.dockerRoute("/images/" + h.imageID(admin, testImage))).expect(http.StatusOK)

	for _, action := range []string{"volume.prune", "network.prune", "image.prune"} {
		assert.NotEmpty(t, h.auditEntries(admin, action), action)
	}
}

// imageID returns the ID of the image that has this name.
func (h *harness) imageID(browser *client, name string) string {
	h.t.Helper()

	var images []openapi.Image

	browser.get(h.dockerRoute("/images")).expect(http.StatusOK).decode(&images)

	index := slices.IndexFunc(images, func(image openapi.Image) bool { return slices.Contains(image.Tags, name) })
	require.GreaterOrEqual(h.t, index, 0, "no image named %s", name)

	return images[index].Id
}

// pullImage pulls an image through the API. It reports whether the pull
// finished, and what the API said when it did not.
func (h *harness) pullImage(browser *client, image string) (isDone bool, detail string) {
	h.t.Helper()

	stream, failed := browser.open(http.MethodPost, h.dockerRoute("/images/pull"), map[string]any{"image": image})
	if stream == nil {
		require.GreaterOrEqual(h.t, failed.status, http.StatusBadRequest)

		return false, failed.problem(failed.status)
	}

	for {
		event, isOpen := stream.next()
		require.True(h.t, isOpen, "the pull ended without saying how")

		switch event.name {
		case "done":
			stream.requireEnd()

			return true, ""
		case "error":
			var problem problemBody

			event.decode(h.t, &problem)
			require.GreaterOrEqual(h.t, problem.Status, http.StatusBadRequest)
			stream.requireEnd()

			return false, problem.Detail
		default:
			require.Equal(h.t, "progress", event.name)
		}
	}
}

// startRegistry runs an image registry inside the test daemon that only
// answers to this login. It returns the registry's host as the daemon sees
// it. The daemon talks plain HTTP to registries on its own loopback
// address, so no certificate is needed.
func (h *harness) startRegistry(admin *client, username, password string) string {
	h.t.Helper()

	isDone, detail := h.pullImage(admin, registryImage)
	require.True(h.t, isDone, detail)

	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.MinCost)
	require.NoError(h.t, err)

	// The registry reads its logins from a file. The start command writes
	// that file from the environment, so nothing has to be copied in.
	const start = `printf '%s\n' "$HTPASSWD" > /htpasswd && ` +
		`exec registry serve "$(ls /etc/distribution/config.yml /etc/docker/registry/config.yml 2>/dev/null | head -n 1)"`

	name := h.runContainer(admin, map[string]any{
		"image":      registryImage,
		"entrypoint": []string{"sh", "-c", start},
		"command":    []string{},
		"env": []string{
			"HTPASSWD=" + username + ":" + string(hash),
			"REGISTRY_AUTH=htpasswd",
			"REGISTRY_AUTH_HTPASSWD_REALM=kaze-test",
			"REGISTRY_AUTH_HTPASSWD_PATH=/htpasswd",
		},
		"ports": []any{map[string]any{"container_port": 5000, "protocol": "tcp", "host_ip": "127.0.0.1"}},
	})

	var ports openapi.PublishedPorts

	admin.get("/ports").expect(http.StatusOK).decode(&ports)

	index := slices.IndexFunc(ports.Ports, func(port openapi.PublishedPort) bool { return port.ContainerName == name })
	require.GreaterOrEqual(h.t, index, 0, "the registry published no port")

	return "127.0.0.1:" + strconv.Itoa(ports.Ports[index].HostPort)
}

// push uploads an image to a registry, straight through Docker: pushing is
// not something the API offers. The registry may still be starting, so it
// is tried until it works.
func (h *harness) push(image, username, password string) {
	h.t.Helper()

	login, err := json.Marshal(map[string]string{"username": username, "password": password})
	require.NoError(h.t, err)

	options := dockerclient.ImagePushOptions{RegistryAuth: base64.URLEncoding.EncodeToString(login)}

	var lastErr error

	isPushed := assert.Eventually(h.t, func() bool {
		var pushed dockerclient.ImagePushResponse

		pushed, lastErr = h.rawDocker.ImagePush(h.t.Context(), image, options)
		if lastErr != nil {
			return false
		}

		lastErr = pushed.Wait(h.t.Context())

		return lastErr == nil
	}, waitFor, 4*waitCheck)
	require.True(h.t, isPushed, "pushing %s: %v", image, lastErr)
}
