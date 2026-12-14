package cert

import (
	"bytes"
	"crypto"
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

func subjectKeyID(pub *rsa.PublicKey) []byte {
	sum := sha256.Sum256(x509.MarshalPKCS1PublicKey(pub))
	return sum[:subjectKeyIDLength]
}

// CA is a Certificate Authority.
type CA struct {
	key        crypto.PrivateKey
	cert       *x509.Certificate
	randReader io.Reader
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
	keysize := defaultKeySize
	if input.KeySize > 0 {
		keysize = input.KeySize
	}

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
	caPrivKey, err := rsa.GenerateKey(r, keysize)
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
		SubjectKeyId: subjectKeyID(&caPrivKey.PublicKey),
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
		&caPrivKey.PublicKey,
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
	caPrivKeyPEM := new(bytes.Buffer)
	if err := pem.Encode(caPrivKeyPEM, &pem.Block{
		Type:  "RSA PRIVATE KEY",
		Bytes: x509.MarshalPKCS1PrivateKey(caPrivKey),
	}); err != nil {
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

	keysize := defaultKeySize
	if input.KeySize > 0 {
		keysize = input.KeySize
	}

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

	newPrivKey, err := rsa.GenerateKey(r, keysize)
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
		SubjectKeyId:          subjectKeyID(&newPrivKey.PublicKey),
		ExtKeyUsage: []x509.ExtKeyUsage{
			x509.ExtKeyUsageClientAuth,
			x509.ExtKeyUsageServerAuth,
		},
		KeyUsage: x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
	}

	// create the certificate
	certBytes, err := x509.CreateCertificate(
		rand.Reader,
		certTemplate,
		ca.cert,
		&newPrivKey.PublicKey,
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

	certPrivKeyPEM := new(bytes.Buffer)
	if err := pem.Encode(certPrivKeyPEM, &pem.Block{
		Type:  "RSA PRIVATE KEY",
		Bytes: x509.MarshalPKCS1PrivateKey(newPrivKey),
	}); err != nil {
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
