// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package config

import (
	"context"
	"fmt"
	"net/netip"
	"net/url"
	"strings"

	"corbie.sh/mail/mailaddr"
)

// ControlPlane holds the HTTP server settings for the control-plane API.
type ControlPlane struct {
	Addr          string                    `koanf:"addr"`
	RateLimits    ControlPlaneRateLimits    `koanf:"rate_limits"`
	DNS           ControlPlaneDNS           `koanf:"dns"`
	Identity      ControlPlaneIdentity      `koanf:"identity"`
	PlatformMail  ControlPlanePlatformMail  `koanf:"platform_mail"`
	ConnectedApps ControlPlaneConnectedApps `koanf:"connected_apps"`
	ClientAddress ControlPlaneClientAddress `koanf:"client_address"`
	// ForwardingVerification is the retired name of PlatformMail. It is read only
	// so a configuration that still uses the old section fails with a rename
	// instruction instead of silently dropping its settings.
	ForwardingVerification ControlPlaneLegacyForwardingVerification `koanf:"forwarding_verification"`
}

// ControlPlaneRateLimits configures distributed tenant API rate limiting.
type ControlPlaneRateLimits struct {
	Enabled bool                        `koanf:"enabled"`
	Backend string                      `koanf:"backend"`
	Valkey  ControlPlaneRateLimitValkey `koanf:"valkey"`
}

// ControlPlaneRateLimitValkey holds Valkey connection settings for API rate limiting.
type ControlPlaneRateLimitValkey struct {
	Addresses             []string  `koanf:"addresses"`
	Username              string    `koanf:"username"`
	Password              string    `koanf:"password"` // deprecated inline secret; rejected by Load.
	PasswordRef           SecretRef `koanf:"password_ref"`
	DB                    int       `koanf:"db"`
	KeyPrefix             string    `koanf:"key_prefix"`
	ConnectTimeoutSeconds int       `koanf:"connect_timeout_seconds"`
	// TLSCAFile names the CA that signs the Valkey server certificate. Empty
	// leaves the connection plaintext for the development and staging listeners.
	TLSCAFile string `koanf:"tls_ca_file"`
	// TLSServerName overrides the verified name when it differs from the dialed
	// address.
	TLSServerName string `koanf:"tls_server_name"`
}

// ControlPlanePlatformMail configures the platform's own transactional email:
// the messages Corbie sends to customers about their workspace, account, and
// mail service. They are sent as a platform identity and never through a
// customer listener, so they are not customer mail and carry no customer
// reputation.
type ControlPlanePlatformMail struct {
	Enabled bool `koanf:"enabled"`
	// FromAddress is the mailbox every message is sent as. It must belong to a
	// platform domain, never a customer domain.
	FromAddress string `koanf:"from_address"`
	// ReplyToAddress is the monitored mailbox a reply reaches. Several kinds
	// invite the recipient to reply, so it is required when enabled.
	ReplyToAddress string `koanf:"reply_to_address"`
	// SupportAddress is the address shown in every message footer.
	SupportAddress string `koanf:"support_address"`
	// DashboardBaseURL is the absolute base of the customer dashboard. A kind's
	// action link is built below it.
	DashboardBaseURL string `koanf:"dashboard_base_url"`
	// SiteBaseURL is the absolute base of the public site, which serves the
	// customer documentation under /docs/.
	SiteBaseURL string `koanf:"site_base_url"`
	// ConfirmationBaseURL is the dashboard page that consumes a forwarding
	// destination verification token. The token travels in the URL fragment, so
	// it never reaches an HTTP request log.
	ConfirmationBaseURL string                       `koanf:"confirmation_base_url"`
	SMTP                ControlPlanePlatformMailSMTP `koanf:"smtp"`
}

