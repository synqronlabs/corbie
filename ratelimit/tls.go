// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package ratelimit

import (
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"os"
	"strings"
)

// ValkeyTLSConfig builds the client TLS configuration for a Valkey endpoint.
//
// The production Valkey listener is encrypted with a private CA, so callers
// name that CA with tls_ca_file. An empty caFile leaves TLS off, which keeps the
// development and staging plaintext listeners working. A server-name override
// without a CA is rejected rather than silently disabling TLS.
func ValkeyTLSConfig(caFile, serverName string) (*tls.Config, error) {
	caFile = strings.TrimSpace(caFile)
	if caFile == "" {
		if strings.TrimSpace(serverName) != "" {
			return nil, fmt.Errorf("valkey tls_server_name requires tls_ca_file")
		}
		return nil, nil
	}
	pem, err := os.ReadFile(caFile)
	if err != nil {
		return nil, fmt.Errorf("read valkey CA file: %w", err)
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(pem) {
		return nil, fmt.Errorf("valkey CA file contains no PEM certificates")
	}
	return &tls.Config{
		RootCAs:    pool,
		ServerName: strings.TrimSpace(serverName),
		MinVersion: tls.VersionTLS12,
	}, nil
}
