package agent

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/kychongdev/kaze/internal/tunnel"
)

const (
	// DefaultProjectsDir is where the agent keeps the files of Compose
	// projects, one directory per project.
	DefaultProjectsDir = "/var/lib/kaze/projects"

	// defaultDockerCLI is the Docker command line tool the agent runs.
	defaultDockerCLI = "docker"

	projectDirMode  = 0o700
	projectFileMode = 0o600

	// commandLimit is the longest a command may run. Pulling many large
	// images on a slow line takes a while; an hour is plenty.
	commandLimit = time.Hour
	// interruptGrace is how long a command gets to stop after it was
	// interrupted, before it is killed.
	interruptGrace = 30 * time.Second
	// probeLimit bounds `docker compose version`.
	probeLimit = 15 * time.Second

	// dockerHubAuthKey is the key Docker's config file uses for Docker Hub.
	dockerHubAuthKey = "https://index.docker.io/v1/"
	// dockerHubHost is how Kaze names Docker Hub.
	dockerHubHost = "docker.io"
	// cliPluginsDir is where the Docker CLI looks for plugins in its config
	// directory, among other places.
	cliPluginsDir = "cli-plugins"
)

// projectLocks makes sure only one command runs per project at a time: two
// would write the same files and fight over the same containers.
type projectLocks struct {
	mu      sync.Mutex
	running map[string]bool
}

// tryLock takes the lock of a project. It reports false when a command for
// the project is already running.
func (l *projectLocks) tryLock(project string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()

	if l.running[project] {
		return false
	}

	if l.running == nil {
		l.running = map[string]bool{}
	}

	l.running[project] = true

	return true
}

func (l *projectLocks) unlock(project string) {
	l.mu.Lock()
	defer l.mu.Unlock()

	delete(l.running, project)
}

// serveCommand runs one docker compose command for Kaze and sends back
// what it prints and its exit code.
//
// security: the command comes from a fixed list and the agent builds the
// arguments itself; nothing Kaze sends is run through a shell. A Compose
// file can still start any container, bind mounts of / included, which is
// why Kaze lets only users with compose.deploy send one.
//
// A command that started runs to its end whatever happens to Kaze: when
// Kaze stops listening, and also when the whole connection is lost.
// Stopping `docker compose up` halfway would leave the project half
// changed. Only stopping the agent interrupts it. So the command does not
// run on ctx, which ends with the connection, and this function does not
// wait for it once the connection is gone: the agent could not connect
// again until it returned.
func (a *Agent) serveCommand(ctx context.Context, stream *tunnel.Incoming) {
	var header tunnel.CommandHeader
	if err := json.Unmarshal(stream.Header, &header); err != nil {
		a.refuse(ctx, stream, "The command is not one this agent understands. Upgrade the agent.")

		return
	}

	if err := header.Validate(); err != nil {
		a.refuse(ctx, stream, strings.TrimPrefix(err.Error(), tunnel.ErrInvalidCommand.Error()+": ")+".")

		return
	}

	if !a.projectLocks.tryLock(header.Project) {
		a.refuse(ctx, stream, "Another command is running for project "+header.Project+
			" on this server. Try again when it is done.")

		return
	}

	if !a.gate.beginCommand() {
		a.projectLocks.unlock(header.Project)
		a.refuse(ctx, stream, "The agent is upgrading itself. Try again in a minute.")

		return
	}

	// The lock and the count are handed to the command once it starts.
	isStarted := false

	defer func() {
		if !isStarted {
			a.projectLocks.unlock(header.Project)
			a.gate.endCommand()
		}
	}()

	if err := a.probeCompose(ctx); err != nil {
		a.logger.WarnContext(ctx, "docker compose is not usable", slog.Any("error", err))
		a.refuse(ctx, stream, "Docker Compose is not installed on this server, or Docker is not running: "+
			"`docker compose version` failed. Install the Docker Compose plugin.")

		return
	}

	kaze, err := stream.Accept()
	if err != nil {
		a.logger.DebugContext(ctx, "accepting command stream", slog.Any("error", err))

		return
	}

	output := &outputWriter{conn: kaze}

	// Nothing has changed on the server yet: a connection lost while the
	// files arrive ends the command before it starts.
	files, err := readCommandFiles(kaze, header.Files)
	if err != nil {
		a.logger.WarnContext(ctx, "the files of a command did not arrive",
			slog.String("project", header.Project), slog.Any("error", err))
		output.stderr("kaze-agent: the files did not arrive. The agent's log says why.\n")
		_ = output.exit(-1)

		return
	}

	lifetime := a.lifetime
	if lifetime == nil {
		// Only when a test calls this without Run.
		lifetime = context.WithoutCancel(ctx)
	}

	done := make(chan struct{})
	isStarted = true

	a.commands.Go(func() {
		defer close(done)

		code := a.runCommand(lifetime, header, files, output)

		// Free the project before saying the command ended: whoever reads
		// the exit code may start the next command at once.
		a.projectLocks.unlock(header.Project)
		a.gate.endCommand()

		if err := output.exit(code); err != nil {
			a.logger.DebugContext(lifetime, "kaze left before the command ended", slog.Any("error", err))
		}

		a.logger.InfoContext(lifetime, "compose command finished",
			slog.String("command", string(header.Name)),
			slog.String("project", header.Project),
			slog.Int("exit_code", int(code)),
		)
	})

	select {
	case <-done:
	case <-ctx.Done():
		a.logger.InfoContext(ctx, "the connection ended while a compose command runs; it goes on",
			slog.String("command", string(header.Name)),
			slog.String("project", header.Project),
		)
	}
}

