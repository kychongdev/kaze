//go:build integration

package api

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/moby/moby/api/types/container"
	dockerclient "github.com/moby/moby/client"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kychongdev/kaze/internal/api/openapi"
)

// composeFile is a project of one idle container. Its greeting comes from
// the .env file.
func composeFile(tag string) string {
	return "services:\n" +
		"  app:\n" +
		"    image: " + testImage + "\n" +
		"    command: [\"sleep\", \"3600\"]\n" +
		"    environment:\n" +
		"      GREETING: ${GREETING}\n" +
		"    labels:\n" +
		"      kaze.test.tag: \"" + tag + "\"\n"
}

// composeRoute returns a route under the Compose projects of the harness's
// server.
func (h *harness) composeRoute(suffix string) string {
	return "/servers/" + h.server.ID.String() + "/compose" + suffix
}

// downLater takes a project down when the test ends, whatever happened.
func (h *harness) downLater(project string) {
	h.t.Helper()

	h.t.Cleanup(func() {
		ctx := context.WithoutCancel(h.t.Context())

		containers, err := h.rawDocker.ContainerList(ctx, dockerclient.ContainerListOptions{
			All:     true,
			Filters: make(dockerclient.Filters).Add("label", "com.docker.compose.project="+project),
		})
		if !assert.NoError(h.t, err) {
			return
		}

		for _, item := range containers.Items {
			_, err := h.rawDocker.ContainerRemove(ctx, item.ID, dockerclient.ContainerRemoveOptions{Force: true})
			assert.NoError(h.t, err)
		}
	})
}

// deploy sends files and reads the stream to its end. It returns the
// output and the last event.
func deploy(t *testing.T, browser *client, route string, body any) (output string, last sseEvent) {
	t.Helper()

	stream := browser.stream(http.MethodPut, route, body)

	var text strings.Builder

	for {
		event, isOpen := stream.next()
		require.True(t, isOpen, "the stream ended without done or error; output: %s", text.String())

		if event.name == eventOutput {
			var piece openapi.ComposeOutput

			event.decode(t, &piece)
			text.WriteString(piece.Text)

			continue
		}

		stream.requireEnd()

		return text.String(), event
	}
}

// appContainer returns the project's one container as Docker sees it.
func (h *harness) appContainer(project string) container.InspectResponse {
	h.t.Helper()

	containers, err := h.rawDocker.ContainerList(h.t.Context(), dockerclient.ContainerListOptions{
		All:     true,
		Filters: make(dockerclient.Filters).Add("label", "com.docker.compose.project="+project),
	})
	require.NoError(h.t, err)
	require.Len(h.t, containers.Items, 1)

	inspected, err := h.rawDocker.ContainerInspect(h.t.Context(), containers.Items[0].ID, dockerclient.ContainerInspectOptions{})
	require.NoError(h.t, err)

	return inspected.Container
}

