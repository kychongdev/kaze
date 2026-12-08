// Package mail sends plain-text email through an SMTP server.
package mail

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/hex"
	"errors"
	"fmt"
	"mime"
	"mime/quotedprintable"
	"net"
	"net/mail"
	"net/smtp"
	"strconv"
	"strings"
	"time"
)

// sendTimeout is how long sending one email may take, all steps together.
const sendTimeout = 30 * time.Second

// The ways to talk to the mail server.
const (
	SecurityStartTLS = "starttls"
	SecurityTLS      = "tls"
	SecurityNone     = "none"
)

// ErrNoStartTLS is returned when the server does not offer STARTTLS while
// Kaze was told to use it.
var ErrNoStartTLS = errors.New("mail: the mail server does not offer STARTTLS")

// Config is the mail server and the sender.
type Config struct {
	Host     string
	Port     int
	Security string
	Username string
	Password string // #nosec G117 -- kept in memory only, never logged
	From     string
}

// Sender sends email. It is safe for use by several goroutines: every
// email opens its own connection.
type Sender struct {
	cfg  Config
	from *mail.Address
	// tlsConfig is for tests, which talk to a server with their own
	// certificate.
	tlsConfig *tls.Config
}

// New returns a Sender. It fails when From is not an address.
func New(cfg Config) (*Sender, error) {
	from, err := mail.ParseAddress(cfg.From)
	if err != nil {
		return nil, fmt.Errorf("mail: sender: %w", err)
	}

	return &Sender{
		cfg:       cfg,
		from:      from,
		tlsConfig: &tls.Config{ServerName: cfg.Host, MinVersion: tls.VersionTLS12},
	}, nil
}

// Send sends one email to every address in to.
func (s *Sender) Send(ctx context.Context, to []string, subject, body string) error {
	if len(to) == 0 {
		return errors.New("mail: no recipients")
	}

	ctx, cancel := context.WithTimeout(ctx, sendTimeout)
	defer cancel()

	message, err := s.compose(to, subject, body)
	if err != nil {
		return err
	}

	client, err := s.connect(ctx)
	if err != nil {
		return err
	}

	defer func() { _ = client.Close() }()

	if err := s.deliver(client, to, message); err != nil {
		return err
	}

	if err := client.Quit(); err != nil {
		// The server has the email already; only the goodbye failed.
		return nil
	}

	return nil
}

func (s *Sender) connect(ctx context.Context) (*smtp.Client, error) {
	address := net.JoinHostPort(s.cfg.Host, strconv.Itoa(s.cfg.Port))

	var dialer net.Dialer

	conn, err := dialer.DialContext(ctx, "tcp", address)
	if err != nil {
		return nil, fmt.Errorf("mail: reaching %s: %w", address, err)
	}

	if deadline, hasDeadline := ctx.Deadline(); hasDeadline {
		_ = conn.SetDeadline(deadline)
	}

	if s.cfg.Security == SecurityTLS {
		conn = tls.Client(conn, s.tlsConfig)
	}

	client, err := smtp.NewClient(conn, s.cfg.Host)
	if err != nil {
		_ = conn.Close()

		return nil, fmt.Errorf("mail: greeting %s: %w", address, err)
	}

	if s.cfg.Security == SecurityStartTLS {
		if hasStartTLS, _ := client.Extension("STARTTLS"); !hasStartTLS {
			_ = client.Close()

			return nil, ErrNoStartTLS
		}

		if err := client.StartTLS(s.tlsConfig); err != nil {
			_ = client.Close()

			return nil, fmt.Errorf("mail: starting tls: %w", err)
		}
	}

	if s.cfg.Username != "" {
		auth := smtp.PlainAuth("", s.cfg.Username, s.cfg.Password, s.cfg.Host)
		if err := client.Auth(auth); err != nil {
			_ = client.Close()

			return nil, fmt.Errorf("mail: logging in: %w", err)
		}
	}

	return client, nil
}

func (s *Sender) deliver(client *smtp.Client, to []string, message []byte) error {
	if err := client.Mail(s.from.Address); err != nil {
		return fmt.Errorf("mail: sender refused: %w", err)
	}

	for _, recipient := range to {
		if err := client.Rcpt(recipient); err != nil {
			return fmt.Errorf("mail: recipient %s refused: %w", recipient, err)
		}
	}

	writer, err := client.Data()
	if err != nil {
		return fmt.Errorf("mail: starting the message: %w", err)
	}

	if _, err := writer.Write(message); err != nil {
		_ = writer.Close()

		return fmt.Errorf("mail: writing the message: %w", err)
	}

	if err := writer.Close(); err != nil {
		return fmt.Errorf("mail: message refused: %w", err)
	}

	return nil
}

// compose writes the message with its headers. Subject and body may hold
// anything people typed, such as a rule's name: line breaks in the subject
// are removed, so they cannot add headers.
func (s *Sender) compose(to []string, subject, body string) ([]byte, error) {
	idBytes := make([]byte, 16)
	if _, err := rand.Read(idBytes); err != nil {
		return nil, fmt.Errorf("mail: message id: %w", err)
	}

	domain := s.from.Address[strings.LastIndex(s.from.Address, "@")+1:]
	cleanSubject := strings.Join(strings.Fields(subject), " ")

	var message bytes.Buffer

	header := func(name, value string) {
		message.WriteString(name + ": " + value + "\r\n")
	}

	header("From", s.from.String())
	header("To", strings.Join(to, ", "))
	header("Subject", mime.QEncoding.Encode("utf-8", cleanSubject))
	header("Date", time.Now().Format(time.RFC1123Z))
	header("Message-ID", "<"+hex.EncodeToString(idBytes)+"@"+domain+">")
	header("MIME-Version", "1.0")
	header("Content-Type", "text/plain; charset=utf-8")
	header("Content-Transfer-Encoding", "quoted-printable")
	header("Auto-Submitted", "auto-generated")
	message.WriteString("\r\n")

	encoder := quotedprintable.NewWriter(&message)
	if _, err := encoder.Write([]byte(strings.ReplaceAll(body, "\n", "\r\n"))); err != nil {
		return nil, fmt.Errorf("mail: encoding the body: %w", err)
	}

	if err := encoder.Close(); err != nil {
		return nil, fmt.Errorf("mail: encoding the body: %w", err)
	}

	return message.Bytes(), nil
}
