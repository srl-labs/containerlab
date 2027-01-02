package cert

import (
	"bytes"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"fmt"
	"io"
	"math/big"
	"net"
	"time"

	"golang.org/x/crypto/ssh"
)

const (
	defaultKeySize     = 2048
	serialNumberBits   = 128
	subjectKeyIDLength = 20
)

// Key algorithms a certificate key can be generated with. RSA is the default.
const (
	KeyAlgorithmRSA   = "rsa"
	KeyAlgorithmECDSA = "ecdsa"
)

// defaultECDSAKeySize is the key size, in bits, used when an ECDSA key is
// requested without an explicit key size. 256 bits is the P-256 curve.
const defaultECDSAKeySize = 256

// ecdsaCurves maps the accepted ECDSA key sizes to the curves they select.
var ecdsaCurves = map[int]elliptic.Curve{ //nolint:gochecknoglobals
	256: elliptic.P256(),
	384: elliptic.P384(),
	521: elliptic.P521(),
}

// IsValidKeyAlgorithm reports whether alg is a key algorithm containerlab can
// generate. An empty value selects the default algorithm.
func IsValidKeyAlgorithm(alg string) bool {
	switch alg {
	case "", KeyAlgorithmRSA, KeyAlgorithmECDSA:
		return true
	default:
		return false
	}
}

// IsValidKeySize reports whether size is a supported key size for alg. A zero
// or negative size selects the default key size of the algorithm. RSA accepts
// any size supported by crypto/rsa, regardless of its security.
func IsValidKeySize(alg string, size int) bool {
	if size <= 0 {
		return true
	}

	switch alg {
	case "", KeyAlgorithmRSA:
		return true
	case KeyAlgorithmECDSA:
		_, ok := ecdsaCurves[size]
		return ok
	default:
		return false
	}
}

// generatePrivateKey generates a private key of the requested algorithm and
// size. An empty algorithm and a zero size select the defaults of the algorithm.
func generatePrivateKey(r io.Reader, alg string, size int) (crypto.Signer, error) {
	switch alg {
	case "", KeyAlgorithmRSA:
		if size <= 0 {
			size = defaultKeySize
		}

		return rsa.GenerateKey(r, size)
	case KeyAlgorithmECDSA:
		if size <= 0 {
			size = defaultECDSAKeySize
		}

		curve, ok := ecdsaCurves[size]
		if !ok {
			return nil, fmt.Errorf(
				"unsupported ECDSA key size %d, supported sizes: 256, 384, 521",
				size,
			)
		}

		return ecdsa.GenerateKey(curve, r)
	default:
		return nil, fmt.Errorf(
			"unsupported key algorithm %q, supported algorithms: %s, %s",
			alg,
			KeyAlgorithmRSA,
			KeyAlgorithmECDSA,
		)
	}
}

// marshalPrivateKeyPEM PEM-encodes the private key, along with the PEM block
// type that matches the key algorithm.
func marshalPrivateKeyPEM(key crypto.Signer) (*bytes.Buffer, error) {
	buf := new(bytes.Buffer)

	switch k := key.(type) {
	case *ecdsa.PrivateKey:
		der, err := x509.MarshalECPrivateKey(k)
		if err != nil {
			return nil, fmt.Errorf("failed to marshal ECDSA private key: %w", err)
		}

		return buf, pem.Encode(buf, &pem.Block{Type: "EC PRIVATE KEY", Bytes: der})
	case *rsa.PrivateKey:
		return buf, pem.Encode(buf, &pem.Block{
			Type:  "RSA PRIVATE KEY",
			Bytes: x509.MarshalPKCS1PrivateKey(k),
		})
	default:
		return nil, fmt.Errorf("unsupported private key type %T", key)
	}
}

func generateSerialNumber(r io.Reader) (*big.Int, error) {
	limit := new(big.Int).Lsh(big.NewInt(1), serialNumberBits)
	serial, err := rand.Int(r, limit)
	if err != nil {
		return nil, fmt.Errorf("failed to generate certificate serial number: %w", err)
	}
	if serial.Sign() == 0 {
		serial.SetInt64(1)
	}

	return serial, nil
}

