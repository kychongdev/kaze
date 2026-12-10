//go:build integration

package api

import (
	"net/http"
	"os"
	"path"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kychongdev/kaze/internal/api/openapi"
	"github.com/kychongdev/kaze/internal/sshinstall/sshtest"
)

const (
	sshUser     = "deploy"
	sshPassword = "ssh-login-password"
	sshSudo     = "ssh-sudo-password"
)

// sshServer starts a pretend Linux server behind a test SSH server, and
// puts a fake agent binary in Kaze's folder of binaries.
func (h *harness) sshServer(hasDocker bool) (*sshtest.Server, sshtest.Machine) {
	h.t.Helper()

	machine := sshtest.NewLinux(h.t, sshtest.Linux{
		User: sshUser, Password: sshPassword, SudoPassword: sshSudo,
		UID: "1000", Arch: "x86_64", Hostname: "ssh-web", HasDocker: hasDocker,
	})

	sshtest.WriteScript(h.t, path.Join(h.agentDir, "kaze-linux-amd64"), sshtest.FakeKaze)

	return sshtest.Start(h.t, machine.Options), machine
}

func sshBody(server *sshtest.Server, fingerprint string) map[string]any {
	return map[string]any{
		"host":          server.Host,
		"port":          server.Port,
		"user":          sshUser,
		"password":      sshPassword,
		"sudo_password": sshSudo,
		"fingerprint":   fingerprint,
	}
}

var enrollToken = regexp.MustCompile(`agent enroll .* token=(\S+)`)

// TestSSH_Install installs an agent over SSH from the first request to
// the agent connecting. The pretend server cannot run an agent, so the
// test plays it: it takes the enrollment token the server was given and
// enrolls a real agent with it.
func TestSSH_Install(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	_, admin := h.superadmin()
	server, machine := h.sshServer(true)

	var key openapi.SSHHostKey

	admin.post("/groups/"+h.group.ID.String()+"/ssh-host-key", map[string]any{"host": server.Host, "port": server.Port}).
		expect(http.StatusOK).decode(&key)
	assert.Equal(t, server.Fingerprint, key.Fingerprint)
	assert.Equal(t, "ssh-ed25519", key.Algorithm)

	body := sshBody(server, key.Fingerprint)
	body["server_name"] = "ssh-web"

	stream := admin.stream(http.MethodPost, "/groups/"+h.group.ID.String()+"/ssh-install", body)

	// Plays the server's agent once it has been enrolled.
	var token string

	require.Eventually(t, func() bool {
		log, err := os.ReadFile(machine.Log)
		if err != nil {
			return false
		}

		match := enrollToken.FindSubmatch(log)
		if match == nil {
			return false
		}

		token = string(match[1])

		return true
	}, waitFor, waitCheck)

	h.startAgent(h.enrollWith(token, false))

	events := stream.until("done")
	stream.requireEnd()

	var done []string

	for _, event := range events {
		if event.name != eventStep {
			continue
		}

		var step openapi.SSHStep

		event.decode(t, &step)

		if step.Done {
			done = append(done, string(step.Step))
		}
	}

	assert.Equal(t, []string{"connect", "check", "copy", "enroll", "start", "wait"}, done)

	var installed openapi.SSHInstalled

	events[len(events)-1].decode(t, &installed)
	assert.Equal(t, "ssh-web", installed.ServerName)

	added, err := h.fleet.GetServer(t.Context(), installed.ServerId)
	require.NoError(t, err)
	assert.Equal(t, h.group.ID, added.GroupID)

	// The audit log says where Kaze logged in, never with what.
	entry := h.awaitAudit(admin, "server.ssh_install", openapi.Ok)
	assert.Equal(t, sshUser, entry.Detail["user"])
	assert.Equal(t, key.Fingerprint, entry.Detail["fingerprint"])
	assert.Equal(t, "password", entry.Detail["login"])
	assert.Equal(t, installed.ServerId.String(), entry.Detail["server_id"])

	for _, value := range entry.Detail {
		assert.NotContains(t, value, sshPassword)
		assert.NotContains(t, value, sshSudo)
		assert.NotContains(t, value, token)
	}
}

