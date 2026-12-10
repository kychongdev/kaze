package sshinstall

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/crypto/ssh"

	"github.com/kychongdev/kaze/internal/fleet"
	"github.com/kychongdev/kaze/internal/sshinstall/sshtest"
	"github.com/kychongdev/kaze/internal/upgrade"
)

const (
	testUser     = "deploy"
	testPassword = "login-password"
	testSudo     = "sudo-password"
	testToken    = "enroll-token-secret"
	testVersion  = "1.2.3"
	testKazeURL  = "https://kaze.test"
)

// machineOptions says what the pretend server is like.
type machineOptions struct {
	uid          string
	arch         string
	hostname     string
	hasDocker    bool
	noCompose    bool
	sudoPassword string
	sudoNoPass   bool
	hasAgent     bool
}

func linuxServer() machineOptions {
	return machineOptions{uid: "1000", arch: "x86_64", hostname: "web-1", hasDocker: true, sudoPassword: testSudo}
}

// rig is a pretend server behind the test SSH server, and a Service that
// installs on it.
type rig struct {
	server  *sshtest.Server
	layout  Layout
	logPath string
	source  string
	fleet   *fakeFleet
	service *Service
	steps   []Progress
}

func newRig(t *testing.T, options machineOptions, sshOptions ...func(*sshtest.Options)) *rig {
	t.Helper()

	root := t.TempDir()
	stubs := filepath.Join(root, "stubs")
	logPath := filepath.Join(root, "log")
	tmp := filepath.Join(root, "tmp")

	for _, dir := range []string{stubs, tmp, filepath.Join(root, "bin"), filepath.Join(root, "etc")} {
		require.NoError(t, os.MkdirAll(dir, 0o750))
	}

	writeScript(t, stubs, "uname", `case "$1" in
-s) echo Linux ;;
-m) echo "$FAKE_ARCH" ;;
-n) echo "$FAKE_HOST" ;;
esac`)
	writeScript(t, stubs, "id", `echo "$FAKE_UID"`)
	writeScript(t, stubs, "sudo", `echo "sudo $*" >> "$FAKE_LOG"
if [ "$1" = "-S" ]; then
  shift 3
  IFS= read -r password
  [ -n "$FAKE_SUDO_PASSWORD" ] && [ "$password" = "$FAKE_SUDO_PASSWORD" ] || { echo "Sorry, try again." >&2; exit 1; }
elif [ "$1" = "-n" ]; then
  shift
  [ -n "$FAKE_SUDO_NOPASS" ] || { echo "sudo: a password is required" >&2; exit 1; }
fi
[ "$1" = "--" ] && shift
exec "$@"`)
	writeScript(t, stubs, "systemctl", `echo "systemctl $*" >> "$FAKE_LOG"`)

	if options.hasDocker {
		writeScript(t, stubs, "docker", `[ "$1" = compose ] && [ -n "$FAKE_NO_COMPOSE" ] && exit 1
exit 0`)
	}

	if !hasCommand("sha256sum") {
		writeScript(t, stubs, "sha256sum", `exec shasum -a 256 "$@"`)
	}

	layout := Layout{
		BinaryPath: filepath.Join(root, "bin", "kaze"),
		ConfigPath: filepath.Join(root, "etc", "agent.json"),
		Service:    "kaze-agent",
	}

	if options.hasAgent {
		require.NoError(t, os.WriteFile(layout.ConfigPath, []byte("{}"), 0o600))
	}

	// The agent binary Kaze hands out: it writes down how it was run.
	source := filepath.Join(root, "kaze-linux-amd64")
	require.NoError(t, os.WriteFile(source, []byte(`#!/bin/sh
echo "kaze $* token=$KAZE_ENROLL_TOKEN" >> "$FAKE_LOG"
`), 0o700)) // #nosec G306 -- it must run

	sshOpts := sshtest.Options{
		User:     testUser,
		Password: testPassword,
		Dir:      root,
		Env: []string{
			"PATH=" + stubs + ":/usr/bin:/bin",
			"HOME=" + root,
			"TMPDIR=" + tmp,
			"FAKE_LOG=" + logPath,
			"FAKE_UID=" + options.uid,
			"FAKE_ARCH=" + options.arch,
			"FAKE_HOST=" + options.hostname,
			"FAKE_SUDO_PASSWORD=" + options.sudoPassword,
			"FAKE_SUDO_NOPASS=" + map[bool]string{true: "1"}[options.sudoNoPass],
			"FAKE_NO_COMPOSE=" + map[bool]string{true: "1"}[options.noCompose],
		},
	}
	for _, change := range sshOptions {
		change(&sshOpts)
	}

	server := sshtest.Start(t, sshOpts)

	fake := &fakeFleet{connected: true}
	binaries := fakeBinaries{path: source, sha256: fileSHA256(t, source)}

	return &rig{
		server:  server,
		layout:  layout,
		logPath: logPath,
		source:  source,
		fleet:   fake,
		service: New(testKazeURL, binaries, fake, fake, slog.New(slog.DiscardHandler),
			WithLayout(layout), WithWait(2*time.Second, 10*time.Millisecond)),
	}
}