func subjectKeyID(pub crypto.PublicKey) ([]byte, error) {
	var der []byte

	switch k := pub.(type) {
	case *rsa.PublicKey:
		// RSA keys keep the PKCS#1 encoding their subject key identifiers were built from.
		der = x509.MarshalPKCS1PublicKey(k)
	default:
		var err error

		der, err = x509.MarshalPKIXPublicKey(pub)
		if err != nil {
			return nil, fmt.Errorf("failed to marshal public key: %w", err)
		}
	}

	sum := sha256.Sum256(der)

	return sum[:subjectKeyIDLength], nil
}

// keyUsageFor returns the leaf certificate key usage for the given public key.
// RSA keys get keyEncipherment for key transport, elliptic curve keys must not
// carry it (RFC 8813, updating RFC 5480).
func keyUsageFor(pub crypto.PublicKey) x509.KeyUsage {
	if _, ok := pub.(*ecdsa.PublicKey); ok {
		return x509.KeyUsageDigitalSignature
	}

	return x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment
}

// CA is a Certificate Authority.
type CA struct {
	key        crypto.PrivateKey
	cert       *x509.Certificate
	randReader io.Reader
}

// KeyAlgorithmOf reports the key algorithm containerlab uses to generate a key
// of the same family as pub, or an empty string for an unknown key type.
func KeyAlgorithmOf(pub crypto.PublicKey) string {
	switch pub.(type) {
	case *rsa.PublicKey:
		return KeyAlgorithmRSA
	case *ecdsa.PublicKey:
		return KeyAlgorithmECDSA
	default:
		return ""
	}
}

// CAKeyAlgorithm reports the key algorithm of the CA certificate that is
// currently set, or an empty string when no CA certificate is set.
func (ca *CA) CAKeyAlgorithm() string {
	if ca.cert == nil {
		return ""
	}

	return KeyAlgorithmOf(ca.cert.PublicKey)
}

// NewCA initializes a Certificate Authority.
func NewCA() *CA {
	return &CA{
		randReader: rand.Reader,
	}
}

func (ca *CA) randomReader() io.Reader {
	if ca.randReader != nil {
		return ca.randReader
	}

	return rand.Reader
}

// SetCACert sets the CA certificate with the provided certificate and key.
func (ca *CA) SetCACert(cert *Certificate) error {
	var err error

	// PEM to DER
	pbCert, _ := pem.Decode(cert.Cert)
	if pbCert == nil {
		return fmt.Errorf("failed to decode CA certificate PEM block")
	}

	// parse the Certificate
	ca.cert, err = x509.ParseCertificate(pbCert.Bytes)
	if err != nil {
		return err
	}

	// Parse the PrivateKey
	ca.key, err = ssh.ParseRawPrivateKey(cert.Key)
	if err != nil {
		return err
	}

	return nil
}

// GenerateCACert generates a CA certificate, key and CSR based on the provided input.
func (ca *CA) GenerateCACert(input *CACSRInput) (*Certificate, error) {
	now := time.Now()
	expiry := now.AddDate(1, 0, 0).Sub(now)
	if input.Expiry > 0 {
		expiry = input.Expiry
	}

	r := ca.randomReader()

	serial, err := generateSerialNumber(r)
	if err != nil {
		return nil, err
	}

	// generate key
	caPrivKey, err := generatePrivateKey(r, input.KeyAlgorithm, input.KeySize)
	if err != nil {
		return nil, err
	}

	ski, err := subjectKeyID(caPrivKey.Public())
	if err != nil {
		return nil, err
	}

	// prepare the certificate template
	certTemplate := &x509.Certificate{
		SerialNumber: serial,
		Subject: pkix.Name{
			CommonName:         input.CommonName,
			Country:            []string{input.Country},
			Locality:           []string{input.Locality},
			Organization:       []string{input.Organization},
			OrganizationalUnit: []string{input.OrganizationUnit},
		},
		NotBefore:    now,
		NotAfter:     now.Add(expiry),
		IsCA:         true,
		SubjectKeyId: ski,
		ExtKeyUsage: []x509.ExtKeyUsage{
			x509.ExtKeyUsageClientAuth,
			x509.ExtKeyUsageServerAuth,
		},
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
		BasicConstraintsValid: true,
	}

	// create the certificate
	caBytes, err := x509.CreateCertificate(
		rand.Reader,
		certTemplate,
		certTemplate,
		caPrivKey.Public(),
		caPrivKey,
	)
	if err != nil {
		return nil, err
	}

	// convert Certificate into PEM format
	caPEM := new(bytes.Buffer)
	if err := pem.Encode(caPEM, &pem.Block{
		Type:  "CERTIFICATE",
		Bytes: caBytes,
	}); err != nil {
		return nil, fmt.Errorf("failed to PEM-encode CA certificate: %w", err)
	}

	// convert Private Key into PEM format
	caPrivKeyPEM, err := marshalPrivateKeyPEM(caPrivKey)
	if err != nil {
		return nil, fmt.Errorf("failed to PEM-encode CA private key: %w", err)
	}

	// create the clab certificate struct
	clabCert := &Certificate{
		Cert: caPEM.Bytes(),
		Key:  caPrivKeyPEM.Bytes(),
	}

	return clabCert, nil
}

