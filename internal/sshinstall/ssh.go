// Package sshinstall installs, repairs and upgrades Kaze agents over SSH.
//
// SSH is used only to put the agent on a server. Everything else goes
// through the agent's own connection, as before. The login a user gives is
// used for one run and kept in memory only for that run: it is never
// stored, logged or written to the audit log. The server's host key is
// always checked against a fingerprint the user confirmed.
package sshinstall

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"
)

const (
	// dialTimeout is how long connecting and logging in may take.
	dialTimeout = 15 * time.Second

	// outputLimit is how much of a command's output is kept. Enough for
	// every answer Kaze reads, and for an error message.
	outputLimit = 64 << 10

	// clientVersion is what Kaze calls itself to the SSH server.
	clientVersion = "SSH-2.0-Kaze"
)

// Target is the SSH server to connect to.
type Target struct {
	Host string
	Port int
}

func (t Target) address() string {
	return net.JoinHostPort(t.Host, strconv.Itoa(t.Port))
}

// Login is how Kaze logs in. It holds secrets: never log it.
type Login struct {
	User string
	// Password logs in with a password. Either it or PrivateKey is set.
	Password string
	// PrivateKey is a private key in PEM or OpenSSH form.
	PrivateKey []byte
	// Passphrase unlocks PrivateKey when it is encrypted.
	Passphrase []byte
	// SudoPassword is given to sudo when User is not root. Empty means
	// sudo must work without one.
	SudoPassword string
}

// HostKey is a server's host key, as the user compares it.
type HostKey struct {
	// Algorithm is the key's type, such as ssh-ed25519.
	Algorithm string
	// Fingerprint is the SHA-256 fingerprint, "SHA256:…", as ssh-keygen -l
	// shows it.
	Fingerprint string
}

// errHostKeyRead stops a connection once the host key is known.
var errHostKeyRead = errors.New("sshinstall: host key read")

// ReadHostKey connects to a server without logging in and returns its host
// key, for the user to compare before anything is sent.
func ReadHostKey(ctx context.Context, target Target) (HostKey, error) {
	var found *HostKey

	config := &ssh.ClientConfig{
		User:          "kaze",
		ClientVersion: clientVersion,
		Timeout:       dialTimeout,
		HostKeyCallback: func(_ string, _ net.Addr, key ssh.PublicKey) error {
			found = &HostKey{Algorithm: key.Type(), Fingerprint: ssh.FingerprintSHA256(key)}

			return errHostKeyRead
		},
	}

	client, err := dial(ctx, target, config)
	if client != nil {
		_ = client.Close()
	}

	if found != nil {
		return *found, nil
	}

	if err == nil {
		err = errors.New("the server sent no host key")
	}

	return HostKey{}, err
}

// Conn is a logged-in SSH connection to one server.
type Conn struct {
	client *ssh.Client
	login  Login
	// isRoot is set once Inspect has found the login is root.
	isRoot bool
}

// Dial connects and logs in. The host key must have the given fingerprint:
// any other is refused before the login is sent.
func Dial(ctx context.Context, target Target, login Login, fingerprint string) (*Conn, error) {
	auth, err := authMethods(login)
	if err != nil {
		return nil, err
	}

	expected := strings.TrimSpace(fingerprint)
	if expected == "" {
		return nil, newError(KindHostKey, "The server's host key fingerprint is needed.")
	}

	var seen string

	config := &ssh.ClientConfig{
		User:          login.User,
		Auth:          auth,
		ClientVersion: clientVersion,
		Timeout:       dialTimeout,
		HostKeyCallback: func(_ string, _ net.Addr, key ssh.PublicKey) error {
			seen = ssh.FingerprintSHA256(key)
			if seen != expected {
				return errHostKeyMismatch
			}

			return nil
		},
	}

	client, err := dial(ctx, target, config)
	if err != nil {
		if errors.Is(err, errHostKeyMismatch) {
			return nil, newError(KindHostKey, fmt.Sprintf(
				"The server's host key is %s, not the one that was confirmed. Kaze did not log in.", seen))
		}

		return nil, err
	}

	return &Conn{client: client, login: login}, nil
}

var errHostKeyMismatch = errors.New("sshinstall: host key mismatch")

// Close ends the connection.
func (c *Conn) Close() error {
	return c.client.Close()
}

func authMethods(login Login) ([]ssh.AuthMethod, error) {
	if login.User == "" {
		return nil, newError(KindLogin, "A user name is needed.")
	}

	if len(login.PrivateKey) > 0 {
		var (
			signer ssh.Signer
			err    error
		)

		if len(login.Passphrase) > 0 {
			signer, err = ssh.ParsePrivateKeyWithPassphrase(login.PrivateKey, login.Passphrase)
		} else {
			signer, err = ssh.ParsePrivateKey(login.PrivateKey)
		}

		if _, isMissing := errors.AsType[*ssh.PassphraseMissingError](err); isMissing {
			return nil, newError(KindLogin, "The private key is encrypted. Give its passphrase too.")
		}

		if err != nil {
			// The parser's words can quote the key; they are not passed on.
			return nil, newError(KindLogin, "The private key could not be read, or the passphrase is wrong.")
		}

		return []ssh.AuthMethod{ssh.PublicKeys(signer)}, nil
	}

	if login.Password == "" {
		return nil, newError(KindLogin, "A password or a private key is needed.")
	}

	password := login.Password

	return []ssh.AuthMethod{
		ssh.Password(password),
		// Many servers ask for the password this way instead.
		ssh.KeyboardInteractive(func(_, _ string, questions []string, _ []bool) ([]string, error) {
			answers := make([]string, len(questions))
			for i := range answers {
				answers[i] = password
			}

			return answers, nil
		}),
	}, nil
}

