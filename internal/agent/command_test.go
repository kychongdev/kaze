package agent

import (
	"encoding/base64"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kychongdev/kaze/internal/tunnel"
)

// fakeDockerCLI is a stand-in for the docker command line. It prints what
// it was asked and where, and what Compose would read. A Compose file
// that says "fail" makes it fail; "slow" makes it wait for a file named
// "go" in the project directory.
const fakeDockerCLI = `#!/bin/sh
if [ "$1 $2" = "compose version" ]; then
	echo "Docker Compose version v2.40.0"
	exit 0
fi
echo "args: $*"
echo "dir: $(pwd)"
echo "docker_host: $DOCKER_HOST"
echo "leak: $KAZE_TEST_LEAK"
if [ -f "$DOCKER_CONFIG/config.json" ]; then
	echo "config: $(cat "$DOCKER_CONFIG/config.json")"
	echo "config_dir: $DOCKER_CONFIG"
fi
if [ -f compose.yaml ]; then
	echo "compose: $(cat compose.yaml)"
fi
if [ -f .env ]; then
	echo "env: $(cat .env)"
fi
echo "progress" >&2
if grep -q slow compose.yaml 2>/dev/null; then
	while [ ! -f go ]; do sleep 0.05; done
fi
if grep -q fail compose.yaml 2>/dev/null; then
	exit 3
fi
exit 0
`

// noComposeCLI is a docker command line without the Compose plugin.
const noComposeCLI = `#!/bin/sh
echo "docker: 'compose' is not a docker command." >&2
exit 1
`

// writeScript writes an executable script and returns its path.
func writeScript(t *testing.T, content string) string {
	t.Helper()

	path := filepath.Join(t.TempDir(), "docker")
	require.NoError(t, os.WriteFile(path, []byte(content), 0o700)) // #nosec G306 -- a test script must be executable

	return path
}

// commandAgent starts an agent that runs the given docker stand-in and
// keeps projects in a directory of its own, which it returns.
func commandAgent(t *testing.T, cli string) (session *tunnel.Session, projectsDir string) {
	t.Helper()

	// The shell reports the real path; on macOS the temporary directory
	// is behind a link.
	base, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)

	projectsDir = filepath.Join(base, "projects")
	kaze := newFakeKaze(t)

	startAgentWith(t, kaze, fakeDaemon(t, ""), []Option{WithDockerCLI(cli)}, func(cfg *Config) {
		cfg.ProjectsDir = projectsDir
	})

	return kaze.nextSession(), projectsDir
}

// commandResult is what came back on a command stream.
type commandResult struct {
	stdout string
	stderr string
	code   int32
	// isInstalled is true when the agent said the files were written.
	isInstalled bool
}

// sendCommand opens a command stream, sends the files and reads until the
// exit frame.
func sendCommand(t *testing.T, session *tunnel.Session, header tunnel.CommandHeader, files ...string) commandResult {
	t.Helper()

	conn := openCommand(t, session, header, files...)

	return readResult(t, conn)
}

// openCommand opens a command stream and sends the files, one for each
// entry of header.Files.
func openCommand(t *testing.T, session *tunnel.Session, header tunnel.CommandHeader, files ...string) net.Conn {
	t.Helper()

	require.Len(t, files, len(header.Files))

	for i, content := range files {
		header.Files[i].Size = int64(len(content))
	}

	conn, err := session.Open(t.Context(), tunnel.StreamCommand, header)
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })

	for _, content := range files {
		_, err := conn.Write([]byte(content))
		require.NoError(t, err)
	}

	return conn
}

func readResult(t *testing.T, conn net.Conn) commandResult {
	t.Helper()

	require.NoError(t, conn.SetReadDeadline(time.Now().Add(waitFor)))

	var stdout, stderr strings.Builder

	isInstalled := false

	for {
		output, err := tunnel.ReadOutput(conn, nil)
		require.NoError(t, err, "stdout so far: %q, stderr so far: %q", stdout.String(), stderr.String())

		switch output.Kind {
		case tunnel.OutputStdout:
			stdout.Write(output.Data)
		case tunnel.OutputStderr:
			stderr.Write(output.Data)
		case tunnel.OutputInstalled:
			require.Empty(t, stdout.String()+stderr.String(), "the files are written before Compose runs")

			isInstalled = true
		case tunnel.OutputExit:
			return commandResult{stdout: stdout.String(), stderr: stderr.String(), code: output.Code, isInstalled: isInstalled}
		}
	}
}

