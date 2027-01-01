package cert

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"math/big"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/crypto/ssh"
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

func TestKeyAlgorithms(t *testing.T) {
	for _, tc := range []struct {
		name        string
		alg         string
		size        int
		wantAlg     x509.PublicKeyAlgorithm
		wantBits    int
		wantSigAlg  x509.SignatureAlgorithm
		wantPEMType string
	}{
		{
			name:        "defaults to rsa",
			wantAlg:     x509.RSA,
			wantBits:    defaultKeySize,
			wantSigAlg:  x509.SHA256WithRSA,
			wantPEMType: "RSA PRIVATE KEY",
		},
		{
			name:        "explicit rsa",
			alg:         KeyAlgorithmRSA,
			wantAlg:     x509.RSA,
			wantBits:    defaultKeySize,
			wantSigAlg:  x509.SHA256WithRSA,
			wantPEMType: "RSA PRIVATE KEY",
		},
		{
			name:        "ecdsa defaults to p256",
			alg:         KeyAlgorithmECDSA,
			wantAlg:     x509.ECDSA,
			wantBits:    256,
			wantSigAlg:  x509.ECDSAWithSHA256,
			wantPEMType: "EC PRIVATE KEY",
		},
		{
			name:        "ecdsa p256",
			alg:         KeyAlgorithmECDSA,
			size:        256,
			wantAlg:     x509.ECDSA,
			wantBits:    256,
			wantSigAlg:  x509.ECDSAWithSHA256,
			wantPEMType: "EC PRIVATE KEY",
		},
		{
			name:        "ecdsa p384",
			alg:         KeyAlgorithmECDSA,
			size:        384,
			wantAlg:     x509.ECDSA,
			wantBits:    384,
			wantSigAlg:  x509.ECDSAWithSHA384,
			wantPEMType: "EC PRIVATE KEY",
		},
		{
			name:        "ecdsa p521",
			alg:         KeyAlgorithmECDSA,
			size:        521,
			wantAlg:     x509.ECDSA,
			wantBits:    521,
			wantSigAlg:  x509.ECDSAWithSHA512,
			wantPEMType: "EC PRIVATE KEY",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ca := NewCA()

			caCert, err := ca.GenerateCACert(&CACSRInput{
				CommonName:   "test CA",
				KeyAlgorithm: tc.alg,
				KeySize:      tc.size,
			})
			require.NoError(t, err)

			caX509 := parseX509FromPEM(t, caCert.Cert)
			assert.Equal(t, tc.wantAlg, caX509.PublicKeyAlgorithm)
			assert.Equal(t, tc.wantSigAlg, caX509.SignatureAlgorithm)
			assert.Equal(t, tc.wantBits, publicKeyBits(t, caX509.PublicKey))

			keyBlock, _ := pem.Decode(caCert.Key)
			require.NotNil(t, keyBlock)
			assert.Equal(t, tc.wantPEMType, keyBlock.Type)

			// The generated key must load back through the external-CA path.
			require.NoError(t, ca.SetCACert(caCert))

			leaf, err := ca.GenerateAndSignNodeCert(&NodeCSRInput{
				CommonName:   "n1.test.io",
				Hosts:        []string{"n1.test.io", "192.0.2.1"},
				KeyAlgorithm: tc.alg,
				KeySize:      tc.size,
			})
			require.NoError(t, err)

			leafX509 := parseX509FromPEM(t, leaf.Cert)
			assert.Equal(t, tc.wantAlg, leafX509.PublicKeyAlgorithm)
			assert.Equal(t, tc.wantBits, publicKeyBits(t, leafX509.PublicKey))
			assert.Equal(t, caX509.SubjectKeyId, leafX509.AuthorityKeyId)

			roots := x509.NewCertPool()
			require.True(t, roots.AppendCertsFromPEM(caCert.Cert))
			_, err = leafX509.Verify(x509.VerifyOptions{
				Roots:     roots,
				DNSName:   "n1.test.io",
				KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
			})
			assert.NoError(t, err)
		})
	}
}

