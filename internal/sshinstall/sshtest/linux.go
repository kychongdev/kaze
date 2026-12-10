package sshtest

import (
	"os"
	"path/filepath"
	"testing"
)

// Linux describes the pretend Linux server behind a test SSH server.
type Linux struct {
	User         string
	Password     string
	SudoPassword string
	// SudoWithoutPassword lets sudo -n work.
	SudoWithoutPassword bool
	// UID is what id -u says; "0" is root.
	UID      string
	Arch     string
	Hostname string
	// HasDocker puts a docker command on the PATH; NoCompose makes its
	// compose plugin missing.
	HasDocker bool
	NoCompose bool
}

// Machine is a pretend Linux server: the options to start an SSH server
// for it, and where its commands write down what they did.
type Machine struct {
	Options Options
	// Root is a folder of the test the commands run in.
	Root string
	// Log is the file sudo, systemctl and a fake kaze binary append to.
	Log string
}

// NewLinux makes stand-ins for uname, id, sudo, systemctl and docker, which
// answer as the description says, in a folder of the test. Everything
// else is the real command of this machine.
func NewLinux(t *testing.T, linux Linux) Machine {
	t.Helper()

	root := t.TempDir()
	stubs := filepath.Join(root, "stubs")
	tmp := filepath.Join(root, "tmp")
	log := filepath.Join(root, "log")

	for _, dir := range []string{stubs, tmp} {
		if err := os.MkdirAll(dir, 0o750); err != nil {
			t.Fatalf("making %s: %v", dir, err)
		}
	}

	scripts := map[string]string{
		"uname": `case "$1" in
-s) echo Linux ;;
-m) echo "$FAKE_ARCH" ;;
-n) echo "$FAKE_HOST" ;;
esac`,
		"id": `echo "$FAKE_UID"`,
		"sudo": `echo "sudo $*" >> "$FAKE_LOG"
if [ "$1" = "-S" ]; then
  shift 3
  IFS= read -r password
  [ -n "$FAKE_SUDO_PASSWORD" ] && [ "$password" = "$FAKE_SUDO_PASSWORD" ] || { echo "Sorry, try again." >&2; exit 1; }
elif [ "$1" = "-n" ]; then
  shift
  [ -n "$FAKE_SUDO_NOPASS" ] || { echo "sudo: a password is required" >&2; exit 1; }
fi
[ "$1" = "--" ] && shift
exec "$@"`,
		"systemctl": `echo "systemctl $*" >> "$FAKE_LOG"`,
	}

	if linux.HasDocker {
		scripts["docker"] = `[ "$1" = compose ] && [ -n "$FAKE_NO_COMPOSE" ] && exit 1
exit 0`
	}

	if !hasCommand("sha256sum") {
		scripts["sha256sum"] = `exec shasum -a 256 "$@"`
	}

	for name, body := range scripts {
		WriteScript(t, filepath.Join(stubs, name), body)
	}

	return Machine{
		Root: root,
		Log:  log,
		Options: Options{
			User:     linux.User,
			Password: linux.Password,
			Dir:      root,
			Env: []string{
				"PATH=" + stubs + ":/usr/bin:/bin",
				"HOME=" + root,
				"TMPDIR=" + tmp,
				"FAKE_LOG=" + log,
				"FAKE_UID=" + linux.UID,
				"FAKE_ARCH=" + linux.Arch,
				"FAKE_HOST=" + linux.Hostname,
				"FAKE_SUDO_PASSWORD=" + linux.SudoPassword,
				"FAKE_SUDO_NOPASS=" + flag(linux.SudoWithoutPassword),
				"FAKE_NO_COMPOSE=" + flag(linux.NoCompose),
			},
		},
	}
}

// FakeKaze is the body of a kaze binary for a pretend server: it writes
// down how it was run, the enrollment token included, to the machine's
// log.
const FakeKaze = `echo "kaze $* token=$KAZE_ENROLL_TOKEN" >> "$FAKE_LOG"`

// WriteScript writes an executable shell script.
func WriteScript(t *testing.T, path, body string) {
	t.Helper()

	// #nosec G306 -- a script must be executable.
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body+"\n"), 0o700); err != nil {
		t.Fatalf("writing %s: %v", path, err)
	}
}

func hasCommand(name string) bool {
	for _, dir := range []string{"/usr/bin", "/bin"} {
		if _, err := os.Stat(filepath.Join(dir, name)); err == nil {
			return true
		}
	}

	return false
}

func flag(isSet bool) string {
	if isSet {
		return "1"
	}

	return ""
}