// dial opens the TCP connection with ctx and runs the SSH handshake on it.
func dial(ctx context.Context, target Target, config *ssh.ClientConfig) (*ssh.Client, error) {
	ctx, cancel := context.WithTimeout(ctx, dialTimeout)
	defer cancel()

	var dialer net.Dialer

	conn, err := dialer.DialContext(ctx, "tcp", target.address())
	if err != nil {
		return nil, newError(KindUnreachable, fmt.Sprintf(
			"Kaze could not reach %s. Check the address and port, and that Kaze may connect to it.", target.address()))
	}

	// The handshake has no context of its own: a deadline, and closing the
	// connection when ctx ends, stop it.
	deadline, _ := ctx.Deadline()
	_ = conn.SetDeadline(deadline)

	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()

	sshConn, channels, requests, err := ssh.NewClientConn(conn, target.address(), config)
	if err != nil {
		_ = conn.Close()

		return nil, handshakeError(err)
	}

	_ = conn.SetDeadline(time.Time{})

	return ssh.NewClient(sshConn, channels, requests), nil
}

func handshakeError(err error) error {
	switch {
	case errors.Is(err, errHostKeyRead), errors.Is(err, errHostKeyMismatch):
		return err
	case strings.Contains(err.Error(), "unable to authenticate"),
		// The server listed keyboard-interactive and refused it without a
		// question, as OpenSSH without PAM does after a wrong password.
		// x/crypto reports that as an unexpected SSH_MSG_USERAUTH_FAILURE
		// (51) instead of as a refused login.
		strings.Contains(err.Error(), "unexpected message type 51 "):
		return newError(KindLogin, "The server refused the login. Check the user name, and the password or key.")
	default:
		return newError(KindUnreachable, "The SSH connection could not be set up: "+err.Error()+".")
	}
}

// commandError is a command that ran and failed.
type commandError struct {
	output string
	err    error
}

func (e *commandError) Error() string {
	if e.output == "" {
		return e.err.Error()
	}

	return e.output
}

func (e *commandError) Unwrap() error {
	return e.err
}

// run runs a command as the login user and returns what it printed. A
// command that exits with an error returns a *commandError with its output.
func (c *Conn) run(ctx context.Context, command string, stdin io.Reader) (string, error) {
	return c.runTo(ctx, command, stdin, nil)
}

// runTo is run that also copies what the command prints to out, as it
// prints it. out is written from two goroutines at once, for stdout and
// stderr, so it must be safe for that.
func (c *Conn) runTo(ctx context.Context, command string, stdin io.Reader, out io.Writer) (string, error) {
	session, err := c.client.NewSession()
	if err != nil {
		return "", newError(KindUnreachable, "The SSH connection was lost.")
	}
	defer func() { _ = session.Close() }()

	stop := context.AfterFunc(ctx, func() { _ = session.Close() })
	defer stop()

	stdout := &limitedBuffer{limit: outputLimit}
	stderr := &limitedBuffer{limit: outputLimit}
	session.Stdout = stdout
	session.Stderr = stderr
	session.Stdin = stdin

	if out != nil {
		session.Stdout = io.MultiWriter(stdout, out)
		session.Stderr = io.MultiWriter(stderr, out)
	}

	err = session.Run(command)

	if ctx.Err() != nil {
		return "", ctx.Err()
	}

	if err != nil {
		output := strings.TrimSpace(stderr.String())
		if output == "" {
			output = strings.TrimSpace(stdout.String())
		}

		return stdout.String(), &commandError{output: output, err: err}
	}

	return stdout.String(), nil
}

// runAsRoot runs a shell script as root, through sudo when the login is
// not root. args are the script's $1, $2 and so on; they are quoted, so a
// value never becomes part of the script. input follows the sudo password
// on stdin.
func (c *Conn) runAsRoot(ctx context.Context, script string, input io.Reader, args ...string) (string, error) {
	command, stdin := c.rootCommand(script, input, args)

	return c.run(ctx, command, stdin)
}

// rootCommand is the command line that runs script as root, and what goes
// to its stdin.
func (c *Conn) rootCommand(script string, input io.Reader, args []string) (string, io.Reader) {
	words := []string{"sh", "-c", quote(script), "sh"}
	for _, arg := range args {
		words = append(words, quote(arg))
	}

	stdin := input

	switch {
	case c.isRoot:
	case c.login.SudoPassword != "":
		// sudo reads the password one byte at a time up to the line end,
		// and leaves the rest of stdin to the command.
		words = append([]string{"sudo", "-S", "-p", "''", "--"}, words...)
		password := strings.NewReader(c.login.SudoPassword + "\n")

		if input == nil {
			stdin = password
		} else {
			stdin = io.MultiReader(password, input)
		}
	default:
		words = append([]string{"sudo", "-n", "--"}, words...)
	}

	return strings.Join(words, " "), stdin
}

// quote makes s one word for a POSIX shell.
func quote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// limitedBuffer keeps the first limit bytes written to it and drops the
// rest, so a command that prints without end cannot fill Kaze's memory.
type limitedBuffer struct {
	buffer bytes.Buffer
	limit  int
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	if room := b.limit - b.buffer.Len(); room > 0 {
		b.buffer.Write(p[:min(room, len(p))])
	}

	return len(p), nil
}

func (b *limitedBuffer) String() string {
	return b.buffer.String()
}