// runCommand writes the files and runs the command, until it ends or ctx
// does. Its own failures are reported to Kaze as output and exit code -1.
func (a *Agent) runCommand(ctx context.Context, header tunnel.CommandHeader, files map[string][]byte, output *outputWriter) int32 {
	fail := func(message string, err error) int32 {
		a.logger.WarnContext(ctx, message, slog.String("project", header.Project), slog.Any("error", err))
		output.stderr("kaze-agent: " + message + ". The agent's log says why.\n")

		return -1
	}

	projectDir := filepath.Join(a.projectsDir, header.Project)

	if header.Name != tunnel.CommandComposeDown {
		if err := writeProjectFiles(projectDir, files); err != nil {
			return fail("the project's files could not be written", err)
		}

		// Kaze makes this version of the project the current one only
		// once its files are on disk.
		output.installed()
	}

	env, cleanup, err := a.commandEnv(header.Logins)
	if err != nil {
		return fail("the registry logins could not be prepared", err)
	}
	defer cleanup()

	runCtx, cancel := context.WithTimeout(ctx, commandLimit)
	defer cancel()

	command := exec.CommandContext(runCtx, a.dockerCLI, composeArgs(header)...) // #nosec G204 -- fixed arguments; the project name was checked
	command.Env = env
	command.Stdout = output.stream(tunnel.OutputStdout)
	command.Stderr = output.stream(tunnel.OutputStderr)
	command.Dir = projectDir

	if header.Name == tunnel.CommandComposeDown {
		// Down goes by the project name. Run from a place without a
		// Compose file, so a broken file on the server cannot stop it.
		command.Dir = a.projectsDir
	}

	// docker runs Compose as a child process: the whole group is told to
	// stop, and killed when it does not.
	command.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	command.Cancel = func() error { return syscall.Kill(-command.Process.Pid, syscall.SIGINT) }
	command.WaitDelay = interruptGrace

	if err := os.MkdirAll(command.Dir, projectDirMode); err != nil {
		return fail("the projects directory could not be created", err)
	}

	code := exitCodeOf(command.Run())

	if code == 0 && header.Name == tunnel.CommandComposeDown && header.RemoveFiles {
		if err := removeProjectFiles(projectDir); err != nil {
			return fail("the project is down, but its files could not be removed", err)
		}
	}

	return code
}

// composeArgs builds the arguments of the docker command line for a
// command that passed Validate.
func composeArgs(header tunnel.CommandHeader) []string {
	args := []string{"compose", "--project-name", header.Project}

	switch header.Name {
	case tunnel.CommandComposeUp:
		args = append(args, "--file", tunnel.FileCompose, "up", "--detach", "--remove-orphans")
	case tunnel.CommandComposePull:
		args = append(args, "--file", tunnel.FileCompose, "pull")
	case tunnel.CommandComposeRestart:
		args = append(args, "--file", tunnel.FileCompose, "restart")
	case tunnel.CommandComposeDown:
		args = append(args, "down", "--remove-orphans")
		if header.RemoveVolumes {
			args = append(args, "--volumes")
		}
	}

	return args
}

