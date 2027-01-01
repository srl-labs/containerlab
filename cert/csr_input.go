package cert

import "time"

// CACSRInput struct.
type CACSRInput struct {
	CommonName       string
	Country          string
	Locality         string
	Organization     string
	OrganizationUnit string
	Expiry           time.Duration
	// KeySize is the size of the key in bits. For the ecdsa algorithm it selects
	// the curve: 256 (P-256, the default), 384 (P-384) or 521 (P-521).
	KeySize int
	// KeyAlgorithm selects the private key algorithm: rsa (the default) or ecdsa.
	KeyAlgorithm string
}

// NodeCSRInput struct.
type NodeCSRInput struct {
	Hosts            []string
	CommonName       string
	Country          string
	Locality         string
	Organization     string
	OrganizationUnit string
	Expiry           time.Duration
	// KeySize is the size of the key in bits. For the ecdsa algorithm it selects
	// the curve: 256 (P-256, the default), 384 (P-384) or 521 (P-521).
	KeySize int
	// KeyAlgorithm selects the private key algorithm: rsa (the default) or ecdsa.
	KeyAlgorithm string
}
