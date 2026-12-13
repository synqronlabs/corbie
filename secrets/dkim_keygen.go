// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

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
	selector1, err := generateRSA2048DKIMKey()
	if err != nil {
		return DKIMKeyPairSet{}, err
	}
	selector2, err := generateRSA2048DKIMKey()
	if err != nil {
		return DKIMKeyPairSet{}, err
	}
	return DKIMKeyPairSet{
		Selector1PrivateKeyPEM: selector1.privateKeyPEM,
		Selector2PrivateKeyPEM: selector2.privateKeyPEM,
		Selector1TXT:           selector1.txt,
		Selector2TXT:           selector2.txt,
	}, nil
}

// GenerateRSA2048DKIMKey generates one fresh RSA-2048 DKIM key pair: its private key PEM and its
// TXT record. A rotation writes it to the standby selector.
func GenerateRSA2048DKIMKey() (privateKeyPEM, txt string, err error) {
	key, err := generateRSA2048DKIMKey()
	if err != nil {
		return "", "", err
	}
	return key.privateKeyPEM, key.txt, nil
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