func TestSSH_Refused(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	_, adminBrowser := h.superadmin()
	server, _ := h.sshServer(false)
	groupRoute := "/groups/" + h.group.ID.String()

	// Another fingerprint: nothing is sent, and the answer names the one
	// the server has.
	body := sshBody(server, "SHA256:notthisone")
	body["server_name"] = "ssh-web"

	stream, failed := adminBrowser.open(http.MethodPost, groupRoute+"/ssh-install", body)
	require.Nil(t, failed)

	events := stream.until(eventError)
	assert.Contains(t, events[len(events)-1].data, server.Fingerprint)
	assert.Contains(t, events[len(events)-1].data, `"status":409`)
	assert.Empty(t, server.Commands())

	// A server without Docker is refused in words that say what to do.
	body["fingerprint"] = server.Fingerprint
	stream, failed = adminBrowser.open(http.MethodPost, groupRoute+"/ssh-install", body)
	require.Nil(t, failed)

	events = stream.until(eventError)
	assert.Contains(t, events[len(events)-1].data, "Docker is not installed")

	// A wrong password is not a 401: that would read as the user's own
	// session ending.
	body["password"] = "wrong"
	stream, failed = adminBrowser.open(http.MethodPost, groupRoute+"/ssh-install", body)
	require.Nil(t, failed)

	events = stream.until(eventError)
	assert.Contains(t, events[len(events)-1].data, `"status":422`)

	h.awaitAudit(adminBrowser, "server.ssh_install", openapi.Error)

	// A repair checks it reached the machine of the server.
	body["password"] = sshPassword
	delete(body, "server_name")

	stream, failed = adminBrowser.open(http.MethodPost, "/servers/"+h.server.ID.String()+"/ssh-repair", body)
	require.Nil(t, failed)

	events = stream.until(eventError)
	assert.Contains(t, events[len(events)-1].data, "This is ssh-web, not ")

	// The permission is its own: everything else about servers is not
	// enough.
	_, member := h.member(adminBrowser, "ops@example.com",
		"server.view", "server.enroll", "server.upgrade_agent", "terminal.open")

	member.post(groupRoute+"/ssh-host-key", map[string]any{"host": server.Host, "port": server.Port}).
		problem(http.StatusForbidden)
	member.post(groupRoute+"/ssh-install", body).problem(http.StatusForbidden)
	member.post("/servers/"+h.server.ID.String()+"/ssh-repair", body).problem(http.StatusForbidden)
}

func TestSSH_SetupScript(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	_, admin := h.superadmin()
	server, machine := h.sshServer(false)
	installRoute := "/groups/" + h.group.ID.String() + "/ssh-install"

	body := sshBody(server, server.Fingerprint)
	body["server_name"] = "ssh-web"
	body["run_setup_script"] = true

	// Nothing is saved yet: asking for it is refused before any login.
	admin.post(installRoute, body).problem(http.StatusConflict)
	assert.Empty(t, server.Commands())

	var saved openapi.SetupScript

	admin.get("/settings/setup-script").expect(http.StatusOK).decode(&saved)
	assert.Empty(t, saved.Script)

	// The script prints, but installs no Docker.
	script := "echo 'upgrading packages'\necho 'one warning' >&2\ntouch '" + path.Join(machine.Root, "ran") + "'\n"
	admin.put("/settings/setup-script", map[string]any{"script": script}).expect(http.StatusOK).decode(&saved)
	assert.Equal(t, script, saved.Script)

	var me openapi.Me

	admin.get("/auth/me").expect(http.StatusOK).decode(&me)
	assert.True(t, me.HasSetupScript)

	entry := h.awaitAudit(admin, "settings.setup_script", openapi.Ok)
	assert.Len(t, entry.Detail["sha256"], 64)

	for _, value := range entry.Detail {
		assert.NotContains(t, value, "upgrading packages", "the audit log keeps the hash, not the text")
	}

	stream, failed := admin.open(http.MethodPost, installRoute, body)
	require.Nil(t, failed)

	events := stream.until(eventError)
	assert.Contains(t, events[len(events)-1].data, "After the setup script: Docker is not installed")
	assert.FileExists(t, path.Join(machine.Root, "ran"))

	var printed strings.Builder

	for _, event := range events {
		if event.name == eventOutput {
			var output openapi.SSHOutput

			event.decode(t, &output)
			printed.WriteString(output.Text)
		}
	}

	assert.Contains(t, printed.String(), "upgrading packages\n")
	assert.Contains(t, printed.String(), "one warning\n")

	install := h.awaitAudit(admin, "server.ssh_install", openapi.Error)
	assert.Equal(t, entry.Detail["sha256"], install.Detail["setup_script_sha256"])

	// Spaces only remove it.
	admin.put("/settings/setup-script", map[string]any{"script": "  \n"}).expect(http.StatusOK)
	admin.get("/auth/me").expect(http.StatusOK).decode(&me)
	assert.False(t, me.HasSetupScript)

	// Only superadmins see or change it, even with every SSH permission.
	_, member := h.member(admin, "ops@example.com", "server.view", "server.enroll", "server.install_ssh")
	member.get("/settings/setup-script").problem(http.StatusForbidden)
	member.put("/settings/setup-script", map[string]any{"script": "true"}).problem(http.StatusForbidden)
}
