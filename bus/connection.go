// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package bus

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/nats-io/nats.go"
)

// ConnectionConfig contains all supported NATS connection settings.
type ConnectionConfig struct {
	URL           string
	Environment   string
	Timeout       time.Duration
	CredsFile     string
	InboxPrefix   string
	TLSCAFile     string
	TLSServerName string
	Username      string
	Password      string
}

// Connect validates cfg and connects to NATS without including credentials in
// returned errors. The environment selects the JetStream stream profile that
// bootstrap and verification use.
func Connect(cfg ConnectionConfig) (*Client, error) {
	profile, err := StreamProfileForEnvironment(cfg.Environment)
	if err != nil {
		return nil, err
	}
	opts, err := connectionOptions(cfg)
	if err != nil {
		return nil, err
	}
	return newClient(cfg.URL, cfg.Timeout, []string{cfg.Username, cfg.Password}, profile, opts...)
}

// ConnectCore connects a core-NATS client with the same transport options as
// Connect, for services that only subscribe and reply and therefore need no
// JetStream stream profile. Returned errors never include credentials.
func ConnectCore(cfg ConnectionConfig) (*nats.Conn, error) {
	opts, err := connectionOptions(cfg)
	if err != nil {
		return nil, err
	}
	timeout := cfg.Timeout
	if timeout <= 0 {
		timeout = 5 * time.Second
	}
	opts = append([]nats.Option{nats.Timeout(timeout)}, opts...)

	nc, err := nats.Connect(cfg.URL, opts...)
	if err != nil {
		return nil, connectionError(cfg.URL, err, cfg.Username, cfg.Password)
	}
	return nc, nil
}

func connectionOptions(cfg ConnectionConfig) ([]nats.Option, error) {
	credsFile := strings.TrimSpace(cfg.CredsFile)
	inboxPrefix := strings.TrimSpace(cfg.InboxPrefix)
	caFile := strings.TrimSpace(cfg.TLSCAFile)
	serverName := strings.TrimSpace(cfg.TLSServerName)
	username := strings.TrimSpace(cfg.Username)
	password := strings.TrimSpace(cfg.Password)

	if credsFile != "" && (username != "" || password != "") {
		return nil, fmt.Errorf("messaging: NATS credentials file and username/password are mutually exclusive")
	}
	if (username == "") != (password == "") {
		return nil, fmt.Errorf("messaging: NATS username and password must both be set")
	}

	opts := make([]nats.Option, 0, 3)
	if credsFile != "" {
		opts = append(opts, nats.UserCredentials(credsFile))
	} else if username != "" {
		opts = append(opts, nats.UserInfo(username, password))
	}
	if inboxPrefix != "" {
		inboxOption := nats.CustomInboxPrefix(inboxPrefix)
		validationOptions := nats.GetDefaultOptions()
		if err := inboxOption(&validationOptions); err != nil {
			return nil, fmt.Errorf("messaging: invalid NATS inbox prefix: %w", err)
		}
		opts = append(opts, inboxOption)
	}

	if caFile != "" || serverName != "" {
		tlsConfig := &tls.Config{
			MinVersion: tls.VersionTLS12,
			ServerName: serverName,
		}
		if caFile != "" {
			pem, err := os.ReadFile(caFile)
			if err != nil {
				return nil, fmt.Errorf("messaging: read NATS TLS CA file: %w", err)
			}
			pool := x509.NewCertPool()
			if !pool.AppendCertsFromPEM(pem) {
				return nil, fmt.Errorf("messaging: NATS TLS CA file contains no PEM certificates")
			}
			tlsConfig.RootCAs = pool
		}
		opts = append(opts, nats.Secure(tlsConfig))
	}
	return opts, nil
}

// OptionsFromCredsFile returns NATS connection options for optional
// user-credentials authentication.
func OptionsFromCredsFile(credsFile string) []nats.Option {
	credsFile = strings.TrimSpace(credsFile)
	if credsFile == "" {
		return nil
	}
	return []nats.Option{nats.UserCredentials(credsFile)}
}

func connectionError(rawURL string, err error, additionalSecrets ...string) error {
	endpoint, secrets := sanitizedEndpoint(rawURL)
	secrets = append(secrets, additionalSecrets...)
	message := err.Error()
	for _, secret := range secrets {
		if secret != "" {
			message = strings.ReplaceAll(message, secret, "[redacted]")
		}
	}
	return fmt.Errorf("messaging: connect %q: %w", endpoint, errors.New(message))
}

func sanitizedEndpoint(rawURL string) (string, []string) {
	trimmed := strings.TrimSpace(rawURL)
	parsed, err := url.Parse(trimmed)
	if err != nil || parsed.Host == "" {
		return "[redacted]", []string{trimmed}
	}

	secrets := []string{trimmed}
	if parsed.User != nil {
		secrets = append(secrets, parsed.User.Username())
		if password, ok := parsed.User.Password(); ok {
			secrets = append(secrets, password)
		}
	}
	for _, values := range parsed.Query() {
		secrets = append(secrets, values...)
	}
	if parsed.Fragment != "" {
		secrets = append(secrets, parsed.Fragment)
	}
	parsed.User = nil
	parsed.Path = ""
	parsed.RawPath = ""
	parsed.RawQuery = ""
	parsed.Fragment = ""
	return parsed.String(), secrets
}
