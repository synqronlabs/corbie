package secrets

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/pem"
	"fmt"

	"github.com/synqronlabs/raven/dkim"
)

// GenerateRSA2048DKIMKeyPairSet generates two fresh RSA-2048 DKIM key pairs
// with their TXT records for a new domain.
func GenerateRSA2048DKIMKeyPairSet() (DKIMKeyPairSet, error) {
	mxr1, err := generateRSA2048DKIMKey()
	if err != nil {
		return DKIMKeyPairSet{}, err
	}
	mxr2, err := generateRSA2048DKIMKey()
	if err != nil {
		return DKIMKeyPairSet{}, err
	}
	return DKIMKeyPairSet{MXR1PrivateKeyPEM: mxr1.privateKeyPEM, MXR2PrivateKeyPEM: mxr2.privateKeyPEM, MXR1TXT: mxr1.txt, MXR2TXT: mxr2.txt}, nil
}

type generatedDKIMKey struct{ privateKeyPEM, txt string }

func generateRSA2048DKIMKey() (generatedDKIMKey, error) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		return generatedDKIMKey{}, fmt.Errorf("generate RSA DKIM key: %w", err)
	}
	privateKeyPEM := string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)}))
	txt, err := (&dkim.Record{Version: "DKIM1", Key: "rsa", PublicKey: &key.PublicKey}).ToTXT()
	if err != nil {
		return generatedDKIMKey{}, fmt.Errorf("build DKIM TXT record: %w", err)
	}
	return generatedDKIMKey{privateKeyPEM: privateKeyPEM, txt: txt}, nil
}