// ControlPlanePlatformMailSMTP configures the authenticated submission
// connection used to deliver platform mail.
type ControlPlanePlatformMailSMTP struct {
	Host string `koanf:"host"`
	Port int    `koanf:"port"`
	// TLSMode is starttls_required (start TLS on a port-587 session, and refuse
	// a server that does not negotiate it) or implicit_tls (connect with TLS,
	// typically port 465). There is no plaintext mode: credentials and message
	// content never cross an unprotected hop.
	TLSMode               string    `koanf:"tls_mode"`
	EHLOHostname          string    `koanf:"ehlo_hostname"`
	Username              string    `koanf:"username"` // deprecated inline secret; rejected by Load.
	Password              string    `koanf:"password"` // deprecated inline secret; rejected by Load.
	UsernameRef           SecretRef `koanf:"username_ref"`
	PasswordRef           SecretRef `koanf:"password_ref"`
	ConnectTimeoutSeconds int       `koanf:"connect_timeout_seconds"`
	ReadTimeoutSeconds    int       `koanf:"read_timeout_seconds"`
	WriteTimeoutSeconds   int       `koanf:"write_timeout_seconds"`
}

// ControlPlaneLegacyForwardingVerification is the retired shape of the platform
// mail section. Nothing reads its values; it exists so a configuration still
// using control_plane.forwarding_verification is rejected with a rename
// instruction rather than silently losing its settings.
type ControlPlaneLegacyForwardingVerification struct {
	Enabled             bool                                  `koanf:"enabled"`
	ConfirmationBaseURL string                                `koanf:"confirmation_base_url"`
	SMTP                ControlPlaneLegacyForwardingVerifSMTP `koanf:"smtp"`
}

// ControlPlaneLegacyForwardingVerifSMTP is the retired SMTP block of the
// platform mail section.
type ControlPlaneLegacyForwardingVerifSMTP struct {
	Host                  string    `koanf:"host"`
	Port                  int       `koanf:"port"`
	TLSMode               string    `koanf:"tls_mode"`
	EHLOHostname          string    `koanf:"ehlo_hostname"`
	FromAddress           string    `koanf:"from_address"`
	Username              string    `koanf:"username"` // deprecated inline secret; rejected by Load.
	Password              string    `koanf:"password"` // deprecated inline secret; rejected by Load.
	UsernameRef           SecretRef `koanf:"username_ref"`
	PasswordRef           SecretRef `koanf:"password_ref"`
	ConnectTimeoutSeconds int       `koanf:"connect_timeout_seconds"`
	ReadTimeoutSeconds    int       `koanf:"read_timeout_seconds"`
	WriteTimeoutSeconds   int       `koanf:"write_timeout_seconds"`
}

// ControlPlaneDNS holds domain-onboarding DNS publication settings.
type ControlPlaneDNS struct {
	PlatformZone             string   `koanf:"platform_zone"`
	InboundSMTPHostname      string   `koanf:"inbound_smtp_hostname"`
	AuthorizedSendingSources []string `koanf:"authorized_sending_sources"`
	RecordTTLSeconds         int      `koanf:"record_ttl_seconds"`
}

// ResolveControlPlane normalizes and validates the control-plane service
// settings for the given application environment.
func ResolveControlPlane(env string, cfg ControlPlane) (ControlPlane, error) {
	cfg.Addr = strings.TrimSpace(cfg.Addr)
	if cfg.Addr == "" {
		cfg.Addr = DefaultControlPlaneAddr
	}
	rateLimits, err := ResolveControlPlaneRateLimits(cfg.RateLimits)
	if err != nil {
		return cfg, err
	}
	cfg.RateLimits = rateLimits

	cfg.DNS.PlatformZone = strings.TrimSpace(cfg.DNS.PlatformZone)
	if cfg.DNS.PlatformZone == "" {
		cfg.DNS.PlatformZone = "corbie.mx"
	}
	cfg.DNS.InboundSMTPHostname = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(cfg.DNS.InboundSMTPHostname)), ".")
	if cfg.DNS.InboundSMTPHostname == "" {
		return cfg, fmt.Errorf("control_plane.dns.inbound_smtp_hostname must not be empty")
	}
	authorizedSources, err := normalizeAuthorizedSendingSources(cfg.DNS.AuthorizedSendingSources)
	if err != nil {
		return cfg, fmt.Errorf("control_plane.dns.authorized_sending_sources: %w", err)
	}
	cfg.DNS.AuthorizedSendingSources = authorizedSources
	if cfg.DNS.RecordTTLSeconds <= 0 {
		cfg.DNS.RecordTTLSeconds = 300
	}

	platformMail, err := ResolveControlPlanePlatformMail(env, cfg.PlatformMail, cfg.ForwardingVerification)
	if err != nil {
		return cfg, err
	}
	cfg.PlatformMail = platformMail
	cfg.ForwardingVerification = ControlPlaneLegacyForwardingVerification{}

	return cfg, nil
}

