// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package config

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
)

// Accept configures the accept path that mta, submission, and outcomes share
// (core/docs/design/delivery.md, "Accepting a message"): the pod's scratch volume, its session cap,
// and the platform's own signing identity.
type Accept struct {
	Scratch AcceptScratch `koanf:"scratch"`
	// MaxSessions caps a pod's SMTP sessions. A new session past it is answered 421.
	MaxSessions int `koanf:"max_sessions"`
	// PlatformSigning is the identity the platform signs as: ARC on forwarded mail, the DSNs it
	// generates, and the SRS reverse paths of forwarded mail and the SRS returns it validates.
	PlatformSigning SMTPForwarding `koanf:"platform_signing"`
	// RelayGrants signs the grant accept puts in each smarthost relay task, without which an edge
	// agent cannot fetch the relay's credentials (core/docs/design/delivery.md, "Smarthost
	// relays"). The control plane verifies grants with the same ring.
	RelayGrants HMACKeyRing `koanf:"relay_grants"`
}

// AcceptScratch is the pod's own volume (an emptyDir) that a message is received into before it is
// stored in the spool.
type AcceptScratch struct {
	Dir string `koanf:"dir"`
	// MaxBytes caps what the pod's transactions hold in scratch at once. Past it, new sessions are
	// answered 421 until transactions finish.
	MaxBytes int64 `koanf:"max_bytes"`
}

// ResolveAccept validates the accept path's settings, once its secrets are resolved.
func ResolveAccept(cfg Accept) (Accept, error) {
	dir := strings.TrimSpace(cfg.Scratch.Dir)
	if dir == "" || filepath.Clean(dir) == "." {
		return cfg, fmt.Errorf("accept.scratch.dir must name a directory")
	}
	cfg.Scratch.Dir = filepath.Clean(dir)
	if cfg.Scratch.MaxBytes <= 0 {
		return cfg, fmt.Errorf("accept.scratch.max_bytes must be positive")
	}
	if cfg.MaxSessions <= 0 {
		return cfg, fmt.Errorf("accept.max_sessions must be positive")
	}
	signing, err := resolvePlatformSigning("accept.platform_signing", cfg.PlatformSigning)
	cfg.PlatformSigning = signing
	if err != nil {
		return cfg, err
	}
	cfg.RelayGrants.ActiveKID = strings.TrimSpace(cfg.RelayGrants.ActiveKID)
	for i := range cfg.RelayGrants.Keys {
		cfg.RelayGrants.Keys[i].KID = strings.TrimSpace(cfg.RelayGrants.Keys[i].KID)
	}
	return cfg, validateHMACSigning("", "accept.relay_grants", cfg.RelayGrants)
}

// ResolveAcceptSecrets reads the platform ARC and DSN keys, the SRS key ring, and the relay grant
// key ring.
func ResolveAcceptSecrets(ctx context.Context, provider SecretProvider, serviceName string, cfg Accept) (Accept, error) {
	signing, err := resolvePlatformSigningSecrets(ctx, provider, serviceName, "accept.platform_signing", cfg.PlatformSigning)
	cfg.PlatformSigning = signing
	if err != nil {
		return cfg, err
	}
	cfg.RelayGrants, err = ResolveHMACKeyRingSecrets(ctx, provider, serviceName, "accept.relay_grants", cfg.RelayGrants)
	return cfg, err
}

// normalizePlatformSigning trims the platform signing identifiers.
func normalizePlatformSigning(cfg SMTPForwarding) SMTPForwarding {
	cfg.Domain = strings.ToLower(strings.Trim(strings.TrimSpace(cfg.Domain), "."))
	cfg.ARC.Selector = strings.TrimSpace(cfg.ARC.Selector)
	cfg.DSN.Selector = strings.TrimSpace(cfg.DSN.Selector)
	cfg.ARC.AuthServID = strings.ToLower(strings.Trim(strings.TrimSpace(cfg.ARC.AuthServID), "."))
	return cfg
}

// resolvePlatformSigning checks the signing domain, the ARC and DSN signing keys, and the SRS key
// ring, defaulting the ARC authserv-id to the domain. label names the section in errors.
func resolvePlatformSigning(label string, cfg SMTPForwarding) (SMTPForwarding, error) {
	cfg = normalizePlatformSigning(cfg)
	if cfg.Domain == "" {
		return cfg, fmt.Errorf("%s.domain must not be empty", label)
	}
	if cfg.ARC.Selector == "" {
		return cfg, fmt.Errorf("%s.arc.selector must not be empty", label)
	}
	if cfg.ARC.AuthServID == "" {
		cfg.ARC.AuthServID = cfg.Domain
	}
	if cfg.DSN.Selector == "" {
		return cfg, fmt.Errorf("%s.dsn.selector must not be empty", label)
	}
	if strings.TrimSpace(cfg.DSN.PrivateKey) == "" {
		return cfg, fmt.Errorf("%s.dsn.private_key must not be empty after secret resolution", label)
	}
	if strings.TrimSpace(cfg.ARC.PrivateKey) == "" {
		return cfg, fmt.Errorf("%s.arc.private_key must not be empty after secret resolution", label)
	}
	cfg.SRS.ActiveKID = strings.TrimSpace(cfg.SRS.ActiveKID)
	for i := range cfg.SRS.Keys {
		cfg.SRS.Keys[i].KID = strings.TrimSpace(cfg.SRS.Keys[i].KID)
	}
	return cfg, validateHMACSigning("", label+".srs", cfg.SRS)
}

// resolvePlatformSigningSecrets reads the ARC and DSN private keys and the SRS key ring from their
// secret references.
func resolvePlatformSigningSecrets(ctx context.Context, provider SecretProvider, serviceName, label string, cfg SMTPForwarding) (SMTPForwarding, error) {
	if provider == nil {
		return cfg, fmt.Errorf("config: secret provider is nil")
	}
	if cfg.ARC.PrivateKeyRef.IsZero() {
		return cfg, fmt.Errorf("%s.arc.private_key_ref must be set", label)
	}
	privateKey, err := provider.ReadSecret(ctx, cfg.ARC.PrivateKeyRef, serviceName)
	if err != nil {
		return cfg, fmt.Errorf("%s.arc.private_key_ref: %w", label, err)
	}
	cfg.ARC.PrivateKey = privateKey
	if cfg.DSN.PrivateKeyRef.IsZero() {
		return cfg, fmt.Errorf("%s.dsn.private_key_ref must be set", label)
	}
	dsnPrivateKey, err := provider.ReadSecret(ctx, cfg.DSN.PrivateKeyRef, serviceName)
	if err != nil {
		return cfg, fmt.Errorf("%s.dsn.private_key_ref: %w", label, err)
	}
	cfg.DSN.PrivateKey = dsnPrivateKey
	cfg.SRS, err = ResolveHMACKeyRingSecrets(ctx, provider, serviceName, label+".srs", cfg.SRS)
	return cfg, err
}
