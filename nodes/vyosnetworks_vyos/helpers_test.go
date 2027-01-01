package vyosnetworks_vyos

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/pem"
	"testing"
)

// clab may hand Vy-os either an RSA (PKCS#1) or an elliptic curve (SEC1) private
// key; the node always needs a PKCS#8 key of the same algorithm back.
func TestPemToPKCS8(t *testing.T) {
	rsaKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}

	ecKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}

	ecDER, err := x509.MarshalECPrivateKey(ecKey)
	if err != nil {
		t.Fatal(err)
	}

	pkcs8DER, err := x509.MarshalPKCS8PrivateKey(ecKey)
	if err != nil {
		t.Fatal(err)
	}

	tests := map[string]struct {
		pemData     []byte
		wantType    string
		wantAlgoErr bool
	}{
		"rsa_pkcs1": {
			pemData: pem.EncodeToMemory(&pem.Block{
				Type:  "RSA PRIVATE KEY",
				Bytes: x509.MarshalPKCS1PrivateKey(rsaKey),
			}),
			wantType: "RSA",
		},
		"ecdsa_sec1": {
			pemData:  pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: ecDER}),
			wantType: "ECDSA",
		},
		"ecdsa_pkcs8": {
			pemData:  pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: pkcs8DER}),
			wantType: "ECDSA",
		},
	}

	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			got, err := pemToPKCS8(context.Background(), tc.pemData)
			if err != nil {
				t.Fatal(err)
			}

			block, _ := pem.Decode(got)
			if block == nil || block.Type != "PRIVATE KEY" {
				t.Fatalf("expected a PRIVATE KEY PEM block, got %v", block)
			}

			key, err := x509.ParsePKCS8PrivateKey(block.Bytes)
			if err != nil {
				t.Fatal(err)
			}

			switch tc.wantType {
			case "RSA":
				pk, ok := key.(*rsa.PrivateKey)
				if !ok {
					t.Fatalf("key type = %T, want *rsa.PrivateKey", key)
				}

				if pk.N.Cmp(rsaKey.N) != 0 {
					t.Fatal("RSA key changed during conversion")
				}
			case "ECDSA":
				pk, ok := key.(*ecdsa.PrivateKey)
				if !ok {
					t.Fatalf("key type = %T, want *ecdsa.PrivateKey", key)
				}

				if pk.Curve != elliptic.P256() || pk.D.Cmp(ecKey.D) != 0 {
					t.Fatal("ECDSA key changed during conversion")
				}
			}
		})
	}
}