// ResolveControlPlanePlatformMail normalizes and validates the platform mail
// settings. It fails when the retired forwarding_verification section is still
// present, because a silently ignored section would leave platform mail
// unconfigured while the operator believes it is set up.
func ResolveControlPlanePlatformMail(env string, cfg ControlPlanePlatformMail, legacy ControlPlaneLegacyForwardingVerification) (ControlPlanePlatformMail, error) {
	if legacy != (ControlPlaneLegacyForwardingVerification{}) {
		return ControlPlanePlatformMail{}, fmt.Errorf("control_plane.forwarding_verification was renamed to control_plane.platform_mail; move enabled, confirmation_base_url, and the smtp block there, and move smtp.from_address up to from_address")
	}
	production := strings.EqualFold(strings.TrimSpace(env), "production")
	cfg = normalizePlatformMail(cfg)
	if !cfg.Enabled {
		return cfg, nil
	}
	if err := validatePlatformMailAddresses(cfg, production); err != nil {
		return cfg, err
	}
	return cfg, validatePlatformMailSMTP(cfg.SMTP)
}

// normalizePlatformMail trims the addresses and URLs and fills the SMTP client's defaults.
func normalizePlatformMail(cfg ControlPlanePlatformMail) ControlPlanePlatformMail {
	cfg.FromAddress = strings.TrimSpace(cfg.FromAddress)
	cfg.ReplyToAddress = strings.TrimSpace(cfg.ReplyToAddress)
	cfg.SupportAddress = strings.TrimSpace(cfg.SupportAddress)
	cfg.DashboardBaseURL = strings.TrimRight(strings.TrimSpace(cfg.DashboardBaseURL), "/")
	cfg.SiteBaseURL = strings.TrimRight(strings.TrimSpace(cfg.SiteBaseURL), "/")
	cfg.ConfirmationBaseURL = strings.TrimRight(strings.TrimSpace(cfg.ConfirmationBaseURL), "/")
	cfg.SMTP.Host = strings.TrimSpace(cfg.SMTP.Host)
	cfg.SMTP.TLSMode = strings.ToLower(strings.TrimSpace(cfg.SMTP.TLSMode))
	cfg.SMTP.EHLOHostname = strings.TrimSpace(cfg.SMTP.EHLOHostname)
	cfg.SMTP.Username = strings.TrimSpace(cfg.SMTP.Username)
	if cfg.SMTP.Port == 0 {
		cfg.SMTP.Port = 587
	}
	if cfg.SMTP.TLSMode == "" {
		cfg.SMTP.TLSMode = "starttls_required"
	}
	if cfg.SMTP.ConnectTimeoutSeconds <= 0 {
		cfg.SMTP.ConnectTimeoutSeconds = 10
	}
	if cfg.SMTP.ReadTimeoutSeconds <= 0 {
		cfg.SMTP.ReadTimeoutSeconds = 30
	}
	if cfg.SMTP.WriteTimeoutSeconds <= 0 {
		cfg.SMTP.WriteTimeoutSeconds = 30
	}
	return cfg
}

// validatePlatformMailAddresses checks the mailboxes and the base URLs that platform mail links to.
func validatePlatformMailAddresses(cfg ControlPlanePlatformMail, production bool) error {
	if _, parseErr := mailaddr.ParseMailbox(cfg.FromAddress); parseErr != nil {
		return fmt.Errorf("control_plane.platform_mail.from_address must be a valid mailbox: %w", parseErr)
	}
	if _, parseErr := mailaddr.ParseMailbox(cfg.ReplyToAddress); parseErr != nil {
		return fmt.Errorf("control_plane.platform_mail.reply_to_address must be a valid mailbox: %w", parseErr)
	}
	if _, parseErr := mailaddr.ParseMailbox(cfg.SupportAddress); parseErr != nil {
		return fmt.Errorf("control_plane.platform_mail.support_address must be a valid mailbox: %w", parseErr)
	}
	if err := requirePlatformMailBaseURL("dashboard_base_url", cfg.DashboardBaseURL, production, true); err != nil {
		return err
	}
	if err := requirePlatformMailBaseURL("site_base_url", cfg.SiteBaseURL, production, true); err != nil {
		return err
	}
	return requirePlatformMailBaseURL("confirmation_base_url", cfg.ConfirmationBaseURL, production, false)
}

