package uptime

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// issued is a certificate and its key.
type issued struct {
	cert *x509.Certificate
	key  *ecdsa.PrivateKey
}

// issue makes a certificate valid from notBefore to notAfter, signed by
// parent, or by itself when parent is nil.
func issue(t *testing.T, name string, isCA bool, notBefore, notAfter time.Time, parent *issued) issued {
	t.Helper()

	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)

	serial, err := rand.Int(rand.Reader, big.NewInt(1<<62))
	require.NoError(t, err)

	template := &x509.Certificate{
		SerialNumber:          serial,
		Subject:               pkix.Name{CommonName: name},
		NotBefore:             notBefore,
		NotAfter:              notAfter,
		BasicConstraintsValid: true,
		IsCA:                  isCA,
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}

	if !isCA {
		template.IPAddresses = []net.IP{net.ParseIP("127.0.0.1")}
		template.KeyUsage = x509.KeyUsageDigitalSignature
	}

	signer, signerKey := template, key
	if parent != nil {
		signer, signerKey = parent.cert, parent.key
	}

	der, err := x509.CreateCertificate(rand.Reader, template, signer, &key.PublicKey, signerKey)
	require.NoError(t, err)

	cert, err := x509.ParseCertificate(der)
	require.NoError(t, err)

	return issued{cert: cert, key: key}
}

// serveChain starts an HTTPS server that presents the chain, leaf first,
// and returns its address and a pool that trusts root.
func serveChain(t *testing.T, root issued, chain ...issued) (string, *x509.CertPool) {
	t.Helper()

	certificate := tls.Certificate{PrivateKey: chain[0].key}
	for _, item := range chain {
		certificate.Certificate = append(certificate.Certificate, item.cert.Raw)
	}

	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "ok")
	}))
	server.TLS = &tls.Config{Certificates: []tls.Certificate{certificate}, MinVersion: tls.VersionTLS12}
	server.StartTLS()
	t.Cleanup(server.Close)

	roots := x509.NewCertPool()
	roots.AddCert(root.cert)

	return server.URL, roots
}

func TestProbe_CertificateDates(t *testing.T) {
	t.Parallel()

	now := time.Now()
	root := issue(t, "root", true, now.Add(-48*time.Hour), now.Add(365*24*time.Hour), nil)

	t.Run("an intermediate that ran out is named, not the leaf", func(t *testing.T) {
		t.Parallel()

		ranOut := now.Add(-24 * time.Hour).Truncate(time.Second)
		intermediate := issue(t, "intermediate", true, now.Add(-48*time.Hour), ranOut, &root)
		leaf := issue(t, "leaf", false, now.Add(-time.Hour), now.Add(90*24*time.Hour), &intermediate)

		address, roots := serveChain(t, root, leaf, intermediate)
		found := newProbeService(WithRootCAs(roots)).probe(t.Context(), httpCheck(address))

		assert.False(t, found.isUp)
		assert.Equal(t, "the certificate ran out on "+ranOut.UTC().Format("2 Jan 2006"), found.problem)
		require.NotNil(t, found.certExpiresAt)
		assert.True(t, ranOut.Equal(*found.certExpiresAt), "the date stored is the one that ran out: %s", found.certExpiresAt)
	})

	t.Run("a certificate not valid yet says so", func(t *testing.T) {
		t.Parallel()

		from := now.Add(48 * time.Hour).Truncate(time.Second)
		leaf := issue(t, "leaf", false, from, now.Add(90*24*time.Hour), &root)

		address, roots := serveChain(t, root, leaf)
		found := newProbeService(WithRootCAs(roots)).probe(t.Context(), httpCheck(address))

		assert.False(t, found.isUp)
		assert.Equal(t, "the certificate is not valid until "+from.UTC().Format("2 Jan 2006"), found.problem)
		assert.Nil(t, found.certExpiresAt, "no date of running out is known")
	})

	t.Run("an address in capitals gets its date", func(t *testing.T) {
		t.Parallel()

		leaf := issue(t, "leaf", false, now.Add(-time.Hour), now.Add(90*24*time.Hour).Truncate(time.Second), &root)

		address, roots := serveChain(t, root, leaf)
		found := newProbeService(WithRootCAs(roots)).probe(t.Context(), httpCheck(strings.Replace(address, "https", "HTTPS", 1)))

		assert.True(t, found.isUp, found.problem)
		require.NotNil(t, found.certExpiresAt)
		assert.True(t, leaf.cert.NotAfter.Equal(*found.certExpiresAt))
	})
}