// GenerateAndSignNodeCert generates and signs a node certificate, key and CSR based on the provided
// input and signs it with the CA.
func (ca *CA) GenerateAndSignNodeCert(input *NodeCSRInput) (*Certificate, error) {
	if ca.cert == nil || ca.key == nil {
		return nil, fmt.Errorf(
			"CA certificate and key must be set before signing node certificates",
		)
	}

	// parse hosts from input to retrieve dns and ip SANs
	dns, ip := parseHostsInput(input.Hosts)

	now := time.Now()
	expiry := now.AddDate(1, 0, 0).Sub(now) // 1 year as default
	if input.Expiry > 0 {
		expiry = input.Expiry
	}

	r := ca.randomReader()

	serial, err := generateSerialNumber(r)
	if err != nil {
		return nil, err
	}

	newPrivKey, err := generatePrivateKey(r, input.KeyAlgorithm, input.KeySize)
	if err != nil {
		return nil, err
	}

	ski, err := subjectKeyID(newPrivKey.Public())
	if err != nil {
		return nil, err
	}

	certTemplate := &x509.Certificate{
		RawSubject:   []byte{},
		SerialNumber: serial,
		Subject: pkix.Name{
			Organization:       []string{input.Organization},
			OrganizationalUnit: []string{input.OrganizationUnit},
			CommonName:         input.CommonName,
			Country:            []string{input.Country},
			Locality:           []string{input.Locality},
		},
		DNSNames:              dns,
		IPAddresses:           ip,
		NotBefore:             now,
		NotAfter:              now.Add(expiry),
		BasicConstraintsValid: true,
		IsCA:                  false,
		SubjectKeyId:          ski,
		ExtKeyUsage: []x509.ExtKeyUsage{
			x509.ExtKeyUsageClientAuth,
			x509.ExtKeyUsageServerAuth,
		},
		KeyUsage: keyUsageFor(newPrivKey.Public()),
	}

	// create the certificate
	certBytes, err := x509.CreateCertificate(
		rand.Reader,
		certTemplate,
		ca.cert,
		newPrivKey.Public(),
		ca.key,
	)
	if err != nil {
		return nil, err
	}

	certPEM := new(bytes.Buffer)
	if err := pem.Encode(certPEM, &pem.Block{
		Type:  "CERTIFICATE",
		Bytes: certBytes,
	}); err != nil {
		return nil, fmt.Errorf("failed to PEM-encode node certificate: %w", err)
	}

	certPrivKeyPEM, err := marshalPrivateKeyPEM(newPrivKey)
	if err != nil {
		return nil, fmt.Errorf("failed to PEM-encode node private key: %w", err)
	}

	// create the clab certificate struct
	clabCert := &Certificate{
		Cert: certPEM.Bytes(),
		Key:  certPrivKeyPEM.Bytes(),
	}

	return clabCert, nil
}

func parseHostsInput(hosts []string) ([]string, []net.IP) {
	var dns []string
	var ip []net.IP

	for _, host := range hosts {
		if net.ParseIP(host) != nil {
			ip = append(ip, net.ParseIP(host))
		} else {
			dns = append(dns, host)
		}
	}

	return dns, ip
}