func composeFiles(withEnv bool) []tunnel.CommandFile {
	files := []tunnel.CommandFile{{Name: tunnel.FileCompose}}
	if withEnv {
		files = append(files, tunnel.CommandFile{Name: tunnel.FileEnv})
	}

	return files
}

func TestAgent_Command_Up(t *testing.T) {
	t.Setenv("KAZE_TEST_LEAK", "from the agent's environment")

	session, projectsDir := commandAgent(t, writeScript(t, fakeDockerCLI))

	result := sendCommand(t, session,
		tunnel.CommandHeader{Name: tunnel.CommandComposeUp, Project: "shop", Files: composeFiles(true)},
		"services: {web: {image: nginx}}", "TAG=1")

	assert.Equal(t, int32(0), result.code)
	assert.Contains(t, result.stdout, "args: compose --project-name shop --file compose.yaml up --detach --remove-orphans")
	assert.Contains(t, result.stdout, "dir: "+filepath.Join(projectsDir, "shop"))
	assert.Contains(t, result.stdout, "compose: services: {web: {image: nginx}}")
	assert.Contains(t, result.stdout, "env: TAG=1")
	assert.Contains(t, result.stdout, "docker_host: tcp://")
	// Compose reads its environment before .env: the agent's own must not
	// reach it.
	assert.Contains(t, result.stdout, "leak: \n")
	assert.Equal(t, "progress\n", result.stderr)

	// The files stay, for the owner only.
	info, err := os.Stat(filepath.Join(projectsDir, "shop", tunnel.FileEnv))
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), info.Mode().Perm())

	// A version without .env takes the old one away.
	result = sendCommand(t, session,
		tunnel.CommandHeader{Name: tunnel.CommandComposeUp, Project: "shop", Files: composeFiles(false)},
		"services: {}")
	assert.Equal(t, int32(0), result.code)
	assert.NotContains(t, result.stdout, "env: ")
	assert.NoFileExists(t, filepath.Join(projectsDir, "shop", tunnel.FileEnv))
}

func TestAgent_Command_ReportsTheExitCode(t *testing.T) {
	t.Parallel()

	session, _ := commandAgent(t, writeScript(t, fakeDockerCLI))

	result := sendCommand(t, session,
		tunnel.CommandHeader{Name: tunnel.CommandComposePull, Project: "shop", Files: composeFiles(false)},
		"fail")

	assert.Equal(t, int32(3), result.code)
	assert.Contains(t, result.stdout, "args: compose --project-name shop --file compose.yaml pull")
	assert.True(t, result.isInstalled, "Compose failed, but the files were written")
}

func TestAgent_Command_SaysWhenTheFilesCannotBeWritten(t *testing.T) {
	t.Parallel()

	session, projectsDir := commandAgent(t, writeScript(t, fakeDockerCLI))

	// A file where the project's folder should be.
	require.NoError(t, os.MkdirAll(projectsDir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(projectsDir, "shop"), nil, 0o600))

	result := sendCommand(t, session,
		tunnel.CommandHeader{Name: tunnel.CommandComposeUp, Project: "shop", Files: composeFiles(false)},
		"services: {}")

	assert.Equal(t, int32(-1), result.code)
	assert.False(t, result.isInstalled)
	assert.Contains(t, result.stderr, "files could not be written")
}

func TestAgent_Command_Restart(t *testing.T) {
	t.Parallel()

	session, _ := commandAgent(t, writeScript(t, fakeDockerCLI))

	result := sendCommand(t, session,
		tunnel.CommandHeader{Name: tunnel.CommandComposeRestart, Project: "shop", Files: composeFiles(false)},
		"services: {}")

	assert.Equal(t, int32(0), result.code)
	assert.Contains(t, result.stdout, "args: compose --project-name shop --file compose.yaml restart")
}