// RFC 8813 forbids keyEncipherment for elliptic curve keys; RSA keeps it.
func TestKeyUsagePerAlgorithm(t *testing.T) {
	ca := NewCA()
	caCert, err := ca.GenerateCACert(&CACSRInput{CommonName: "test CA"})
	require.NoError(t, err)
	require.NoError(t, ca.SetCACert(caCert))

	for _, tc := range []struct {
		alg      string
		wantKU   x509.KeyUsage
		wantNoKU x509.KeyUsage
	}{
		{
			alg:      KeyAlgorithmRSA,
			wantKU:   x509.KeyUsageKeyEncipherment,
			wantNoKU: 0,
		},
		{
			alg:      KeyAlgorithmECDSA,
			wantKU:   x509.KeyUsageDigitalSignature,
			wantNoKU: x509.KeyUsageKeyEncipherment,
		},
	} {
		t.Run(tc.alg, func(t *testing.T) {
			leaf, err := ca.GenerateAndSignNodeCert(&NodeCSRInput{
				CommonName:   "n1.test.io",
				KeyAlgorithm: tc.alg,
			})
			require.NoError(t, err)

			leafX509 := parseX509FromPEM(t, leaf.Cert)
			assert.NotZero(t, leafX509.KeyUsage&tc.wantKU)

			if tc.wantNoKU != 0 {
				assert.Zero(t, leafX509.KeyUsage&tc.wantNoKU)
			}
		})
	}
}

func TestKeyAlgorithmErrors(t *testing.T) {
	ca := NewCA()

	_, err := ca.GenerateCACert(&CACSRInput{CommonName: "bad-alg", KeyAlgorithm: "dsa"})
	require.ErrorContains(t, err, "unsupported key algorithm")

	_, err = ca.GenerateCACert(&CACSRInput{
		CommonName:   "bad-size",
		KeyAlgorithm: KeyAlgorithmECDSA, KeySize: 1024,
	})
	require.ErrorContains(t, err, "unsupported ECDSA key size")

	caCert, err := ca.GenerateCACert(&CACSRInput{CommonName: "test CA"})
	require.NoError(t, err)
	require.NoError(t, ca.SetCACert(caCert))

	_, err = ca.GenerateAndSignNodeCert(&NodeCSRInput{CommonName: "bad-alg", KeyAlgorithm: "dsa"})
	require.ErrorContains(t, err, "unsupported key algorithm")

	_, err = ca.GenerateAndSignNodeCert(&NodeCSRInput{
		CommonName:   "bad-size",
		KeyAlgorithm: KeyAlgorithmECDSA,
		KeySize:      2048,
	})
	require.ErrorContains(t, err, "unsupported ECDSA key size")
}

func TestIsValidKeyAlgorithm(t *testing.T) {
	for alg, want := range map[string]bool{
		"":                true,
		KeyAlgorithmRSA:   true,
		KeyAlgorithmECDSA: true,
		"RSA":             false,
		"ECDSA":           false,
		"dsa":             false,
		"ed25519":         false,
		"ecdsa-secp256r1": false,
	} {
		assert.Equal(t, want, IsValidKeyAlgorithm(alg), "IsValidKeyAlgorithm(%q)", alg)
	}
}

func publicKeyBits(t *testing.T, pub crypto.PublicKey) int {
	t.Helper()

	switch k := pub.(type) {
	case *rsa.PublicKey:
		return k.N.BitLen()
	case *ecdsa.PublicKey:
		return k.Curve.Params().BitSize
	default:
		t.Fatalf("unexpected public key type %T", pub)
		return 0
	}
}

// The RSA subject key identifier is derived from the PKCS#1 encoding of the
// public key, and must not be switched to PKIX without a migration path.
func TestSubjectKeyIDRSAUsesPKCS1(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, defaultKeySize)
	require.NoError(t, err)

	got, err := subjectKeyID(&key.PublicKey)
	require.NoError(t, err)

	sum := sha256.Sum256(x509.MarshalPKCS1PublicKey(&key.PublicKey))
	assert.Equal(t, sum[:subjectKeyIDLength], got)
}