// validatePlatformMailSMTP checks the submission client's settings when platform mail is enabled.
func validatePlatformMailSMTP(smtp ControlPlanePlatformMailSMTP) error {
	if smtp.Host == "" {
		return fmt.Errorf("control_plane.platform_mail.smtp.host must not be empty when enabled")
	}
	if smtp.Port < 1 || smtp.Port > 65535 {
		return fmt.Errorf("control_plane.platform_mail.smtp.port must be between 1 and 65535")
	}
	// Credentials and message content never cross an unprotected hop.
	// starttls_required starts TLS on the port-587 session and refuses a server
	// that does not negotiate it; implicit_tls is the port-465 form. A plaintext
	// mode is deliberately not offered.
	switch smtp.TLSMode {
	case "starttls_required", "implicit_tls":
	default:
		return fmt.Errorf("control_plane.platform_mail.smtp.tls_mode must be starttls_required or implicit_tls, not %q", smtp.TLSMode)
	}
	if smtp.EHLOHostname == "" {
		return fmt.Errorf("control_plane.platform_mail.smtp.ehlo_hostname must not be empty when enabled")
	}
	// The credentials are required, but only the scheduler resolves them: every
	// service loads this shared block and would otherwise fail startup on a secret
	// its own Vault policy cannot read and it never uses. The refs are the part every
	// caller can be held to; the scheduler turns an unresolvable or empty secret
	// into a fatal transport construction error before it serves traffic.
	if smtp.UsernameRef.IsZero() || smtp.PasswordRef.IsZero() {
		return fmt.Errorf("control_plane.platform_mail.smtp username_ref and password_ref must be set when enabled")
	}
	return nil
}

// requirePlatformMailBaseURL validates one configured base URL. A trailing path
// is allowed, but a userinfo, query, or fragment is not, because the sender
// appends its own path or fragment to it.
func requirePlatformMailBaseURL(key, raw string, production, allowHTTPSOnlyInProduction bool) error {
	if raw == "" {
		return fmt.Errorf("control_plane.platform_mail.%s must not be empty when enabled", key)
	}
	parsed, err := url.Parse(raw)
	if err != nil || !parsed.IsAbs() || parsed.Host == "" {
		return fmt.Errorf("control_plane.platform_mail.%s must be an absolute URL", key)
	}
	if parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" {
		return fmt.Errorf("control_plane.platform_mail.%s must not contain userinfo, a query, or a fragment", key)
	}
	if allowHTTPSOnlyInProduction && parsed.Scheme != "https" && production {
		return fmt.Errorf("control_plane.platform_mail.%s must use https in production", key)
	}
	if parsed.Scheme != "https" && parsed.Scheme != "http" {
		return fmt.Errorf("control_plane.platform_mail.%s must use http or https", key)
	}
	return nil
}

// ResolveControlPlaneRateLimits normalizes and validates distributed API rate-limit settings.
func ResolveControlPlaneRateLimits(cfg ControlPlaneRateLimits) (ControlPlaneRateLimits, error) {
	cfg.Backend = strings.ToLower(strings.TrimSpace(cfg.Backend))
	if cfg.Backend == "" {
		cfg.Backend = DefaultControlPlaneRateLimitBackend
	}
	if cfg.Backend != "valkey" {
		return cfg, fmt.Errorf("control_plane.rate_limits.backend must be valkey")
	}

	cfg.Valkey.Addresses = normalizeStringSlice(cfg.Valkey.Addresses)
	if len(cfg.Valkey.Addresses) == 0 {
		cfg.Valkey.Addresses = []string{DefaultControlPlaneRateLimitValkeyAddress}
	}
	cfg.Valkey.Username = strings.TrimSpace(cfg.Valkey.Username)
	cfg.Valkey.Password = strings.TrimSpace(cfg.Valkey.Password)
	cfg.Valkey.TLSCAFile = strings.TrimSpace(cfg.Valkey.TLSCAFile)
	cfg.Valkey.TLSServerName = strings.TrimSpace(cfg.Valkey.TLSServerName)
	cfg.Valkey.KeyPrefix = strings.Trim(strings.TrimSpace(cfg.Valkey.KeyPrefix), ":")
	if cfg.Valkey.KeyPrefix == "" {
		cfg.Valkey.KeyPrefix = DefaultControlPlaneRateLimitValkeyKeyPrefix
	}
	if cfg.Valkey.DB < 0 {
		return cfg, fmt.Errorf("control_plane.rate_limits.valkey.db must be non-negative")
	}
	if cfg.Valkey.ConnectTimeoutSeconds < 0 {
		return cfg, fmt.Errorf("control_plane.rate_limits.valkey.connect_timeout_seconds must be non-negative")
	}
	if cfg.Valkey.ConnectTimeoutSeconds == 0 {
		cfg.Valkey.ConnectTimeoutSeconds = DefaultControlPlaneRateLimitValkeyConnect
	}

	return cfg, nil
}