func TestAgent_Command_DownRemovesOnlyKazesFiles(t *testing.T) {
	t.Parallel()

	session, projectsDir := commandAgent(t, writeScript(t, fakeDockerCLI))

	sendCommand(t, session,
		tunnel.CommandHeader{Name: tunnel.CommandComposeUp, Project: "shop", Files: composeFiles(true)},
		"services: {}", "A=1")

	// Data of a bind mount with a relative path.
	data := filepath.Join(projectsDir, "shop", "data")
	require.NoError(t, os.MkdirAll(data, 0o700))

	result := sendCommand(t, session, tunnel.CommandHeader{
		Name: tunnel.CommandComposeDown, Project: "shop", RemoveVolumes: true, RemoveFiles: true,
	})

	assert.Equal(t, int32(0), result.code)
	assert.Contains(t, result.stdout, "args: compose --project-name shop down --remove-orphans --volumes")
	// Down does not read the project's Compose file.
	assert.Contains(t, result.stdout, "dir: "+projectsDir+"\n")
	assert.NotContains(t, result.stdout, "compose: ")

	assert.NoFileExists(t, filepath.Join(projectsDir, "shop", tunnel.FileCompose))
	assert.NoFileExists(t, filepath.Join(projectsDir, "shop", tunnel.FileEnv))
	assert.DirExists(t, data)

	// Without other content the directory goes as well.
	sendCommand(t, session,
		tunnel.CommandHeader{Name: tunnel.CommandComposeUp, Project: "blog", Files: composeFiles(false)},
		"services: {}")
	sendCommand(t, session, tunnel.CommandHeader{Name: tunnel.CommandComposeDown, Project: "blog", RemoveFiles: true})
	assert.NoDirExists(t, filepath.Join(projectsDir, "blog"))
}

func TestAgent_Command_UsesTheLoginsForOneCommand(t *testing.T) {
	t.Parallel()

	session, _ := commandAgent(t, writeScript(t, fakeDockerCLI))

	header := tunnel.CommandHeader{
		Name: tunnel.CommandComposePull, Project: "shop", Files: composeFiles(false),
		Logins: []tunnel.RegistryLogin{
			{Host: "ghcr.io", Username: "ann", Password: "s3cret"},
			{Host: "docker.io", Username: "bob", Password: "hub"},
		},
	}

	result := sendCommand(t, session, header, "services: {}")
	require.Equal(t, int32(0), result.code)

	ghcr := base64.StdEncoding.EncodeToString([]byte("ann:s3cret"))
	hub := base64.StdEncoding.EncodeToString([]byte("bob:hub"))

	assert.Contains(t, result.stdout, `"ghcr.io":{"auth":"`+ghcr+`"}`)
	assert.Contains(t, result.stdout, `"https://index.docker.io/v1/":{"auth":"`+hub+`"}`)

	// The logins are gone once the command is.
	_, configDir, isFound := strings.Cut(result.stdout, "config_dir: ")
	require.True(t, isFound)
	assert.NoDirExists(t, strings.TrimSpace(strings.SplitN(configDir, "\n", 2)[0]))
}

func TestAgent_Command_OneAtATimePerProject(t *testing.T) {
	t.Parallel()

	session, projectsDir := commandAgent(t, writeScript(t, fakeDockerCLI))

	slow := openCommand(t, session,
		tunnel.CommandHeader{Name: tunnel.CommandComposeUp, Project: "shop", Files: composeFiles(false)},
		"slow")

	// The agent has accepted the first command once its files are there.
	require.Eventually(t, func() bool {
		_, err := os.Stat(filepath.Join(projectsDir, "shop", tunnel.FileCompose))

		return err == nil
	}, waitFor, 10*time.Millisecond)

	_, err := session.Open(t.Context(), tunnel.StreamCommand, tunnel.CommandHeader{
		Name: tunnel.CommandComposeDown, Project: "shop",
	})

	refused, isRefused := errors.AsType[*tunnel.RefusedError](err)
	require.True(t, isRefused, "got %v", err)
	assert.Contains(t, refused.Reason, "Another command is running for project shop")

	// Another project is not held up.
	other := sendCommand(t, session, tunnel.CommandHeader{Name: tunnel.CommandComposeDown, Project: "blog"})
	assert.Equal(t, int32(0), other.code)

	require.NoError(t, os.WriteFile(filepath.Join(projectsDir, "shop", "go"), nil, 0o600))
	assert.Equal(t, int32(0), readResult(t, slow).code)

	// And the project is free again.
	again := sendCommand(t, session, tunnel.CommandHeader{Name: tunnel.CommandComposeDown, Project: "shop"})
	assert.Equal(t, int32(0), again.code)
}

