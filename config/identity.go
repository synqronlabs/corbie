package config

import (
	"context"
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"time"
)

// ControlPlaneIdentity configures sign-in (docs/design/identity.md, decided with the operator on
// 2026-11-30). Only the control plane reads it.
type ControlPlaneIdentity struct {
	// PublicURL is the control plane's own base URL, which providers redirect back to.
	PublicURL string `koanf:"public_url"`
	// DashboardURLs are the exact URLs sign-in may return the browser to.
	DashboardURLs []string                       `koanf:"dashboard_urls"`
	Sessions      ControlPlaneIdentitySessions   `koanf:"sessions"`
	Providers     []ControlPlaneIdentityProvider `koanf:"providers"`
}

// ControlPlaneIdentitySessions are the session lifetimes; zero takes the defaults, 720 and 168
// hours.
type ControlPlaneIdentitySessions struct {
	AbsoluteHours int `koanf:"absolute_hours"`
	IdleHours     int `koanf:"idle_hours"`
}

// ControlPlaneIdentityProvider is one way to sign in.
type ControlPlaneIdentityProvider struct {
	ID          string `koanf:"id"`
	Kind        string `koanf:"kind"`
	DisplayName string `koanf:"display_name"`
	// Issuer is the OIDC issuer; for GitHub it is empty.
	Issuer          string    `koanf:"issuer"`
	ClientID        string    `koanf:"client_id"`
	ClientSecretRef SecretRef `koanf:"client_secret_ref"`
	Scopes          []string  `koanf:"scopes"`
	// ClientSecret is resolved from ClientSecretRef and never read from configuration.
	ClientSecret string `koanf:"-"`
}

// Absolute is the session's absolute lifetime.
func (s ControlPlaneIdentitySessions) Absolute() time.Duration {
	return time.Duration(s.AbsoluteHours) * time.Hour
}

// Idle is the session's idle timeout.
func (s ControlPlaneIdentitySessions) Idle() time.Duration {
	return time.Duration(s.IdleHours) * time.Hour
}

var providerIDPattern = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]*[a-z0-9])?$`)

// ResolveControlPlaneIdentity checks the sign-in configuration the control plane needs: its public
// URL, at least one dashboard URL and one provider, each provider's kind and credentials, and
// HTTPS outside development.
func ResolveControlPlaneIdentity(env string, cfg ControlPlaneIdentity) (ControlPlaneIdentity, error) {
	secure := !strings.EqualFold(strings.TrimSpace(env), "development")
	cfg.PublicURL = strings.TrimSuffix(strings.TrimSpace(cfg.PublicURL), "/")
	if err := checkURL("control_plane.identity.public_url", cfg.PublicURL, secure); err != nil {
		return cfg, err
	}
	if len(cfg.DashboardURLs) == 0 {
		return cfg, fmt.Errorf("control_plane.identity.dashboard_urls must name at least one URL")
	}
	for i, raw := range cfg.DashboardURLs {
		cfg.DashboardURLs[i] = strings.TrimSpace(raw)
		if err := checkURL(fmt.Sprintf("control_plane.identity.dashboard_urls[%d]", i), cfg.DashboardURLs[i], secure); err != nil {
			return cfg, err
		}
	}
	if cfg.Sessions.AbsoluteHours < 0 || cfg.Sessions.IdleHours < 0 {
		return cfg, fmt.Errorf("control_plane.identity.sessions must not be negative")
	}
	if len(cfg.Providers) == 0 {
		return cfg, fmt.Errorf("control_plane.identity.providers must name at least one provider")
	}
	seen := map[string]bool{}
	for i := range cfg.Providers {
		p, err := resolveProvider(i, cfg.Providers[i], secure)
		if err != nil {
			return cfg, err
		}
		if seen[p.ID] {
			return cfg, fmt.Errorf("control_plane.identity.providers[%d].id %q repeats", i, p.ID)
		}
		seen[p.ID] = true
		cfg.Providers[i] = p
	}
	return cfg, nil
}

func resolveProvider(i int, p ControlPlaneIdentityProvider, secure bool) (ControlPlaneIdentityProvider, error) {
	key := fmt.Sprintf("control_plane.identity.providers[%d]", i)
	p.ID, p.Kind, p.Issuer, p.ClientID = strings.TrimSpace(p.ID), strings.TrimSpace(p.Kind), strings.TrimSpace(p.Issuer), strings.TrimSpace(p.ClientID)
	if !providerIDPattern.MatchString(p.ID) || len(p.ID) > 63 {
		return p, fmt.Errorf("%s.id must be lowercase letters, digits, and inner hyphens", key)
	}
	if p.DisplayName = strings.TrimSpace(p.DisplayName); p.DisplayName == "" {
		p.DisplayName = p.ID
	}
	switch p.Kind {
	case "oidc":
		if err := checkURL(key+".issuer", p.Issuer, secure); err != nil {
			return p, err
		}
	case "github":
		if p.Issuer != "" {
			return p, fmt.Errorf("%s.issuer is not used for github", key)
		}
	default:
		return p, fmt.Errorf("%s.kind must be oidc or github", key)
	}
	if p.ClientID == "" {
		return p, fmt.Errorf("%s.client_id must not be empty", key)
	}
	if p.ClientSecretRef.IsZero() {
		return p, fmt.Errorf("%s.client_secret_ref must name the client secret", key)
	}
	return p, nil
}

// checkURL requires an absolute URL with a host, HTTPS when secure.
func checkURL(key, raw string, secure bool) error {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") {
		return fmt.Errorf("%s must be an absolute http or https URL", key)
	}
	if secure && u.Scheme != "https" {
		return fmt.Errorf("%s must use https outside development", key)
	}
	return nil
}

// ResolveControlPlaneIdentitySecrets reads each provider's client secret.
func ResolveControlPlaneIdentitySecrets(ctx context.Context, provider SecretProvider, serviceName string, cfg ControlPlaneIdentity) (ControlPlaneIdentity, error) {
	if provider == nil {
		return cfg, fmt.Errorf("config: secret provider is nil")
	}
	for i, p := range cfg.Providers {
		secret, err := provider.ReadSecret(ctx, p.ClientSecretRef, serviceName)
		if err != nil {
			return cfg, fmt.Errorf("control_plane.identity.providers[%d].client_secret_ref: %w", i, err)
		}
		cfg.Providers[i].ClientSecret = secret
	}
	return cfg, nil
}
