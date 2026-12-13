// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

// Package clickhouse opens ClickHouse connections with the TLS trust a production
// deployment requires.
package clickhouse

import (
	"crypto/x509"
	"fmt"
	"os"
	"strings"

	chgo "github.com/ClickHouse/clickhouse-go/v2"
	chdriver "github.com/ClickHouse/clickhouse-go/v2/lib/driver"
)

// Options parses dsn and, when caFile is set, trusts that CA for the secure
// endpoint.
//
// The ClickHouse driver's DSN parser accepts secure, skip_verify, and
// tls_server_name but never sets RootCAs, so a secure endpoint whose
// certificate is signed by a private CA cannot be trusted through the DSN
// alone. caFile supplies that CA.
//
// caFile must be empty for an insecure DSN: a CA given there would be silently
// unused and would leave the connection plaintext.
func Options(dsn, caFile string) (*chgo.Options, error) {
	opts, err := chgo.ParseDSN(dsn)
	if err != nil {
		return nil, fmt.Errorf("parse clickhouse dsn: %w", err)
	}

	caFile = strings.TrimSpace(caFile)
	if caFile == "" {
		return opts, nil
	}
	if opts.TLS == nil {
		return nil, fmt.Errorf("clickhouse tls_ca_file requires a secure DSN")
	}
	pem, err := os.ReadFile(caFile)
	if err != nil {
		return nil, fmt.Errorf("read clickhouse CA file: %w", err)
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(pem) {
		return nil, fmt.Errorf("clickhouse CA file contains no PEM certificates")
	}
	opts.TLS.RootCAs = pool
	return opts, nil
}

// Open connects to ClickHouse and returns the native driver connection.
func Open(dsn, caFile string) (chdriver.Conn, error) {
	opts, err := Options(dsn, caFile)
	if err != nil {
		return nil, err
	}
	conn, err := chgo.Open(opts)
	if err != nil {
		return nil, fmt.Errorf("open clickhouse connection: %w", err)
	}
	return conn, nil
}
