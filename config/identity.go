// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package config

import (
	"context"
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"time"

	"golang.org/x/net/publicsuffix"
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
	// SignUp says who may become a user by signing in for the first time.
	SignUp ControlPlaneIdentitySignUp `koanf:"sign_up"`
	// WebAuthn configures passkeys. Empty disables them.
	WebAuthn ControlPlaneIdentityWebAuthn `koanf:"webauthn"`
}

// ControlPlaneIdentityWebAuthn is the passkey relying party. RPID is the registrable domain every
// dashboard URL belongs to, and is permanent for the deployment: changing it invalidates every
// passkey.
type ControlPlaneIdentityWebAuthn struct {
	RPID   string `koanf:"rp_id"`
	RPName string `koanf:"rp_name"`
}

// The sign-up modes (docs/concepts/configuration.md; decided with the operator on 2026-12-13).
const (
	// SignUpOpen lets anyone the providers authenticate become a user.
	SignUpOpen = "open"
	// SignUpInvite lets a person become a user only with a pending invite to a verified address
	// they hold. It is the default.
	SignUpInvite = "invite"
	// SignUpDomains also lets a person whose verified address is at one of Domains become a user.
	SignUpDomains = "domains"
)

// ControlPlaneIdentitySignUp restricts who may become a user. In every mode an existing user signs
// in, and the first user of an installation with none may sign up.
type ControlPlaneIdentitySignUp struct {
	// Mode is open, invite, or domains; empty is invite.
	Mode string `koanf:"mode"`
	// Domains are the email domains domains mode admits, matched exactly: example.com admits
	// ops@example.com, not ops@mail.example.com.
	Domains []string `koanf:"domains"`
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
	// Issuer is the OIDC issuer discovery uses; for GitHub it is empty.
	Issuer string `koanf:"issuer"`
	// IssuerTemplate optionally names the issuers an ID token may carry, with {tenantid} standing
	// for one non-empty path-safe segment, as Microsoft's multi-tenant endpoint issues tokens.
	// Issuer remains the exact discovery issuer, so a template provider still names one.
	IssuerTemplate  string    `koanf:"issuer_template"`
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
	if err := resolveWebAuthn(&cfg, secure); err != nil {
		return cfg, err
	}
	signUp, err := resolveSignUp(cfg.SignUp)
	if err != nil {
		return cfg, err
	}
	cfg.SignUp = signUp
	return cfg, nil
}

// resolveSignUp checks the sign-up mode and normalizes its domains to lower case. Only domains mode
// takes domains, and it needs at least one.
func resolveSignUp(cfg ControlPlaneIdentitySignUp) (ControlPlaneIdentitySignUp, error) {
	mode := strings.ToLower(strings.TrimSpace(cfg.Mode))
	if mode == "" {
		mode = SignUpInvite
	}
	switch mode {
	case SignUpOpen, SignUpInvite:
		if len(cfg.Domains) > 0 {
			return cfg, fmt.Errorf("control_plane.identity.sign_up.domains applies only to mode %q", SignUpDomains)
		}
		return ControlPlaneIdentitySignUp{Mode: mode}, nil
	case SignUpDomains:
	default:
		return cfg, fmt.Errorf("control_plane.identity.sign_up.mode %q is not open, invite, or domains", cfg.Mode)
	}
	if len(cfg.Domains) == 0 {
		return cfg, fmt.Errorf("control_plane.identity.sign_up.domains must name at least one domain")
	}
	domains := make([]string, len(cfg.Domains))
	for i, raw := range cfg.Domains {
		domain := strings.ToLower(strings.TrimSpace(raw))
		if !signUpDomainPattern.MatchString(domain) {
			return cfg, fmt.Errorf("control_plane.identity.sign_up.domains[%d] %q is not a domain", i, raw)
		}
		domains[i] = domain
	}
	return ControlPlaneIdentitySignUp{Mode: mode, Domains: domains}, nil
}

// signUpDomainPattern is a domain of two or more labels: no wildcard, address, or port.
var signUpDomainPattern = regexp.MustCompile(`^(?:[a-z0-9](?:[a-z0-9-]*[a-z0-9])?\.)+[a-z0-9](?:[a-z0-9-]*[a-z0-9])?$`)