func normalizeAuthorizedSendingSources(values []string) ([]string, error) {
	if len(values) == 0 {
		return nil, fmt.Errorf("must contain at least one source")
	}
	if len(values) > 256 {
		return nil, fmt.Errorf("must contain no more than 256 sources")
	}

	parsed := make([]sendingSource, 0, len(values))
	seen := make(map[string]struct{}, len(values))
	for _, value := range values {
		source, err := parseSendingSource(value)
		if err != nil {
			return nil, err
		}
		if _, ok := seen[source.text]; ok {
			return nil, fmt.Errorf("duplicate source %q", source.text)
		}
		seen[source.text] = struct{}{}
		parsed = append(parsed, source)
	}
	if err := rejectOverlappingSendingSources(parsed); err != nil {
		return nil, err
	}

	normalized := make([]string, 0, len(parsed))
	for _, source := range parsed {
		normalized = append(normalized, source.text)
	}
	return normalized, nil
}

// sendingSource is one authorized sending source: a public IPv4 /22 or /24, or one public address.
type sendingSource struct {
	text   string
	addr   netip.Addr
	prefix netip.Prefix
}

// parseSendingSource parses one source into its canonical form.
func parseSendingSource(value string) (sendingSource, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return sendingSource{}, fmt.Errorf("sources must not be empty")
	}

	if strings.Contains(value, "/") {
		prefix, err := netip.ParsePrefix(value)
		if err != nil {
			return sendingSource{}, fmt.Errorf("parse %q: %w", value, err)
		}
		if !prefix.Addr().Is4() || (prefix.Bits() != 22 && prefix.Bits() != 24) {
			return sendingSource{}, fmt.Errorf("%q must be an IPv4 /22 or /24", value)
		}
		if prefix != prefix.Masked() {
			return sendingSource{}, fmt.Errorf("%q must use its canonical network address %q", value, prefix.Masked())
		}
		if err := validatePublicSendingAddr(prefix.Addr()); err != nil {
			return sendingSource{}, fmt.Errorf("%q: %w", value, err)
		}
		return sendingSource{text: prefix.String(), prefix: prefix}, nil
	}

	addr, err := netip.ParseAddr(value)
	if err != nil {
		return sendingSource{}, fmt.Errorf("parse %q: %w", value, err)
	}
	addr = addr.Unmap()
	if err := validatePublicSendingAddr(addr); err != nil {
		return sendingSource{}, fmt.Errorf("%q: %w", value, err)
	}
	return sendingSource{text: addr.String(), addr: addr}, nil
}

// rejectOverlappingSendingSources rejects two prefixes that overlap and an address that a prefix
// already covers.
func rejectOverlappingSendingSources(parsed []sendingSource) error {
	for i := range parsed {
		for j := i + 1; j < len(parsed); j++ {
			if err := checkSendingSourcePair(parsed[i], parsed[j]); err != nil {
				return err
			}
		}
	}
	return nil
}

