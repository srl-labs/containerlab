package cert

import (
	"crypto/rsa"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"math/big"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type errReader struct{}

func (errReader) Read([]byte) (int, error) {
	return 0, errors.New("entropy unavailable")
}

type zeroReader struct{}

func (zeroReader) Read(p []byte) (int, error) {
	clear(p)
	return len(p), nil
}

func parseX509FromPEM(t *testing.T, pemBytes []byte) *x509.Certificate {
	t.Helper()

	block, _ := pem.Decode(pemBytes)
	require.NotNil(t, block, "expected valid PEM block")

	parsed, err := x509.ParseCertificate(block.Bytes)
	require.NoError(t, err)

	return parsed
}

func TestGenerateCACert(t *testing.T) {
	ca := NewCA()
	input := &CACSRInput{
		CommonName:       "test-lab CA",
		Country:          "US",
		Locality:         "Lab",
		Organization:     "containerlab",
		OrganizationUnit: "test",
		Expiry:           24 * time.Hour,
	}

	c1, err := ca.GenerateCACert(input)
	require.NoError(t, err)

	c2, err := ca.GenerateCACert(input)
	require.NoError(t, err)

	x1 := parseX509FromPEM(t, c1.Cert)
	x2 := parseX509FromPEM(t, c2.Cert)

	assert.True(t, x1.IsCA)
	assert.True(t, x1.BasicConstraintsValid)
	assert.NotZero(t, x1.KeyUsage&x509.KeyUsageCertSign)
	assert.NotZero(t, x1.KeyUsage&x509.KeyUsageDigitalSignature)
	assert.Equal(t, 24*time.Hour, x1.NotAfter.Sub(x1.NotBefore))

	pub, ok := x1.PublicKey.(*rsa.PublicKey)
	require.True(t, ok)
	assert.Equal(t, defaultKeySize, pub.N.BitLen())

	assert.Positive(t, x1.SerialNumber.Sign())
	assert.Positive(t, x2.SerialNumber.Sign())
	assert.NotEqual(t, x1.SerialNumber, x2.SerialNumber)

	assert.Len(t, x1.SubjectKeyId, subjectKeyIDLength)
	assert.Len(t, x2.SubjectKeyId, subjectKeyIDLength)
	assert.NotEqual(t, x1.SubjectKeyId, x2.SubjectKeyId)
}

func TestGenerateAndSignNodeCert(t *testing.T) {
	ca := NewCA()

	// Must error cleanly if CA has not been configured yet.
	_, err := ca.GenerateAndSignNodeCert(&NodeCSRInput{CommonName: "n1"})
	require.Error(t, err)

	caCert, err := ca.GenerateCACert(&CACSRInput{
		CommonName:   "test-lab CA",
		Organization: "containerlab",
		Expiry:       48 * time.Hour,
		KeySize:      2048,
	})
	require.NoError(t, err)
	require.NoError(t, ca.SetCACert(caCert))

	caX509 := parseX509FromPEM(t, caCert.Cert)

	nodeInput1 := &NodeCSRInput{
		CommonName:   "n1.test.io",
		Hosts:        []string{"n1", "clab-test-n1", "n1.test.io", "192.0.2.1", "2001:db8::1"},
		Organization: "containerlab",
		Country:      "US",
		Expiry:       12 * time.Hour,
		KeySize:      2048,
	}
	nodeInput2 := &NodeCSRInput{
		CommonName:   "n2.test.io",
		Hosts:        []string{"n2", "clab-test-n2", "n2.test.io", "192.0.2.2"},
		Organization: "containerlab",
		Country:      "US",
		Expiry:       12 * time.Hour,
		KeySize:      2048,
	}

	leaf1, err := ca.GenerateAndSignNodeCert(nodeInput1)
	require.NoError(t, err)
	leaf2, err := ca.GenerateAndSignNodeCert(nodeInput2)
	require.NoError(t, err)

	x1 := parseX509FromPEM(t, leaf1.Cert)
	x2 := parseX509FromPEM(t, leaf2.Cert)

	assert.True(t, x1.BasicConstraintsValid)
	assert.False(t, x1.IsCA)
	assert.Equal(t, 12*time.Hour, x1.NotAfter.Sub(x1.NotBefore))

	// Unique positive serial numbers across CA and leaf certs.
	assert.Positive(t, x1.SerialNumber.Sign())
	assert.Positive(t, x2.SerialNumber.Sign())
	assert.NotEqual(t, x1.SerialNumber, x2.SerialNumber)
	assert.NotEqual(t, caX509.SerialNumber, x1.SerialNumber)

	// SubjectKeyId derived per keypair, AuthorityKeyId matches CA SubjectKeyId.
	assert.Len(t, x1.SubjectKeyId, subjectKeyIDLength)
	assert.NotEqual(t, []byte{1, 2, 3, 4, 6}, x1.SubjectKeyId)
	assert.NotEqual(t, x1.SubjectKeyId, x2.SubjectKeyId)
	assert.Equal(t, caX509.SubjectKeyId, x1.AuthorityKeyId)
	assert.Equal(t, caX509.SubjectKeyId, x2.AuthorityKeyId)

	// Full x509 chain & SAN verification for DNS and IP SANs.
	roots := x509.NewCertPool()
	require.True(t, roots.AppendCertsFromPEM(caCert.Cert))

	for _, name := range []string{"n1", "clab-test-n1", "n1.test.io", "192.0.2.1", "2001:db8::1"} {
		_, err = x1.Verify(x509.VerifyOptions{
			Roots:     roots,
			DNSName:   name,
			KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth},
		})
		assert.NoError(t, err, "chain verification failed for SAN %q", name)
	}
}