func TestCompose_DeployChangeRollBackAndDelete(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	_, admin := h.superadmin()

	project := uniqueName("p")
	h.downLater(project)
	route := h.composeRoute("/" + project)

	// The first deploy creates the project.
	output, done := deploy(t, admin, route, map[string]any{"compose": composeFile("one"), "env": "GREETING=hello\n"})
	require.Equal(t, eventDone, done.name, "output: %s, last: %s", output, done.data)

	var first openapi.ComposeVersion

	done.decode(t, &first)
	assert.Equal(t, 1, first.Version)
	assert.Equal(t, openapi.ComposeVersionSourceDeploy, first.Source)
	require.NotNil(t, first.ExitCode)
	assert.Equal(t, 0, *first.ExitCode)
	assert.NotEmpty(t, output)

	app := h.appContainer(project)
	assert.True(t, app.State.Running)
	assert.Equal(t, "one", app.Config.Labels["kaze.test.tag"])
	assert.Contains(t, app.Config.Env, "GREETING=hello")

	var projects []openapi.ComposeProject

	admin.get(h.composeRoute("")).expect(http.StatusOK).decode(&projects)

	var listed *openapi.ComposeProject

	for i := range projects {
		if projects[i].Name == project {
			listed = &projects[i]
		}
	}

	require.NotNil(t, listed)
	assert.True(t, listed.Managed)
	assert.True(t, listed.ContainersKnown)
	assert.Equal(t, 1, listed.Running)
	assert.Equal(t, []string{"app"}, listed.Services)
	require.NotNil(t, listed.Current)
	assert.Equal(t, 1, listed.Current.Version)

	var detail openapi.ComposeProjectDetail

	admin.get(route).expect(http.StatusOK).decode(&detail)
	require.Len(t, detail.Containers, 1)
	assert.Equal(t, "running", detail.Containers[0].State)

	// A change is a new version, and replaces the container.
	_, done = deploy(t, admin, route, map[string]any{"compose": composeFile("two")})
	require.Equal(t, eventDone, done.name, done.data)
	assert.Equal(t, "two", h.appContainer(project).Config.Labels["kaze.test.tag"])
	// The .env file went with the version that had it.
	assert.Contains(t, h.appContainer(project).Config.Env, "GREETING=")
	assert.NotContains(t, h.appContainer(project).Config.Env, "GREETING=hello")

	// Rolling back deploys a copy of version 1.
	rollback := admin.stream(http.MethodPost, route+"/rollback", map[string]any{"version": 1})
	events := rollback.until(eventDone)
	rollback.requireEnd()

	var third openapi.ComposeVersion

	events[len(events)-1].decode(t, &third)
	assert.Equal(t, 3, third.Version)
	assert.Equal(t, openapi.ComposeVersionSourceRollback, third.Source)
	require.NotNil(t, third.RestoredFrom)
	assert.Equal(t, 1, *third.RestoredFrom)
	assert.Equal(t, "one", h.appContainer(project).Config.Labels["kaze.test.tag"])
	assert.Contains(t, h.appContainer(project).Config.Env, "GREETING=hello")

	var versions []openapi.ComposeVersion

	admin.get(route + "/versions").expect(http.StatusOK).decode(&versions)
	require.Len(t, versions, 3)
	assert.Equal(t, 3, versions[0].Version)
	require.NotNil(t, versions[0].CreatedByEmail)

	var files openapi.ComposeVersionFiles

	admin.get(route + "/versions/2").expect(http.StatusOK).decode(&files)
	assert.Equal(t, composeFile("two"), files.Compose)
	assert.Empty(t, files.Env)

	admin.get(route + "/versions/0").expect(http.StatusOK).decode(&files)
	assert.Equal(t, 3, files.Version.Version)
	assert.Equal(t, "GREETING=hello\n", files.Env)

	admin.get(route + "/versions/9").problem(http.StatusNotFound)

	// Restart and pull keep the project as it is.
	restart := admin.stream(http.MethodPost, route+"/restart", nil)
	restart.until(eventDone)
	restart.requireEnd()

	// Down stops the project; Kaze keeps it.
	down := admin.stream(http.MethodPost, route+"/down", nil)
	down.until(eventDone)
	down.requireEnd()

	admin.get(route).expect(http.StatusOK).decode(&detail)
	assert.Empty(t, detail.Containers)
	assert.True(t, detail.Managed)

	_, done = deploy(t, admin, route, map[string]any{"compose": composeFile("four")})
	require.Equal(t, eventDone, done.name, done.data)
	assert.True(t, h.appContainer(project).State.Running)

	// Delete takes it down and forgets it.
	remove := admin.stream(http.MethodDelete, route, nil)
	remove.until(eventDone)
	remove.requireEnd()

	admin.get(route).problem(http.StatusNotFound)
	admin.get(route + "/versions").problem(http.StatusNotFound)

	deployed := h.awaitAudit(admin, "compose.deploy", openapi.Ok)
	assert.Equal(t, "compose_project:"+project, deployed.Target)
	assert.InDelta(t, 4, deployed.Detail["version"], 0)
	h.awaitAudit(admin, "compose.rollback", openapi.Ok)
	h.awaitAudit(admin, "compose.restart", openapi.Ok)
	h.awaitAudit(admin, "compose.down", openapi.Ok)
	h.awaitAudit(admin, "compose.delete", openapi.Ok)
}