func TestAgent_Command_KeepsRunningWhenKazeLeaves(t *testing.T) {
	t.Parallel()

	session, projectsDir := commandAgent(t, writeScript(t, fakeDockerCLI))

	slow := openCommand(t, session,
		tunnel.CommandHeader{Name: tunnel.CommandComposeUp, Project: "shop", Files: composeFiles(false)},
		"slow")

	require.Eventually(t, func() bool {
		_, err := os.Stat(filepath.Join(projectsDir, "shop", tunnel.FileCompose))

		return err == nil
	}, waitFor, 10*time.Millisecond)

	require.NoError(t, slow.Close())

	// Still running: the project is still taken.
	_, err := session.Open(t.Context(), tunnel.StreamCommand, tunnel.CommandHeader{
		Name: tunnel.CommandComposeDown, Project: "shop",
	})

	_, isRefused := errors.AsType[*tunnel.RefusedError](err)
	require.True(t, isRefused, "got %v", err)

	require.NoError(t, os.WriteFile(filepath.Join(projectsDir, "shop", "go"), nil, 0o600))

	require.Eventually(t, func() bool {
		conn, err := session.Open(t.Context(), tunnel.StreamCommand, tunnel.CommandHeader{
			Name: tunnel.CommandComposeDown, Project: "shop",
		})
		if err != nil {
			return false
		}

		_ = conn.Close()

		return true
	}, waitFor, 20*time.Millisecond)
}

func TestAgent_Command_KeepsRunningWhenTheConnectionIsLost(t *testing.T) {
	t.Parallel()

	// The stand-in says when it was interrupted, which must not happen.
	cli := writeScript(t, `#!/bin/sh
if [ "$1 $2" = "compose version" ]; then echo v2; exit 0; fi
trap 'touch interrupted; exit 130' INT TERM
touch started
while [ ! -f go ]; do sleep 0.05; done
touch finished
`)

	base, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)

	projectsDir := filepath.Join(base, "projects")
	kaze := newFakeKaze(t)

	startAgentWith(t, kaze, fakeDaemon(t, ""), []Option{WithDockerCLI(cli)}, func(cfg *Config) {
		cfg.ProjectsDir = projectsDir
	})

	session := kaze.nextSession()
	dir := filepath.Join(projectsDir, "shop")

	exists := func(name string) bool {
		_, err := os.Stat(filepath.Join(dir, name))

		return err == nil
	}

	openCommand(t, session,
		tunnel.CommandHeader{Name: tunnel.CommandComposeUp, Project: "shop", Files: composeFiles(false)},
		"services: {}")

	require.Eventually(t, func() bool { return exists("started") }, waitFor, 10*time.Millisecond)

	// The connection is lost in the middle of `up`: a network break, or
	// Kaze restarts.
	require.NoError(t, session.Close())

	// The agent connects again at once. It does not wait for the command.
	reconnected := kaze.nextSession()

	// And the command goes on: stopping it halfway would leave the project
	// half changed.
	time.Sleep(300 * time.Millisecond)
	require.False(t, exists("interrupted"), "the command was interrupted when the connection was lost")
	require.False(t, exists("finished"))

	// The project is still taken, also for the new connection.
	_, err = reconnected.Open(t.Context(), tunnel.StreamCommand, tunnel.CommandHeader{
		Name: tunnel.CommandComposeDown, Project: "shop",
	})

	_, isRefused := errors.AsType[*tunnel.RefusedError](err)
	require.True(t, isRefused, "got %v", err)

	require.NoError(t, os.WriteFile(filepath.Join(dir, "go"), nil, 0o600))
	require.Eventually(t, func() bool { return exists("finished") }, waitFor, 10*time.Millisecond)
	assert.False(t, exists("interrupted"))

	// Once it has ended the project is free again.
	require.Eventually(t, func() bool {
		conn, err := reconnected.Open(t.Context(), tunnel.StreamCommand, tunnel.CommandHeader{
			Name: tunnel.CommandComposeDown, Project: "shop",
		})
		if err != nil {
			return false
		}

		_ = conn.Close()

		return true
	}, waitFor, 20*time.Millisecond)
}