func TestSetCACertInvalidPEM(t *testing.T) {
	ca := NewCA()
	err := ca.SetCACert(&Certificate{Cert: []byte("not-a-pem"), Key: []byte("not-a-key")})
	require.Error(t, err)

	badCertPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: []byte("bad-der")})
	err = ca.SetCACert(&Certificate{Cert: badCertPEM, Key: []byte("not-a-key")})
	require.Error(t, err)

	validCA, err := ca.GenerateCACert(&CACSRInput{CommonName: "default-expiry-ca"})
	require.NoError(t, err)
	err = ca.SetCACert(&Certificate{Cert: validCA.Cert, Key: []byte("not-a-key")})
	require.Error(t, err)
}

func TestGenerateSerialNumberEdgeCases(t *testing.T) {
	serial, err := generateSerialNumber(zeroReader{})
	require.NoError(t, err)
	assert.Equal(t, big.NewInt(1), serial)

	_, err = generateSerialNumber(errReader{})
	require.Error(t, err)
}

func TestCAErrorAndDefaultPaths(t *testing.T) {
	// Zero-value CA falls back to crypto/rand.Reader and default expiry/keysize.
	var zeroCA CA
	caCert, err := zeroCA.GenerateCACert(&CACSRInput{CommonName: "zero-ca"})
	require.NoError(t, err)
	require.NoError(t, zeroCA.SetCACert(caCert))

	// Default KeySize and Expiry on node cert.
	leaf, err := zeroCA.GenerateAndSignNodeCert(&NodeCSRInput{
		CommonName: "default-node",
		Hosts:      []string{"default-node"},
	})
	require.NoError(t, err)
	leafX509 := parseX509FromPEM(t, leaf.Cert)
	assert.GreaterOrEqual(t, leafX509.NotAfter.Sub(leafX509.NotBefore), 365*24*time.Hour)

	// Invalid RSA key size triggers rsa.GenerateKey errors.
	_, err = zeroCA.GenerateCACert(&CACSRInput{CommonName: "bad-key", KeySize: 1})
	require.Error(t, err)

	_, err = zeroCA.GenerateAndSignNodeCert(&NodeCSRInput{CommonName: "bad-key", KeySize: 1})
	require.Error(t, err)

	// Failing entropy source triggers generateSerialNumber errors.
	failingCA := &CA{cert: zeroCA.cert, key: zeroCA.key, randReader: errReader{}}
	_, err = failingCA.GenerateCACert(&CACSRInput{CommonName: "err-ca"})
	require.Error(t, err)

	_, err = failingCA.GenerateAndSignNodeCert(&NodeCSRInput{CommonName: "err-node"})
	require.Error(t, err)
}
