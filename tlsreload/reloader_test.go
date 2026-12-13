// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package tlsreload

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"fmt"
	"log/slog"
	"maps"
	"math/big"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestReloaderRotatesCertificate(t *testing.T) {
	first := testSecret(t, "smtp.example.test", 1, time.Now().Add(time.Hour))
	second := testSecret(t, "smtp.example.test", 2, time.Now().Add(2*time.Hour))
	loader := &mutableLoader{secret: first}

	ctx, cancel := context.WithCancel(context.Background())
	reloader, err := New(ctx, testOptions(loader.Load))
	require.NoError(t, err)
	reloader.Start(ctx)
	t.Cleanup(func() {
		cancel()
		reloader.Close()
	})

	assert.Equal(t, int64(1), currentSerial(t, reloader))
	assert.Equal(t, uint16(tls.VersionTLS12), reloader.TLSConfig().MinVersion)
	loader.Set(second)
	require.Eventually(t, func() bool {
		serial, err := certificateSerial(reloader)
		return err == nil && serial == 2
	}, time.Second, time.Millisecond)
}

func TestReloaderRetainsCertificateWhenReplacementIsInvalid(t *testing.T) {
	first := testSecret(t, "smtp.example.test", 1, time.Now().Add(time.Hour))
	wrongHostname := testSecret(t, "other.example.test", 2, time.Now().Add(2*time.Hour))
	loader := &mutableLoader{secret: first}

	ctx, cancel := context.WithCancel(context.Background())
	reloader, err := New(ctx, testOptions(loader.Load))
	require.NoError(t, err)
	reloader.Start(ctx)
	t.Cleanup(func() {
		cancel()
		reloader.Close()
	})

	loader.Set(wrongHostname)
	require.Eventually(t, func() bool {
		return loader.Calls() >= 2
	}, time.Second, time.Millisecond)
	assert.Equal(t, int64(1), currentSerial(t, reloader))
}

func TestReloaderRotatesChangedCertificateChainWithSameLeaf(t *testing.T) {
	first := testSecret(t, "smtp.example.test", 1, time.Now().Add(time.Hour))
	replacement := maps.Clone(first)
	extra := testSecret(t, "intermediate.example.test", 2, time.Now().Add(2*time.Hour))
	replacement[certificatePEMKey] = first[certificatePEMKey].(string) + extra[certificatePEMKey].(string)
	loader := &mutableLoader{secret: first}

	ctx, cancel := context.WithCancel(context.Background())
	reloader, err := New(ctx, testOptions(loader.Load))
	require.NoError(t, err)
	reloader.Start(ctx)
	t.Cleanup(func() {
		cancel()
		reloader.Close()
	})

	loader.Set(replacement)
	require.Eventually(t, func() bool {
		certificate, err := reloader.TLSConfig().GetCertificate(nil)
		return err == nil && len(certificate.Certificate) == 2
	}, time.Second, time.Millisecond)
}

func TestReloaderStopsOnContextCancellation(t *testing.T) {
	loader := &mutableLoader{secret: testSecret(t, "smtp.example.test", 1, time.Now().Add(time.Hour))}
	ctx, cancel := context.WithCancel(context.Background())
	reloader, err := New(ctx, testOptions(loader.Load))
	require.NoError(t, err)
	reloader.Start(ctx)

	require.Eventually(t, func() bool {
		return loader.Calls() >= 2
	}, time.Second, time.Millisecond)
	cancel()
	select {
	case <-reloader.Done():
	case <-time.After(time.Second):
		t.Fatal("refresh loop did not stop after context cancellation")
	}
	calls := loader.Calls()
	time.Sleep(30 * time.Millisecond)
	assert.Equal(t, calls, loader.Calls())
	reloader.Close()
}

func TestNewRejectsInvalidInitialCertificate(t *testing.T) {
	valid := testSecret(t, "smtp.example.test", 1, time.Now().Add(time.Hour))
	differentKey := testSecret(t, "smtp.example.test", 2, time.Now().Add(time.Hour))
	tests := map[string]map[string]any{
		"missing fields": {},
		"mismatched key": {
			certificatePEMKey: valid[certificatePEMKey],
			privateKeyPEMKey:  differentKey[privateKeyPEMKey],
		},
		"wrong hostname": testSecret(t, "other.example.test", 1, time.Now().Add(time.Hour)),
		"expired":        testSecret(t, "smtp.example.test", 1, time.Now().Add(-time.Hour)),
	}
	for name, secret := range tests {
		t.Run(name, func(t *testing.T) {
			_, err := New(context.Background(), testOptions(func(context.Context) (map[string]any, error) {
				return secret, nil
			}))
			require.Error(t, err)
		})
	}
}

func testOptions(load SecretLoader) Options {
	return Options{
		Hostname:        "smtp.example.test",
		RefreshInterval: 10 * time.Millisecond,
		LoadSecret:      load,
		Logger:          slog.New(slog.DiscardHandler),
	}
}

func currentSerial(t *testing.T, reloader *Reloader) int64 {
	t.Helper()
	serial, err := certificateSerial(reloader)
	require.NoError(t, err)
	return serial
}

func certificateSerial(reloader *Reloader) (int64, error) {
	certificate, err := reloader.TLSConfig().GetCertificate(nil)
	if err != nil {
		return 0, err
	}
	if certificate.Leaf == nil {
		return 0, fmt.Errorf("certificate leaf is nil")
	}
	return certificate.Leaf.SerialNumber.Int64(), nil
}

type mutableLoader struct {
	mu     sync.Mutex
	secret map[string]any
	calls  int
}

func (l *mutableLoader) Load(context.Context) (map[string]any, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.calls++
	return l.secret, nil
}

func (l *mutableLoader) Set(secret map[string]any) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.secret = secret
}

func (l *mutableLoader) Calls() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.calls
}

func testSecret(t *testing.T, hostname string, serial int64, notAfter time.Time) map[string]any {
	t.Helper()
	privateKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	template := &x509.Certificate{
		SerialNumber:          big.NewInt(serial),
		Subject:               pkix.Name{CommonName: hostname},
		DNSNames:              []string{hostname},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              notAfter,
		KeyUsage:              x509.KeyUsageDigitalSignature,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
	}
	certificateDER, err := x509.CreateCertificate(rand.Reader, template, template, &privateKey.PublicKey, privateKey)
	require.NoError(t, err)
	privateKeyDER, err := x509.MarshalPKCS8PrivateKey(privateKey)
	require.NoError(t, err)
	return map[string]any{
		certificatePEMKey: string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: certificateDER})),
		privateKeyPEMKey:  string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: privateKeyDER})),
	}
}