// resolveWebAuthn checks the passkey relying party: disabled when empty, otherwise both fields are
// required and the RP ID must be a registrable suffix of every dashboard URL's host. The RP ID is
// permanent; changing it invalidates every existing passkey.
func resolveWebAuthn(cfg *ControlPlaneIdentity, secure bool) error {
	rpID := strings.ToLower(strings.TrimSpace(cfg.WebAuthn.RPID))
	rpName := strings.TrimSpace(cfg.WebAuthn.RPName)
	if rpID == "" && rpName == "" {
		return nil
	}
	if rpID == "" {
		return fmt.Errorf("control_plane.identity.webauthn.rp_id must name the relying party ID")
	}
	if rpName == "" {
		rpName = "Corbie"
	}
	if err := checkRPID(rpID, secure); err != nil {
		return err
	}
	if err := checkDashboardSuffix(rpID, cfg.DashboardURLs); err != nil {
		return err
	}
	cfg.WebAuthn = ControlPlaneIdentityWebAuthn{RPID: rpID, RPName: rpName}
	return nil
}

// checkRPID refuses a value that cannot be a WebAuthn relying party ID: it must be a domain, not a
// URL, and not a public suffix. Development may use localhost.
func checkRPID(rpID string, secure bool) error {
	local := rpID == "localhost" && !secure
	if strings.ContainsAny(rpID, ":/ ") || (!strings.Contains(rpID, ".") && !local) {
		return fmt.Errorf("control_plane.identity.webauthn.rp_id must be a registrable domain without a scheme, port, or path")
	}
	if suffix, _ := publicsuffix.PublicSuffix(rpID); suffix == rpID && !local {
		return fmt.Errorf("control_plane.identity.webauthn.rp_id must not be a public suffix")
	}
	return nil
}

// checkDashboardSuffix refuses an RP ID that no dashboard URL's host is scoped to.
func checkDashboardSuffix(rpID string, urls []string) error {
	for i, raw := range urls {
		u, err := url.Parse(raw)
		if err != nil {
			return fmt.Errorf("control_plane.identity.dashboard_urls[%d]: %w", i, err)
		}
		host := strings.ToLower(u.Hostname())
		if host != rpID && !strings.HasSuffix(host, "."+rpID) {
			return fmt.Errorf("control_plane.identity.webauthn.rp_id %q is not a registrable suffix of dashboard_urls[%d] host %q", rpID, i, host)
		}
	}
	return nil
}

func resolveProvider(i int, p ControlPlaneIdentityProvider, secure bool) (ControlPlaneIdentityProvider, error) {
	key := fmt.Sprintf("control_plane.identity.providers[%d]", i)
	p.ID, p.Kind, p.Issuer, p.ClientID = strings.TrimSpace(p.ID), strings.TrimSpace(p.Kind), strings.TrimSpace(p.Issuer), strings.TrimSpace(p.ClientID)
	p.IssuerTemplate = strings.TrimSpace(p.IssuerTemplate)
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
		if p.IssuerTemplate != "" {
			if err := checkIssuerTemplate(key+".issuer_template", p.IssuerTemplate, secure); err != nil {
				return p, err
			}
		}
	case "github":
		if p.Issuer != "" {
			return p, fmt.Errorf("%s.issuer is not used for github", key)
		}
		if p.IssuerTemplate != "" {
			return p, fmt.Errorf("%s.issuer_template is not used for github", key)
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

// issuerTemplatePlaceholder stands for one tenant in an OIDC provider's issuer template.
const issuerTemplatePlaceholder = "{tenantid}"

// checkIssuerTemplate requires a whole-path-segment placeholder and an absolute, secure URL once
// the placeholder is filled.
func checkIssuerTemplate(key, template string, secure bool) error {
	if strings.Count(template, issuerTemplatePlaceholder) != 1 {
		return fmt.Errorf("%s must contain exactly one %s placeholder", key, issuerTemplatePlaceholder)
	}
	if !issuerTemplateIsSegment(template) {
		return fmt.Errorf("%s must place %s as a whole path segment", key, issuerTemplatePlaceholder)
	}
	return checkURL(key, strings.Replace(template, issuerTemplatePlaceholder, "tenant", 1), secure)
}

// issuerTemplateIsSegment reports whether the placeholder sits between path separators rather
// than inside the host, a path segment's text, the query, or the fragment.
func issuerTemplateIsSegment(template string) bool {
	at := strings.Index(template, issuerTemplatePlaceholder)
	scheme := strings.Index(template, "://")
	if scheme < 0 || at < 0 {
		return false
	}
	path := strings.IndexAny(template[scheme+3:], "/?#")
	if path < 0 {
		return false
	}
	path += scheme + 3
	end := at + len(issuerTemplatePlaceholder)
	return at > path && template[at-1] == '/' &&
		(end == len(template) || strings.ContainsRune("/?#", rune(template[end])))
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
