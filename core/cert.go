package core

import (
	"fmt"

	"github.com/charmbracelet/log"
	clabcert "github.com/srl-labs/containerlab/cert"
)

// LoadOrGenerateCA loads the CA certificate from the storage, or generates a new one if it does not
// exist.
func (c *CLab) LoadOrGenerateCA(caCertInput *clabcert.CACSRInput) error {
	// try loading the CA cert, and if it fails, generate a new one
	caCertificate, err := c.Cert.LoadCaCert()
	if err != nil {
		// if loading certs failed, try to generate new RootCA
		caCertificate, err = c.Cert.GenerateCACert(caCertInput)
		if err != nil {
			return fmt.Errorf("failed generating new Root CA %v", err)
		}
		// store the root CA
		err = c.Cert.StoreCaCert(caCertificate)
		if err != nil {
			return err
		}
	}

	// set CA cert that was either loaded or generated
	err = c.Cert.SetCACert(caCertificate)
	if err != nil {
		return err
	}

	// a reused or external CA keeps its own algorithm. Warn about the mismatch so
	// the user does not assume the chain changed because they asked for another one.
	if caCertInput.KeyAlgorithm != "" {
		loadedAlg := c.Cert.CAKeyAlgorithm()
		if loadedAlg != "" && loadedAlg != caCertInput.KeyAlgorithm {
			log.Warnf(
				"CA certificate is loaded from %q and uses the %q key algorithm, "+
					"ignoring the requested certificate-authority key-algorithm %q",
				c.TopoPaths.CaCertAbsFilename(), loadedAlg, caCertInput.KeyAlgorithm,
			)
		}
	}

	return nil
}
