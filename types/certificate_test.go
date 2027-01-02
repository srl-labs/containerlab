package types

import (
	"testing"
	"time"

	"gopkg.in/yaml.v2"
)

func TestCertificateConfigYAML_KeyAlgorithm(t *testing.T) {
	var n NodeDefinition
	err := yaml.UnmarshalStrict([]byte(`
kind: linux
certificate:
  issue: true
  key-algorithm: ecdsa
  key-size: 256
  validity-duration: 1h
`), &n)
	if err != nil {
		t.Fatal(err)
	}

	if n.Certificate == nil {
		t.Fatal("certificate config was not parsed")
	}

	if got, want := n.Certificate.KeyAlgorithm, "ecdsa"; got != want {
		t.Fatalf("KeyAlgorithm = %q, want %q", got, want)
	}

	if got, want := n.Certificate.KeySize, 256; got != want {
		t.Fatalf("KeySize = %d, want %d", got, want)
	}
}

func TestCertificateConfigMerge_KeyAlgorithm(t *testing.T) {
	tests := map[string]struct {
		base *CertificateConfig
		over *CertificateConfig
		want string
	}{
		"unset_in_override_keeps_base": {
			base: &CertificateConfig{KeyAlgorithm: "ecdsa"},
			over: &CertificateConfig{KeySize: 384},
			want: "ecdsa",
		},
		"set_in_override_wins": {
			base: &CertificateConfig{KeyAlgorithm: "rsa"},
			over: &CertificateConfig{KeyAlgorithm: "ecdsa"},
			want: "ecdsa",
		},
		"nil_override_keeps_base": {
			base: &CertificateConfig{KeyAlgorithm: "ecdsa"},
			over: nil,
			want: "ecdsa",
		},
		"nothing_set_stays_empty": {
			base: &CertificateConfig{},
			over: &CertificateConfig{ValidityDuration: time.Hour},
			want: "",
		},
	}

	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			if got := tc.base.Merge(tc.over).KeyAlgorithm; got != tc.want {
				t.Fatalf("KeyAlgorithm = %q, want %q", got, tc.want)
			}
		})
	}
}

// The key algorithm is resolved through the same hierarchy as the other
// certificate parameters: defaults, kind, group, node.
func TestGetCertificateConfigKeyAlgorithmHierarchy(t *testing.T) {
	topo := &Topology{
		Defaults: &NodeDefinition{
			Certificate: &CertificateConfig{KeyAlgorithm: "rsa"},
		},
		Kinds: map[string]*NodeDefinition{
			"linux": {
				Certificate: &CertificateConfig{KeyAlgorithm: "ecdsa"},
			},
		},
		Groups: map[string]*NodeDefinition{
			"grp": {
				Certificate: &CertificateConfig{KeyAlgorithm: "ecdsa"},
			},
		},
		Nodes: map[string]*NodeDefinition{
			"inherits": {
				Kind: "linux",
			},
			"overrides": {
				Kind:  "linux",
				Group: "grp",
				Certificate: &CertificateConfig{
					KeyAlgorithm: "rsa",
				},
			},
		},
	}

	if got, want := topo.GetCertificateConfig("inherits").KeyAlgorithm, "ecdsa"; got != want {
		t.Fatalf("inherited KeyAlgorithm = %q, want %q", got, want)
	}

	if got, want := topo.GetCertificateConfig("overrides").KeyAlgorithm, "rsa"; got != want {
		t.Fatalf("overridden KeyAlgorithm = %q, want %q", got, want)
	}
}

func TestCertificateAuthorityYAML_KeyAlgorithm(t *testing.T) {
	var s Settings
	err := yaml.UnmarshalStrict([]byte(`
certificate-authority:
  key-algorithm: ecdsa
  key-size: 256
`), &s)
	if err != nil {
		t.Fatal(err)
	}

	if s.CertificateAuthority == nil {
		t.Fatal("certificate authority settings were not parsed")
	}

	if got, want := s.CertificateAuthority.KeyAlgorithm, "ecdsa"; got != want {
		t.Fatalf("KeyAlgorithm = %q, want %q", got, want)
	}
}

// The strict parser accepts an unknown algorithm value, and it is the explicit
// validation, not the parser, that rejects it.
func TestCertificateConfigYAML_UnsupportedKeyAlgorithmIsParsed(t *testing.T) {
	var n NodeDefinition
	if err := yaml.UnmarshalStrict([]byte(`
certificate:
  key-algorithm: dsa
`), &n); err != nil {
		t.Fatalf("the strict parser should accept the field, validation is elsewhere: %v", err)
	}

	if got, want := n.Certificate.KeyAlgorithm, "dsa"; got != want {
		t.Fatalf("KeyAlgorithm = %q, want %q", got, want)
	}
}
