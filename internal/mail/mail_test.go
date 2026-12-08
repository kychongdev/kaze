package mail

import (
	"bufio"
	"context"
	"io"
	"mime"
	"mime/quotedprintable"
	"net"
	"net/textproto"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// received is what the fake server was given.
type received struct {
	from string
	to   []string
	data string
}

// fakeServer is the least of an SMTP server: it accepts one email and
// offers no extensions, so not STARTTLS either.
func fakeServer(t *testing.T) (port int, got <-chan received) {
	t.Helper()

	listener, err := new(net.ListenConfig).Listen(t.Context(), "tcp", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { _ = listener.Close() })

	results := make(chan received, 1)

	go func() {
		conn, err := listener.Accept()
		if err != nil {
			return
		}
		defer func() { _ = conn.Close() }()

		text := textproto.NewConn(conn)
		reply := func(line string) { _ = text.PrintfLine("%s", line) }

		var mail received

		reply("220 fake ESMTP")

		for {
			line, err := text.ReadLine()
			if err != nil {
				return
			}

			command := strings.ToUpper(strings.SplitN(line, " ", 2)[0])

			switch command {
			case "EHLO", "HELO":
				reply("250 fake")
			case "MAIL":
				mail.from = strings.TrimSuffix(strings.TrimPrefix(line, "MAIL FROM:<"), ">")

				reply("250 OK")
			case "RCPT":
				mail.to = append(mail.to, strings.TrimSuffix(strings.TrimPrefix(line, "RCPT TO:<"), ">"))

				reply("250 OK")
			case "DATA":
				reply("354 go on")

				data, err := io.ReadAll(text.DotReader())
				if err != nil {
					return
				}

				mail.data = string(data)

				reply("250 OK")
			case "QUIT":
				reply("221 bye")

				results <- mail

				return
			default:
				reply("502 no")
			}
		}
	}()

	address, ok := listener.Addr().(*net.TCPAddr)
	require.True(t, ok)

	return address.Port, results
}

func TestSend(t *testing.T) {
	t.Parallel()

	port, got := fakeServer(t)

	sender, err := New(Config{Host: "127.0.0.1", Port: port, Security: SecurityNone, From: "Kaze <kaze@example.com>"})
	require.NoError(t, err)

	// A line break in the subject must not start a header of its own.
	subject := "[Kaze] web-1: High CPU\r\nBcc: someone@example.com"
	body := "Alert on web-1: CPU at 97%, above 90%.\nRule: High CPU — the long rule name that goes on and on and on and on and on and on and on."

	require.NoError(t, sender.Send(context.Background(), []string{"ops@example.com", "dev@example.com"}, subject, body))

	mail := <-got
	assert.Equal(t, "kaze@example.com", mail.from)
	assert.Equal(t, []string{"ops@example.com", "dev@example.com"}, mail.to)

	message, err := textproto.NewReader(bufio.NewReader(strings.NewReader(mail.data))).ReadMIMEHeader()
	require.NoError(t, err)

	assert.Equal(t, `"Kaze" <kaze@example.com>`, message.Get("From"))
	assert.Equal(t, "ops@example.com, dev@example.com", message.Get("To"))
	assert.Empty(t, message.Get("Bcc"))

	decodedSubject, err := new(mime.WordDecoder).DecodeHeader(message.Get("Subject"))
	require.NoError(t, err)
	assert.Equal(t, "[Kaze] web-1: High CPU Bcc: someone@example.com", decodedSubject)

	_, encodedBody, found := strings.Cut(mail.data, "\n\n")
	require.True(t, found)

	decoded, err := io.ReadAll(quotedprintable.NewReader(strings.NewReader(encodedBody)))
	require.NoError(t, err)
	// SMTP ends the data with a line break of its own.
	assert.Equal(t, body, strings.TrimSuffix(strings.ReplaceAll(string(decoded), "\r\n", "\n"), "\n"))
}

func TestSend_StartTLSRequired(t *testing.T) {
	t.Parallel()

	port, _ := fakeServer(t)

	sender, err := New(Config{Host: "127.0.0.1", Port: port, Security: SecurityStartTLS, From: "kaze@example.com"})
	require.NoError(t, err)

	err = sender.Send(context.Background(), []string{"ops@example.com"}, "subject", "body")
	require.ErrorIs(t, err, ErrNoStartTLS, "a server without STARTTLS must not get the email in the clear")
}

func TestSend_Unreachable(t *testing.T) {
	t.Parallel()

	listener, err := new(net.ListenConfig).Listen(t.Context(), "tcp", "127.0.0.1:0")
	require.NoError(t, err)

	address, isTCP := listener.Addr().(*net.TCPAddr)
	require.True(t, isTCP)

	port := address.Port

	require.NoError(t, listener.Close())

	sender, err := New(Config{Host: "127.0.0.1", Port: port, Security: SecurityNone, From: "kaze@example.com"})
	require.NoError(t, err)

	err = sender.Send(context.Background(), []string{"ops@example.com"}, "subject", "body")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "127.0.0.1:"+strconv.Itoa(port))
}
