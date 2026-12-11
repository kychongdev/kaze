package uptime

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"syscall"
	"time"
)

const (
	// maxRedirects is how many redirects a check follows.
	maxRedirects = 5
	// maxBodyRead is how much of an answer is searched for a text.
	maxBodyRead = 1 << 20
	// userAgent is how a check introduces itself.
	userAgent = "Kaze uptime check"
)

var errTooManyRedirects = errors.New("too many redirects")

// outcome is what one call found.
type outcome struct {
	at   time.Time
	isUp bool
	// responseTime is zero when nothing answered.
	responseTime time.Duration
	hasAnswer    bool
	statusCode   int
	// problem says why the call failed, in words.
	problem string
	// certExpiresAt is when the certificate of an https address runs out,
	// if Kaze saw it.
	certExpiresAt *time.Time
}

// probe calls a check once.
func (s *Service) probe(ctx context.Context, check Check) outcome {
	ctx, cancel := context.WithTimeout(ctx, check.Timeout)
	defer cancel()

	if check.Kind == KindTCP {
		return s.probeTCP(ctx, check)
	}

	return s.probeHTTP(ctx, check)
}

func (s *Service) probeTCP(ctx context.Context, check Check) outcome {
	found := outcome{at: s.now()}
	start := time.Now()

	var dialer net.Dialer

	conn, err := dialer.DialContext(ctx, "tcp", check.Target())
	if err != nil {
		found.problem = describe(err, check.Timeout)

		return found
	}

	_ = conn.Close()

	found.isUp = true
	found.hasAnswer = true
	found.responseTime = time.Since(start)

	return found
}

func (s *Service) probeHTTP(ctx context.Context, check Check) outcome {
	found := outcome{at: s.now()}

	// The certificate that counts is the one of the address typed in, even
	// when it redirects elsewhere.
	var firstTLS *tls.ConnectionState

	client := s.client(func(state *tls.ConnectionState) { firstTLS = state })

	request, err := http.NewRequestWithContext(ctx, check.Method, check.URL, http.NoBody)
	if err != nil {
		found.problem = "the address cannot be used"

		return found
	}

	request.Header.Set("User-Agent", userAgent)

	start := time.Now()

	response, err := client.Do(request)
	if err != nil {
		found.problem = describe(err, check.Timeout)
		found.certExpiresAt = expiredCertOf(err)

		return found
	}

	defer func() { _ = response.Body.Close() }()

	if firstTLS == nil {
		firstTLS = response.TLS
	}

	// The scheme as parsed: an address typed as HTTPS://... is https too.
	if request.URL.Scheme == "https" && firstTLS != nil && len(firstTLS.PeerCertificates) > 0 {
		found.certExpiresAt = new(firstTLS.PeerCertificates[0].NotAfter)
	}

	found.hasAnswer = true
	found.statusCode = response.StatusCode

	body, readErr := readBody(response.Body, check.MustContain != "")

	found.responseTime = time.Since(start)
	found.problem = judge(check, response, body, readErr)
	found.isUp = found.problem == ""

	return found
}

// judge says what is wrong with an answer, or nothing.
func judge(check Check, response *http.Response, body string, readErr error) string {
	switch {
	case readErr != nil:
		return "the answer broke off: " + describe(readErr, check.Timeout)
	case response.StatusCode < check.StatusMin || response.StatusCode > check.StatusMax:
		return fmt.Sprintf("answered %s, expected %d to %d", response.Status, check.StatusMin, check.StatusMax)
	case check.MustContain != "" && !strings.Contains(body, check.MustContain):
		return fmt.Sprintf("the answer does not contain %q", check.MustContain)
	default:
		return ""
	}
}

// client follows up to maxRedirects redirects, and hands seeFirstTLS the
// connection of the first answer when it redirects.
func (s *Service) client(seeFirstTLS func(*tls.ConnectionState)) *http.Client {
	return &http.Client{
		Transport: s.transport(),
		CheckRedirect: func(request *http.Request, via []*http.Request) error {
			if len(via) == 1 && request.Response != nil {
				seeFirstTLS(request.Response.TLS)
			}

			if len(via) > maxRedirects {
				return errTooManyRedirects
			}

			return nil
		},
	}
}

// readBody reads the answer: up to maxBodyRead when it is searched, and a
// little otherwise, so the server sees a whole exchange.
func readBody(body io.Reader, isSearched bool) (string, error) {
	if !isSearched {
		_, err := io.Copy(io.Discard, io.LimitReader(body, 64<<10))

		return "", err
	}

	read, err := io.ReadAll(io.LimitReader(body, maxBodyRead))

	return string(read), err
}