// probeCompose checks that the docker command line and its Compose plugin
// are there.
func (a *Agent) probeCompose(ctx context.Context) error {
	probeCtx, cancel := context.WithTimeout(ctx, probeLimit)
	defer cancel()

	env, cleanup, err := a.commandEnv(nil)
	if err != nil {
		return err
	}
	defer cleanup()

	command := exec.CommandContext(probeCtx, a.dockerCLI, "compose", "version") // #nosec G204 -- fixed arguments
	command.Env = env

	if out, err := command.CombinedOutput(); err != nil {
		return fmt.Errorf("running docker compose version: %w: %s", err, strings.TrimSpace(string(out)))
	}

	return nil
}

// commandEnv returns the environment of a command. It is built from
// scratch: Compose reads variables from its environment before the .env
// file, so whatever the agent's own environment held would quietly change
// the project.
//
// With registry logins, Docker is given a config directory of its own
// that holds them, removed by cleanup. The server's own logins are not
// used for that command then.
func (a *Agent) commandEnv(logins []tunnel.RegistryLogin) (env []string, cleanup func(), err error) {
	home := os.Getenv("HOME")
	if home == "" {
		home = "/root"
	}

	ownConfig := os.Getenv("DOCKER_CONFIG")
	if ownConfig == "" {
		ownConfig = filepath.Join(home, ".docker")
	}

	env = []string{
		"PATH=" + shellPath,
		"HOME=" + home,
		"DOCKER_HOST=" + a.dockerNetwork + "://" + a.dockerAddress,
		// Plain output: it is shown in a browser, not a terminal.
		"COMPOSE_ANSI=never",
		"COMPOSE_PROGRESS=plain",
		"NO_COLOR=1",
	}

	if len(logins) == 0 {
		return append(env, "DOCKER_CONFIG="+ownConfig), func() {}, nil
	}

	configDir, err := writeDockerConfig(logins, ownConfig)
	if err != nil {
		return nil, nil, err
	}

	return append(env, "DOCKER_CONFIG="+configDir), func() { _ = os.RemoveAll(configDir) }, nil
}

// writeDockerConfig makes a Docker config directory that holds the logins.
// The Docker CLI also looks for plugins in its config directory, so the
// plugins of ownConfig are linked in: Compose may be installed there.
func writeDockerConfig(logins []tunnel.RegistryLogin, ownConfig string) (string, error) {
	auths := map[string]map[string]string{}

	for _, login := range logins {
		key := login.Host
		if key == dockerHubHost {
			key = dockerHubAuthKey
		}

		auths[key] = map[string]string{
			"auth": base64.StdEncoding.EncodeToString([]byte(login.Username + ":" + login.Password)),
		}
	}

	encoded, err := json.Marshal(map[string]any{"auths": auths})
	if err != nil {
		return "", fmt.Errorf("encoding docker config: %w", err)
	}

	// MkdirTemp makes the directory with mode 0700.
	dir, err := os.MkdirTemp("", "kaze-docker-config-")
	if err != nil {
		return "", fmt.Errorf("creating docker config directory: %w", err)
	}

	if err := os.WriteFile(filepath.Join(dir, "config.json"), encoded, projectFileMode); err != nil {
		_ = os.RemoveAll(dir)

		return "", fmt.Errorf("writing docker config: %w", err)
	}

	plugins := filepath.Join(ownConfig, cliPluginsDir)
	if _, err := os.Stat(plugins); err == nil { // #nosec G703 -- the agent's own Docker config directory, from its environment
		if err := os.Symlink(plugins, filepath.Join(dir, cliPluginsDir)); err != nil {
			_ = os.RemoveAll(dir)

			return "", fmt.Errorf("linking docker cli plugins: %w", err)
		}
	}

	return dir, nil
}

// readCommandFiles reads the bytes of the files listed in the header.
func readCommandFiles(r io.Reader, listed []tunnel.CommandFile) (map[string][]byte, error) {
	files := make(map[string][]byte, len(listed))

	for _, file := range listed {
		content := make([]byte, file.Size)
		if _, err := io.ReadFull(r, content); err != nil {
			return nil, fmt.Errorf("reading %s: %w", file.Name, err)
		}

		files[file.Name] = content
	}

	return files, nil
}