func (r *rig) access() Access {
	return Access{
		Target:      Target{Host: r.server.Host, Port: r.server.Port},
		Login:       Login{User: testUser, Password: testPassword, SudoPassword: testSudo},
		Fingerprint: r.server.Fingerprint,
	}
}

func (r *rig) install(t *testing.T, access Access) (fleet.Server, error) {
	t.Helper()

	return r.service.Install(t.Context(), InstallParams{
		Access: access, GroupID: uuid.New(), ServerName: "web-1",
	}, r.record)
}

func (r *rig) record(progress Progress) {
	r.steps = append(r.steps, progress)
}

func (r *rig) log(t *testing.T) string {
	t.Helper()

	data, err := os.ReadFile(r.logPath)
	if errors.Is(err, os.ErrNotExist) {
		return ""
	}

	require.NoError(t, err)

	return string(data)
}

func writeScript(t *testing.T, dir, name, body string) {
	t.Helper()
	require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"+body+"\n"), 0o700)) // #nosec G306 -- it must run
}

func hasCommand(name string) bool {
	for _, dir := range []string{"/usr/bin", "/bin"} {
		if _, err := os.Stat(filepath.Join(dir, name)); err == nil {
			return true
		}
	}

	return false
}

func fileSHA256(t *testing.T, path string) string {
	t.Helper()

	data, err := os.ReadFile(path) // #nosec G304 -- a file this test wrote
	require.NoError(t, err)

	sum := sha256.Sum256(data)

	return hex.EncodeToString(sum[:])
}

func kindOf(err error) Kind {
	if own, ok := errors.AsType[*Error](err); ok {
		return own.Kind
	}

	return 0
}

type fakeBinaries struct {
	path   string
	sha256 string
}

func (b fakeBinaries) Version() string { return testVersion }

func (b fakeBinaries) Binary(goos, goarch string) (upgrade.Binary, error) {
	if goos != "linux" || goarch != "amd64" {
		return upgrade.Binary{}, upgrade.ErrNoBinary
	}

	return upgrade.Binary{OS: goos, Arch: goarch, Path: b.path, SHA256: b.sha256}, nil
}

type fakeFleet struct {
	mu        sync.Mutex
	tokens    []fleet.TokenParams
	connected bool
	server    fleet.Server
}

func (f *fakeFleet) NewEnrollmentToken(_ context.Context, params fleet.TokenParams) (fleet.EnrollmentToken, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	if params.ServerName == "taken" {
		return fleet.EnrollmentToken{}, fleet.ErrNameTaken
	}

	f.tokens = append(f.tokens, params)
	f.server = fleet.Server{ID: uuid.New(), GroupID: params.GroupID, Name: params.ServerName, AgentVersion: testVersion}

	return fleet.EnrollmentToken{Token: testToken, ServerName: params.ServerName}, nil
}

func (f *fakeFleet) ServerByName(_ context.Context, name string) (fleet.Server, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	if f.server.Name != name {
		return fleet.Server{}, fleet.ErrServerNotFound
	}

	return f.server, nil
}

func (f *fakeFleet) GetServer(_ context.Context, id uuid.UUID) (fleet.Server, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	if f.server.ID != id {
		return fleet.Server{}, fleet.ErrServerNotFound
	}

	return f.server, nil
}

func (f *fakeFleet) Protocol(uuid.UUID) (int, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()

	return 2, f.connected
}

func TestReadHostKey(t *testing.T) {
	t.Parallel()

	r := newRig(t, linuxServer())

	key, err := ReadHostKey(t.Context(), Target{Host: r.server.Host, Port: r.server.Port})
	require.NoError(t, err)
	assert.Equal(t, r.server.Fingerprint, key.Fingerprint)
	assert.Equal(t, ssh.KeyAlgoED25519, key.Algorithm)
	assert.Empty(t, r.server.Commands(), "reading the key logs in to nothing")
}

func TestReadHostKey_Unreachable(t *testing.T) {
	t.Parallel()

	_, err := ReadHostKey(t.Context(), Target{Host: "127.0.0.1", Port: 1})
	assert.Equal(t, KindUnreachable, kindOf(err))
}