func TestKeyUsageExact(t *testing.T) {
	for _, tc := range []struct {
		name     string
		alg      string
		wantLeaf x509.KeyUsage
	}{
		{
			name:     "rsa",
			alg:      KeyAlgorithmRSA,
			wantLeaf: x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		},
		{
			name:     "ecdsa",
			alg:      KeyAlgorithmECDSA,
			wantLeaf: x509.KeyUsageDigitalSignature,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ca := NewCA()
			caCert, err := ca.GenerateCACert(&CACSRInput{
				CommonName:   "test CA",
				KeyAlgorithm: tc.alg,
			})
			require.NoError(t, err)
			require.NoError(t, ca.SetCACert(caCert))

			assert.Equal(t,
				x509.KeyUsageDigitalSignature|x509.KeyUsageCertSign,
				parseX509FromPEM(t, caCert.Cert).KeyUsage,
				"CA key usage",
			)

			leaf, err := ca.GenerateAndSignNodeCert(&NodeCSRInput{
				CommonName:   "n1.test.io",
				KeyAlgorithm: tc.alg,
			})
			require.NoError(t, err)

			assert.Equal(t, tc.wantLeaf, parseX509FromPEM(t, leaf.Cert).KeyUsage, "leaf key usage")
		})
	}
}

// The CA may be any supported algorithm independent of the node key, and an
// externally generated PKCS#8 ECDSA CA has to load the same way as a SEC1 one.
func TestExternalECDSACAAndMixedChains(t *testing.T) {
	for _, tc := range []struct {
		name    string
		caAlg   string
		leafAlg string
		pkcs8   bool
	}{
		{name: "ecdsa ca ecdsa leaf", caAlg: KeyAlgorithmECDSA, leafAlg: KeyAlgorithmECDSA},
		{name: "ecdsa ca rsa leaf", caAlg: KeyAlgorithmECDSA, leafAlg: KeyAlgorithmRSA},
		{name: "rsa ca ecdsa leaf", caAlg: KeyAlgorithmRSA, leafAlg: KeyAlgorithmECDSA},
		{
			name:    "pkcs8 ecdsa ca ecdsa leaf",
			caAlg:   KeyAlgorithmECDSA,
			leafAlg: KeyAlgorithmECDSA,
			pkcs8:   true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ca := NewCA()
			caCert, err := ca.GenerateCACert(&CACSRInput{
				CommonName:   "test CA",
				KeyAlgorithm: tc.caAlg,
			})
			require.NoError(t, err)

			caToLoad := &Certificate{
				Cert: caCert.Cert,
				Key:  caCert.Key,
			}
			if tc.pkcs8 {
				key, err := ssh.ParseRawPrivateKey(caCert.Key)
				require.NoError(t, err)

				der, err := x509.MarshalPKCS8PrivateKey(key)
				require.NoError(t, err)
				caToLoad.Key = pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})
			}

			require.NoError(t, ca.SetCACert(caToLoad))

			leaf, err := ca.GenerateAndSignNodeCert(&NodeCSRInput{
				CommonName:   "n1.test.io",
				Hosts:        []string{"n1.test.io"},
				KeyAlgorithm: tc.leafAlg,
			})
			require.NoError(t, err)

			caX509 := parseX509FromPEM(t, caCert.Cert)
			leafX509 := parseX509FromPEM(t, leaf.Cert)

			assert.Equal(t, caX509.SubjectKeyId, leafX509.AuthorityKeyId)

			roots := x509.NewCertPool()
			require.True(t, roots.AppendCertsFromPEM(caCert.Cert))
			_, err = leafX509.Verify(x509.VerifyOptions{
				Roots:     roots,
				DNSName:   "n1.test.io",
				KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
			})
			assert.NoError(t, err)
		})
	}
}