func TestAgent_Command_StoppingTheAgentInterruptsIt(t *testing.T) {
	t.Parallel()

	cli := writeScript(t, `#!/bin/sh
if [ "$1 $2" = "compose version" ]; then echo v2; exit 0; fi
trap 'touch interrupted; exit 130' INT TERM
touch started
while :; do sleep 0.05; done
`)

	base, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)

	projectsDir := filepath.Join(base, "projects")
	kaze := newFakeKaze(t)

	_, stop := startAgentWith(t, kaze, fakeDaemon(t, ""), []Option{WithDockerCLI(cli)}, func(cfg *Config) {
		cfg.ProjectsDir = projectsDir
	})

	dir := filepath.Join(projectsDir, "shop")

	openCommand(t, kaze.nextSession(),
		tunnel.CommandHeader{Name: tunnel.CommandComposeUp, Project: "shop", Files: composeFiles(false)},
		"services: {}")

	require.Eventually(t, func() bool {
		_, err := os.Stat(filepath.Join(dir, "started"))

		return err == nil
	}, waitFor, 10*time.Millisecond)

	// Stopping the agent is the one thing that ends a command early, and
	// the agent waits until it is gone.
	require.NoError(t, stop())

	_, err = os.Stat(filepath.Join(dir, "interrupted"))
	require.NoError(t, err, "the command was not told to stop")
}

func TestAgent_Command_Refusals(t *testing.T) {
	t.Parallel()

	session, _ := commandAgent(t, writeScript(t, fakeDockerCLI))

	tests := []struct {
		name     string
		header   any
		expected string
	}{
		{name: "not a header", header: []int{1}, expected: "not one this agent understands"},
		{name: "unknown command", header: tunnel.CommandHeader{Name: "rm", Project: "shop"}, expected: `unknown command "rm"`},
		{name: "bad project", header: tunnel.CommandHeader{Name: tunnel.CommandComposeDown, Project: "../x"}, expected: "not a valid Compose project name"},
		{name: "no compose file", header: tunnel.CommandHeader{Name: tunnel.CommandComposeUp, Project: "x"}, expected: "needs the Compose file"},
	}

	for _, test := range tests {
		_, err := session.Open(t.Context(), tunnel.StreamCommand, test.header)

		refused, isRefused := errors.AsType[*tunnel.RefusedError](err)
		require.True(t, isRefused, "%s: got %v", test.name, err)
		assert.Contains(t, refused.Reason, test.expected, test.name)
	}
}

func TestAgent_Command_RefusesWithoutCompose(t *testing.T) {
	t.Parallel()

	session, _ := commandAgent(t, writeScript(t, noComposeCLI))

	_, err := session.Open(t.Context(), tunnel.StreamCommand, tunnel.CommandHeader{
		Name: tunnel.CommandComposeDown, Project: "shop",
	})

	refused, isRefused := errors.AsType[*tunnel.RefusedError](err)
	require.True(t, isRefused, "got %v", err)
	assert.Contains(t, refused.Reason, "Docker Compose is not installed on this server")
}

func TestConfig_ProjectsDir(t *testing.T) {
	t.Parallel()

	assert.Equal(t, DefaultProjectsDir, Config{}.projectsDir())
	assert.Equal(t, "/srv/kaze", Config{ProjectsDir: "/srv/kaze/"}.projectsDir())

	cfg := Config{ServerURL: "https://kaze.example.com", ServerID: [16]byte{1}, Credential: "c", ProjectsDir: "relative"}
	require.ErrorIs(t, cfg.validate(), ErrInvalidConfig)
}