func TestInstall_WithSudo(t *testing.T) {
	t.Parallel()

	r := newRig(t, linuxServer())

	server, err := r.install(t, r.access())
	require.NoError(t, err)
	assert.Equal(t, "web-1", server.Name)

	installed, err := os.ReadFile(r.layout.BinaryPath)
	require.NoError(t, err)

	source, err := os.ReadFile(r.source)
	require.NoError(t, err)
	assert.Equal(t, source, installed, "the binary is in place")

	info, err := os.Stat(r.layout.BinaryPath)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o755), info.Mode().Perm())

	log := r.log(t)
	assert.Contains(t, log, "kaze agent enroll --server "+testKazeURL+" --config "+r.layout.ConfigPath+" token="+testToken)
	assert.Contains(t, log, "kaze agent install --config "+r.layout.ConfigPath+" token=\n")
	assert.Contains(t, log, "sudo -S -p  -- sh -c")

	// Secrets go over stdin, never on a command line.
	for _, command := range r.server.Commands() {
		assert.NotContains(t, command, testToken)
		assert.NotContains(t, command, testSudo)
		assert.NotContains(t, command, testPassword)
	}

	var started []Step

	for _, step := range r.steps {
		if step.IsDone {
			started = append(started, step.Step)
		}
	}

	assert.Equal(t, []Step{StepConnect, StepCheck, StepCopy, StepEnroll, StepStart, StepWait}, started)
	assert.Len(t, r.fleet.tokens, 1)
}

func TestInstall_AsRootWithKey(t *testing.T) {
	t.Parallel()

	public, private, err := ed25519.GenerateKey(rand.Reader)
	require.NoError(t, err)

	sshPublic, err := ssh.NewPublicKey(public)
	require.NoError(t, err)

	block, err := ssh.MarshalPrivateKeyWithPassphrase(private, "", []byte("phrase"))
	require.NoError(t, err)

	options := linuxServer()
	options.uid = "0"

	r := newRig(t, options, func(o *sshtest.Options) {
		o.Password = ""
		o.AuthorizedKey = sshPublic
	})

	access := r.access()
	access.Login = Login{User: testUser, PrivateKey: pem.EncodeToMemory(block), Passphrase: []byte("phrase")}

	_, err = r.install(t, access)
	require.NoError(t, err)
	assert.NotContains(t, r.log(t), "sudo", "root needs no sudo")

	// Without the passphrase the key cannot be used.
	access.Login.Passphrase = nil
	_, err = r.install(t, access)
	assert.Equal(t, KindLogin, kindOf(err))
}

func TestInstall_Refused(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		options func(*machineOptions)
		access  func(Access) Access
		kind    Kind
		message string
	}{
		{
			name:    "another host key",
			access:  func(a Access) Access { a.Fingerprint = "SHA256:somethingelse"; return a },
			kind:    KindHostKey,
			message: "not the one that was confirmed",
		},
		{
			name:    "wrong password",
			access:  func(a Access) Access { a.Login.Password = "nope"; return a },
			kind:    KindLogin,
			message: "refused the login",
		},
		{
			name:    "no sudo",
			options: func(o *machineOptions) { o.sudoPassword = "" },
			kind:    KindMachine,
			message: "cannot become root",
		},
		{
			name:    "no Docker",
			options: func(o *machineOptions) { o.hasDocker = false },
			kind:    KindMachine,
			message: "Docker is not installed",
		},
		{
			name:    "no Compose plugin",
			options: func(o *machineOptions) { o.noCompose = true },
			kind:    KindMachine,
			message: "Compose plugin is not installed",
		},
		{
			name:    "an agent already",
			options: func(o *machineOptions) { o.hasAgent = true },
			kind:    KindMachine,
			message: "already has a Kaze agent",
		},
		{
			name:    "a processor without an agent",
			options: func(o *machineOptions) { o.arch = "riscv64" },
			kind:    KindMachine,
			message: "riscv64",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			options := linuxServer()
			if tt.options != nil {
				tt.options(&options)
			}

			r := newRig(t, options)
			access := r.access()

			if tt.access != nil {
				access = tt.access(access)
			}

			_, err := r.install(t, access)
			require.Error(t, err)
			assert.Equal(t, tt.kind, kindOf(err), err.Error())
			assert.Contains(t, err.Error(), tt.message)

			_, statErr := os.Stat(r.layout.BinaryPath)
			require.ErrorIs(t, statErr, os.ErrNotExist, "nothing was copied")
			assert.Empty(t, r.fleet.tokens, "no token was made")
		})
	}
}

