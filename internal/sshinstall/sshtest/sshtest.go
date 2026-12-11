// Package sshtest is an SSH server for tests. It runs each command it is
// given with the local sh, in an environment the test chooses, so a test
// can put stand-ins for sudo, systemctl and docker first on the PATH.
//
// It is only for tests: it runs what it is sent.
package sshtest

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/binary"
	"encoding/pem"
	"errors"
	"io"
	"net"
	"os/exec"
	"sync"
	"testing"

	"github.com/kychongdev/kaze/internal/clamp"

	"golang.org/x/crypto/ssh"
)

// Options says who may log in and how commands run.
type Options struct {
	User string
	// AuthorizedKey is the one key that may log in. Passwords never can.
	AuthorizedKey ssh.PublicKey
	// Env is the whole environment of every command.
	Env []string
	// Dir is where commands run.
	Dir string
}

// Server is a running test SSH server.
type Server struct {
	// Host and Port are where it listens.
	Host string
	Port int
	// Fingerprint is its host key's SHA-256 fingerprint.
	Fingerprint string

	options  Options
	config   *ssh.ServerConfig
	listener net.Listener

	mu       sync.Mutex
	commands []string
	wait     sync.WaitGroup
}

// NewKey makes a login key: the private key in OpenSSH form, encrypted
// when passphrase is not empty, and its public key.
func NewKey(t *testing.T, passphrase string) (private []byte, public ssh.PublicKey) {
	t.Helper()

	publicKey, privateKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("making login key: %v", err)
	}

	public, err = ssh.NewPublicKey(publicKey)
	if err != nil {
		t.Fatalf("reading login key: %v", err)
	}

	var block *pem.Block
	if passphrase == "" {
		block, err = ssh.MarshalPrivateKey(privateKey, "")
	} else {
		block, err = ssh.MarshalPrivateKeyWithPassphrase(privateKey, "", []byte(passphrase))
	}

	if err != nil {
		t.Fatalf("writing login key: %v", err)
	}

	return pem.EncodeToMemory(block), public
}

// Start starts a server on a free local port. It stops when the test ends.
func Start(t *testing.T, options Options) *Server {
	t.Helper()

	_, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("making host key: %v", err)
	}

	signer, err := ssh.NewSignerFromKey(private)
	if err != nil {
		t.Fatalf("making host key signer: %v", err)
	}

	server := &Server{options: options, Fingerprint: ssh.FingerprintSHA256(signer.PublicKey())}

	server.config = &ssh.ServerConfig{
		PublicKeyCallback: func(meta ssh.ConnMetadata, key ssh.PublicKey) (*ssh.Permissions, error) {
			if meta.User() == options.User && options.AuthorizedKey != nil &&
				bytes.Equal(key.Marshal(), options.AuthorizedKey.Marshal()) {
				return &ssh.Permissions{}, nil
			}

			return nil, errors.New("refused")
		},
	}
	server.config.AddHostKey(signer)

	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listening: %v", err)
	}

	server.listener = listener
	address, _ := listener.Addr().(*net.TCPAddr)
	server.Host = address.IP.String()
	server.Port = address.Port

	server.wait.Go(server.accept)

	t.Cleanup(func() {
		_ = listener.Close()

		server.wait.Wait()
	})

	return server
}

// Commands returns every command run so far, in order.
func (s *Server) Commands() []string {
	s.mu.Lock()
	defer s.mu.Unlock()

	return append([]string(nil), s.commands...)
}

func (s *Server) accept() {
	for {
		conn, err := s.listener.Accept()
		if err != nil {
			return
		}

		s.wait.Go(func() { s.serve(conn) })
	}
}

func (s *Server) serve(conn net.Conn) {
	defer func() { _ = conn.Close() }()

	sshConn, channels, requests, err := ssh.NewServerConn(conn, s.config)
	if err != nil {
		return
	}
	defer func() { _ = sshConn.Close() }()

	go ssh.DiscardRequests(requests)

	var sessions sync.WaitGroup
	defer sessions.Wait()

	for newChannel := range channels {
		if newChannel.ChannelType() != "session" {
			_ = newChannel.Reject(ssh.UnknownChannelType, "only sessions")

			continue
		}

		channel, channelRequests, err := newChannel.Accept()
		if err != nil {
			continue
		}

		sessions.Go(func() { s.session(channel, channelRequests) })
	}
}

func (s *Server) session(channel ssh.Channel, requests <-chan *ssh.Request) {
	defer func() { _ = channel.Close() }()

	for request := range requests {
		if request.Type != "exec" {
			_ = request.Reply(false, nil)

			continue
		}

		var payload struct{ Command string }
		if err := ssh.Unmarshal(request.Payload, &payload); err != nil {
			_ = request.Reply(false, nil)

			return
		}

		_ = request.Reply(true, nil)

		s.mu.Lock()
		s.commands = append(s.commands, payload.Command)
		s.mu.Unlock()

		code := s.exec(channel, payload.Command)

		status := binary.BigEndian.AppendUint32(nil, clamp.Uint32(int64(code)))
		_, _ = channel.SendRequest("exit-status", false, status)

		return
	}
}

func (s *Server) exec(channel ssh.Channel, command string) int {
	cmd := exec.CommandContext(context.Background(), "sh", "-c", command) // #nosec G204 -- a test server runs what the test sends
	cmd.Env = s.options.Env
	cmd.Dir = s.options.Dir
	cmd.Stdout = channel
	cmd.Stderr = channel.Stderr()

	stdin, err := cmd.StdinPipe()
	if err != nil {
		return 1
	}

	if err := cmd.Start(); err != nil {
		return 127
	}

	go func() {
		_, _ = io.Copy(stdin, channel)
		_ = stdin.Close()
	}()

	err = cmd.Wait()
	if exitErr, ok := errors.AsType[*exec.ExitError](err); ok {
		return exitErr.ExitCode()
	}

	if err != nil {
		return 1
	}

	return 0
}