// writeProjectFiles writes the files of a project into its directory. A
// .env file that was not sent is removed, so the directory holds exactly
// what Kaze sent.
func writeProjectFiles(projectDir string, files map[string][]byte) error {
	if err := os.MkdirAll(projectDir, projectDirMode); err != nil {
		return fmt.Errorf("creating project directory: %w", err)
	}

	for _, name := range []string{tunnel.FileCompose, tunnel.FileEnv} {
		path := filepath.Join(projectDir, name)

		content, isSent := files[name]
		if !isSent {
			if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
				return fmt.Errorf("removing %s: %w", name, err)
			}

			continue
		}

		if err := writeFileAtomically(path, content); err != nil {
			return err
		}
	}

	return nil
}

// writeFileAtomically writes a file that only its owner can read, so that
// it never exists half-written.
func writeFileAtomically(path string, content []byte) error {
	temporary, err := os.CreateTemp(filepath.Dir(path), ".kaze-*")
	if err != nil {
		return fmt.Errorf("creating %s: %w", filepath.Base(path), err)
	}

	// After a successful rename there is nothing left to remove.
	defer func() { _ = os.Remove(temporary.Name()) }()

	if _, err := temporary.Write(content); err != nil {
		_ = temporary.Close()

		return fmt.Errorf("writing %s: %w", filepath.Base(path), err)
	}

	if err := temporary.Close(); err != nil {
		return fmt.Errorf("writing %s: %w", filepath.Base(path), err)
	}

	if err := os.Chmod(temporary.Name(), projectFileMode); err != nil {
		return fmt.Errorf("protecting %s: %w", filepath.Base(path), err)
	}

	if err := os.Rename(temporary.Name(), path); err != nil {
		return fmt.Errorf("replacing %s: %w", filepath.Base(path), err)
	}

	return nil
}

// removeProjectFiles removes the files Kaze wrote and then the directory,
// if nothing else is in it. Bind mounts with relative paths keep their
// data in the project directory, and that is never deleted here.
func removeProjectFiles(projectDir string) error {
	for _, name := range []string{tunnel.FileCompose, tunnel.FileEnv} {
		err := os.Remove(filepath.Join(projectDir, name))
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("removing %s: %w", name, err)
		}
	}

	// Fails, as it should, when the directory is not empty.
	_ = os.Remove(projectDir)

	return nil
}

// outputWriter sends a command's output to Kaze as output frames. Once a
// write fails Kaze is gone, and the rest of the output is dropped: the
// command still runs to its end.
type outputWriter struct {
	mu       sync.Mutex
	conn     io.Writer
	isBroken bool
}

// stream returns the writer for standard output or standard error.
func (o *outputWriter) stream(kind tunnel.OutputKind) io.Writer {
	return writerFunc(func(p []byte) (int, error) {
		o.write(kind, p)

		return len(p), nil
	})
}

func (o *outputWriter) stderr(text string) {
	o.write(tunnel.OutputStderr, []byte(text))
}

func (o *outputWriter) write(kind tunnel.OutputKind, p []byte) {
	o.mu.Lock()
	defer o.mu.Unlock()

	if o.isBroken {
		return
	}

	if err := tunnel.WriteOutput(o.conn, kind, p); err != nil {
		o.isBroken = true
	}
}

// installed says the command's files are written.
func (o *outputWriter) installed() {
	o.mu.Lock()
	defer o.mu.Unlock()

	if o.isBroken {
		return
	}

	if err := tunnel.WriteOutputInstalled(o.conn); err != nil {
		o.isBroken = true
	}
}

func (o *outputWriter) exit(code int32) error {
	o.mu.Lock()
	defer o.mu.Unlock()

	if o.isBroken {
		return errors.New("the stream to kaze is closed")
	}

	if err := tunnel.WriteOutputExit(o.conn, code); err != nil {
		return fmt.Errorf("sending exit code: %w", err)
	}

	return nil
}

// writerFunc turns a function into an io.Writer.
type writerFunc func(p []byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) {
	return f(p)
}