// transport is a fresh connection for every call, so a check measures what
// a new visitor sees, and an answer is never taken from an old connection.
func (s *Service) transport() *http.Transport {
	return &http.Transport{
		// No proxy: a check calls the address itself.
		Proxy: nil,
		DialContext: (&net.Dialer{
			KeepAlive: -1,
		}).DialContext,
		TLSClientConfig:     &tls.Config{RootCAs: s.rootCAs, MinVersion: tls.VersionTLS12},
		TLSHandshakeTimeout: maxTimeout,
		DisableKeepAlives:   true,
		ForceAttemptHTTP2:   true,
	}
}

// describe says why a call failed, in words.
func describe(err error, timeout time.Duration) string {
	if urlErr, isURLErr := errors.AsType[*url.Error](err); isURLErr {
		err = urlErr.Err
	}

	if netErr, isNetErr := errors.AsType[net.Error](err); (isNetErr && netErr.Timeout()) || errors.Is(err, context.DeadlineExceeded) {
		return "no answer within " + plural(int(timeout/time.Second), "second")
	}

	if dnsErr, isDNSErr := errors.AsType[*net.DNSError](err); isDNSErr && dnsErr.IsNotFound {
		return fmt.Sprintf("the name %s was not found", dnsErr.Name)
	}

	if verifyErr, isVerifyErr := errors.AsType[*tls.CertificateVerificationError](err); isVerifyErr {
		return describeCert(verifyErr)
	}

	switch {
	case errors.Is(err, errTooManyRedirects):
		return fmt.Sprintf("more than %d redirects", maxRedirects)
	case errors.Is(err, syscall.ECONNREFUSED):
		return "connection refused"
	case errors.Is(err, syscall.ECONNRESET):
		return "the connection was reset"
	case errors.Is(err, syscall.EHOSTUNREACH), errors.Is(err, syscall.ENETUNREACH):
		return "the host cannot be reached"
	case errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF):
		return "the connection was closed without an answer"
	default:
		return err.Error()
	}
}

// certProblemPrefix starts every failure that is about the certificate.
const certProblemPrefix = "the certificate "

// CertProblem is why the certificate failed a call, or "" when the call
// did not fail on it.
func CertProblem(result *Result) string {
	if result == nil || result.IsUp || result.Error == nil || !strings.HasPrefix(*result.Error, certProblemPrefix) {
		return ""
	}

	return *result.Error
}

func describeCert(err *tls.CertificateVerificationError) string {
	if invalidErr, isInvalid := errors.AsType[x509.CertificateInvalidError](err.Err); isInvalid && invalidErr.Reason == x509.Expired &&
		invalidErr.Cert != nil {
		// Expired is Go's word for outside the dates, either side, of the
		// certificate named: it may be one above the server's own.
		if time.Now().Before(invalidErr.Cert.NotBefore) {
			return "the certificate is not valid until " + invalidErr.Cert.NotBefore.UTC().Format("2 Jan 2006")
		}

		return "the certificate ran out on " + invalidErr.Cert.NotAfter.UTC().Format("2 Jan 2006")
	}

	if _, isHostname := errors.AsType[x509.HostnameError](err.Err); isHostname {
		return "the certificate is for another name"
	}

	if _, isUnknown := errors.AsType[x509.UnknownAuthorityError](err.Err); isUnknown {
		return "the certificate is not signed by a known authority"
	}

	return "the certificate is not valid: " + err.Err.Error()
}

// expiredCertOf returns when the certificate ran out, for a call that
// failed because one of the chain did.
func expiredCertOf(err error) *time.Time {
	verifyErr, isVerifyErr := errors.AsType[*tls.CertificateVerificationError](err)
	if !isVerifyErr {
		return nil
	}

	invalidErr, isInvalid := errors.AsType[x509.CertificateInvalidError](verifyErr.Err)
	if !isInvalid || invalidErr.Reason != x509.Expired || invalidErr.Cert == nil || !time.Now().After(invalidErr.Cert.NotAfter) {
		return nil
	}

	return new(invalidErr.Cert.NotAfter)
}

func plural(count int, unit string) string {
	if count == 1 {
		return "1 " + unit
	}

	return fmt.Sprintf("%d %ss", count, unit)
}