// checkSendingSourcePair rejects left and right when they overlap or one covers the other.
func checkSendingSourcePair(left, right sendingSource) error {
	switch {
	case left.prefix.IsValid() && right.prefix.IsValid():
		if left.prefix.Overlaps(right.prefix) {
			return fmt.Errorf("sources %q and %q overlap", left.text, right.text)
		}
	case left.prefix.IsValid() && right.addr.IsValid():
		if left.prefix.Contains(right.addr) {
			return fmt.Errorf("source %q is already covered by %q", right.text, left.text)
		}
	case left.addr.IsValid() && right.prefix.IsValid():
		if right.prefix.Contains(left.addr) {
			return fmt.Errorf("source %q is already covered by %q", left.text, right.text)
		}
	}
	return nil
}

func validatePublicSendingAddr(addr netip.Addr) error {
	if !addr.IsValid() || !addr.IsGlobalUnicast() || addr.IsPrivate() ||
		addr.IsLoopback() || addr.IsLinkLocalUnicast() || addr.IsMulticast() ||
		addr.IsUnspecified() {
		return fmt.Errorf("must be a public unicast address")
	}
	return nil
}

func normalizeStringSlice(values []string) []string {
	normalized := make([]string, 0, len(values))
	seen := make(map[string]struct{}, len(values))
	for _, value := range values {
		value = strings.TrimSpace(value)
		if value == "" {
			continue
		}
		if _, ok := seen[value]; ok {
			continue
		}
		seen[value] = struct{}{}
		normalized = append(normalized, value)
	}
	return normalized
}

// ControlPlaneServiceName owns the control-plane-only secret references. It is the name of the
// corbie controlplane command, which reads its secrets under services/controlplane.
// Sibling services load the shared control-plane configuration but have no
// per-service copy of these secrets, so they must not resolve them.
const ControlPlaneServiceName = "controlplane"

// SchedulerServiceName owns the platform mail submission credentials. The scheduler sends the
// system mail queue, so it resolves control_plane.platform_mail.smtp under services/scheduler.
const SchedulerServiceName = "scheduler"

// ResolveControlPlaneSecrets fills control-plane credentials from the secret
// provider, rejecting inline secrets that bypass Vault-backed resolution.
func ResolveControlPlaneSecrets(ctx context.Context, provider SecretProvider, serviceName string, cfg ControlPlane) (ControlPlane, error) {
	if provider == nil {
		return cfg, fmt.Errorf("config: secret provider is nil")
	}
	if !cfg.RateLimits.Valkey.PasswordRef.IsZero() {
		password, err := provider.ReadSecret(ctx, cfg.RateLimits.Valkey.PasswordRef, serviceName)
		if err != nil {
			return cfg, fmt.Errorf("control_plane.rate_limits.valkey.password_ref: %w", err)
		}
		cfg.RateLimits.Valkey.Password = password
	}
	// The platform mail credentials belong to the scheduler, which sends the
	// system mail queue. Sibling services load the same shared config, so
	// resolving these here would make them read a per-service path that does not
	// exist.
	if serviceName == SchedulerServiceName {
		smtp, err := resolvePlatformMailSMTPSecrets(ctx, provider, serviceName, cfg.PlatformMail)
		cfg.PlatformMail.SMTP = smtp
		if err != nil {
			return cfg, err
		}
	}
	return cfg, nil
}

// resolvePlatformMailSMTPSecrets reads the platform-mail SMTP credentials when platform mail is
// enabled. On an error it returns what it filled before the failure, as the inline code did.
func resolvePlatformMailSMTPSecrets(ctx context.Context, provider SecretProvider, serviceName string, cfg ControlPlanePlatformMail) (ControlPlanePlatformMailSMTP, error) {
	smtp := cfg.SMTP
	if cfg.Enabled && !smtp.UsernameRef.IsZero() {
		username, err := provider.ReadSecret(ctx, smtp.UsernameRef, serviceName)
		if err != nil {
			return smtp, fmt.Errorf("control_plane.platform_mail.smtp.username_ref: %w", err)
		}
		smtp.Username = username
	}
	if cfg.Enabled && !smtp.PasswordRef.IsZero() {
		password, err := provider.ReadSecret(ctx, smtp.PasswordRef, serviceName)
		if err != nil {
			return smtp, fmt.Errorf("control_plane.platform_mail.smtp.password_ref: %w", err)
		}
		smtp.Password = password
	}
	return smtp, nil
}