func TestCompose_RefusesWhatItCannotDeploy(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	_, admin := h.superadmin()

	route := h.composeRoute("/" + uniqueName("p"))

	detail := admin.put(route, map[string]any{"compose": "services:\n  api:\n    build: .\n"}).problem(http.StatusBadRequest)
	assert.Contains(t, detail, "build section")

	detail = admin.put(route, map[string]any{"compose": "services: [oops"}).problem(http.StatusBadRequest)
	assert.Contains(t, detail, "not valid YAML")

	admin.put(h.composeRoute("/Not_A_Name"), map[string]any{"compose": composeFile("x")}).problem(http.StatusBadRequest)

	// A file Compose itself rejects fails on the server, with its words in
	// the output, and the version is kept as the current one.
	project := uniqueName("p")
	h.downLater(project)

	output, last := deploy(t, admin, h.composeRoute("/"+project), map[string]any{
		"compose": "services:\n  app:\n    image: " + testImage + "\n    restart: sometimes\n",
	})
	require.Equal(t, eventError, last.name, "output: %s", output)

	var problem problemBody

	last.decode(t, &problem)
	assert.Equal(t, http.StatusBadGateway, problem.Status)
	assert.Contains(t, problem.Detail, "exit code")
	assert.Contains(t, output, "restart")

	var versions []openapi.ComposeVersion

	admin.get(h.composeRoute("/" + project + "/versions")).expect(http.StatusOK).decode(&versions)
	require.Len(t, versions, 1)
	require.NotNil(t, versions[0].ExitCode)
	assert.NotEqual(t, 0, *versions[0].ExitCode)

	h.awaitAudit(admin, "compose.deploy", openapi.Error)
}

func TestCompose_HandStartedProjectIsReadOnlyUntilImported(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	_, admin := h.superadmin()

	project := uniqueName("p")
	h.downLater(project)

	// A container that Compose started by hand, as far as its labels say.
	name := h.runContainer(admin, map[string]any{"labels": map[string]string{
		"com.docker.compose.project":             project,
		"com.docker.compose.service":             "web",
		"com.docker.compose.project.working_dir": "/opt/" + project,
	}})
	h.removeContainerLater(name)

	route := h.composeRoute("/" + project)

	var detail openapi.ComposeProjectDetail

	admin.get(route).expect(http.StatusOK).decode(&detail)
	assert.False(t, detail.Managed)
	assert.Nil(t, detail.Current)
	require.NotNil(t, detail.WorkingDir)
	assert.Equal(t, "/opt/"+project, *detail.WorkingDir)
	assert.Equal(t, []string{"web"}, detail.Services)

	admin.put(route, map[string]any{"compose": composeFile("x")}).problem(http.StatusConflict)
	admin.post(route+"/restart", nil).problem(http.StatusConflict)
	admin.get(route + "/versions").problem(http.StatusConflict)

	var imported openapi.ComposeVersion

	admin.post(route+"/import", map[string]any{"compose": composeFile("x")}).expect(http.StatusCreated).decode(&imported)
	assert.Equal(t, 1, imported.Version)
	assert.Equal(t, openapi.ComposeVersionSourceImport, imported.Source)
	assert.Nil(t, imported.DeployedAt)

	admin.get(route).expect(http.StatusOK).decode(&detail)
	assert.True(t, detail.Managed)

	admin.post(route+"/import", map[string]any{"compose": composeFile("x")}).problem(http.StatusConflict)
	admin.post(h.composeRoute("/"+uniqueName("ghost")+"/import"), map[string]any{"compose": composeFile("x")}).
		problem(http.StatusNotFound)

	h.awaitAudit(admin, "compose.import", openapi.Ok)
}

func TestCompose_WhoMayDoWhat(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	_, admin := h.superadmin()

	project := uniqueName("p")
	h.downLater(project)
	route := h.composeRoute("/" + project)

	_, done := deploy(t, admin, route, map[string]any{"compose": composeFile("x"), "env": "GREETING=secret"})
	require.Equal(t, eventDone, done.name, done.data)

	_, viewer := h.member(admin, "viewer@example.com", "server.view", "compose.view")
	viewer.get(h.composeRoute("")).expect(http.StatusOK)
	viewer.get(route).expect(http.StatusOK)
	viewer.get(route + "/versions").expect(http.StatusOK)
	// The .env file holds secrets: reading files is its own permission.
	viewer.get(route + "/versions/0").problem(http.StatusForbidden)
	viewer.put(route, map[string]any{"compose": composeFile("y")}).problem(http.StatusForbidden)
	viewer.post(route+"/pull", nil).problem(http.StatusForbidden)
	viewer.delete(route).problem(http.StatusForbidden)

	_, deployer := h.member(admin, "deployer@example.com", "server.view", "compose.view", "compose.deploy")
	// Removing volumes deletes data, which takes compose.remove.
	detail := deployer.post(route+"/down?volumes=true", nil).problem(http.StatusForbidden)
	assert.Contains(t, detail, "volumes")
	deployer.delete(route).problem(http.StatusForbidden)

	down := deployer.stream(http.MethodPost, route+"/down", nil)
	down.until(eventDone)
	down.requireEnd()

	_, outsider := h.member(admin, "outsider@example.com")
	outsider.get(h.composeRoute("")).problem(http.StatusForbidden)
}