func TestInstall_SudoWithoutPassword(t *testing.T) {
	t.Parallel()

	options := linuxServer()
	options.sudoPassword = ""
	options.sudoNoPass = true

	r := newRig(t, options)
	access := r.access()
	access.Login.SudoPassword = ""

	_, err := r.install(t, access)
	require.NoError(t, err)
	assert.Contains(t, r.log(t), "sudo -n -- sh -c")
}

func TestInstall_DamagedBinaryIsNotPutInPlace(t *testing.T) {
	t.Parallel()

	r := newRig(t, linuxServer())
	r.service.binaries = fakeBinaries{path: r.source, sha256: strings.Repeat("0", 64)}

	_, err := r.install(t, r.access())
	assert.Equal(t, KindFailed, kindOf(err))
	assert.Contains(t, err.Error(), "arrived damaged")

	matches, globErr := filepath.Glob(r.layout.BinaryPath + "*")
	require.NoError(t, globErr)
	assert.Empty(t, matches)
	assert.NotContains(t, r.log(t), "agent enroll")
}

func TestInstall_AgentThatDoesNotConnect(t *testing.T) {
	t.Parallel()

	r := newRig(t, linuxServer())
	r.fleet.connected = false

	_, err := r.install(t, r.access())
	assert.Equal(t, KindFailed, kindOf(err))
	assert.Contains(t, err.Error(), "did not connect")
	assert.Contains(t, err.Error(), testKazeURL)
}

func TestInstall_NameTakenStopsBeforeCopying(t *testing.T) {
	t.Parallel()

	r := newRig(t, linuxServer())

	_, err := r.service.Install(t.Context(), InstallParams{
		Access: r.access(), GroupID: uuid.New(), ServerName: "taken",
	}, r.record)
	require.ErrorIs(t, err, fleet.ErrNameTaken)

	_, statErr := os.Stat(r.layout.BinaryPath)
	assert.ErrorIs(t, statErr, os.ErrNotExist)
}

func TestRepair(t *testing.T) {
	t.Parallel()

	options := linuxServer()
	options.hasAgent = true

	r := newRig(t, options)
	r.fleet.server = fleet.Server{ID: uuid.New(), Name: "web-1", Hostname: "web-1", AgentVersion: testVersion}

	err := r.service.Repair(t.Context(), RepairParams{Access: r.access(), Server: r.fleet.server}, r.record)
	require.NoError(t, err)

	log := r.log(t)
	assert.Contains(t, log, "systemctl restart kaze-agent")
	assert.NotContains(t, log, "agent enroll", "the credential stays")

	_, err = os.Stat(r.layout.BinaryPath)
	require.NoError(t, err)
}

func TestRepair_Refused(t *testing.T) {
	t.Parallel()

	t.Run("another machine", func(t *testing.T) {
		t.Parallel()

		options := linuxServer()
		options.hasAgent = true

		r := newRig(t, options)
		server := fleet.Server{ID: uuid.New(), Name: "db", Hostname: "db-1"}

		err := r.service.Repair(t.Context(), RepairParams{Access: r.access(), Server: server}, r.record)
		assert.Equal(t, KindMachine, kindOf(err))
		assert.Contains(t, err.Error(), "This is web-1, not db-1")
	})

	t.Run("no agent there", func(t *testing.T) {
		t.Parallel()

		r := newRig(t, linuxServer())
		server := fleet.Server{ID: uuid.New(), Name: "web-1", Hostname: "web-1"}

		err := r.service.Repair(t.Context(), RepairParams{Access: r.access(), Server: server}, r.record)
		assert.Equal(t, KindMachine, kindOf(err))
		assert.Contains(t, err.Error(), "no agent config file")
	})
}

func TestQuote(t *testing.T) {
	t.Parallel()

	for _, value := range []string{"plain", "with space", "it's", `"$HOME" $(id) ; rm -rf /`, ""} {
		output, err := exec.CommandContext(t.Context(), "sh", "-c", "printf %s "+quote(value)).Output() // #nosec G204 -- the point of the test
		require.NoError(t, err)
		assert.Equal(t, value, string(output))
	}
}

func TestLimitedBuffer(t *testing.T) {
	t.Parallel()

	buffer := &limitedBuffer{limit: 4}
	n, err := io.WriteString(buffer, "abcdef")
	require.NoError(t, err)
	assert.Equal(t, 6, n)

	_, _ = io.WriteString(buffer, "gh")
	assert.Equal(t, "abcd", buffer.String())
}
