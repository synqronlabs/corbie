// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

// Package config loads application configuration through a two-phase boot sequence:
//
//  1. Bootstrap: read startup config from environment variables.
//     APP_* vars populate application settings (APP_ENV, APP_SERVICE_NAME,
//     APP_LOG_LEVEL, APP_CONFIG_FILE, APP_LOCAL_SECRET_FILE). Standard VAULT_* vars
//     (VAULT_ADDR, VAULT_TOKEN) are consumed directly by the Vault SDK. VAULT_KUBERNETES_ROLE
//     (with VAULT_KUBERNETES_MOUNT_PATH and VAULT_KUBERNETES_TOKEN_FILE) or VAULT_ROLE_ID and
//     VAULT_SECRET_ID choose how to log in, and VAULT_MOUNT_PATH how Vault-backed refs resolve.
//
//  2. Settings: load non-sensitive YAML settings and SecretRef pointers. Services
//     resolve sensitive values explicitly through a SecretProvider. Development
//     uses config.local.secrets.yaml; non-development uses HashiCorp Vault KV v2.
//
// The *App config is passed down via dependency injection; there is no global
// config singleton and service-level secrets are not merged into App by Load.
package config

import (
	"context"
	"fmt"
	"os"
	"strconv"
	"strings"

	"github.com/knadh/koanf/parsers/yaml"
	"github.com/knadh/koanf/providers/confmap"
	"github.com/knadh/koanf/providers/env/v2"
	"github.com/knadh/koanf/providers/file"
	"github.com/knadh/koanf/v2"
)

// Bootstrap holds the minimum config needed to start the application and reach
// Vault. All values are sourced exclusively from environment variables.
type Bootstrap struct {
	Env               string    `koanf:"env"`                 // APP_ENV
	ServiceName       string    `koanf:"service_name"`        // APP_SERVICE_NAME
	LogLevel          string    `koanf:"log_level"`           // APP_LOG_LEVEL
	ConfigFile        string    `koanf:"config_file"`         // APP_CONFIG_FILE
	ConfigOverlayFile string    `koanf:"config_overlay_file"` // APP_CONFIG_OVERLAY_FILE
	LocalSecretFile   string    `koanf:"local_secret_file"`   // APP_LOCAL_SECRET_FILE
	Vault             VaultBoot `koanf:"vault"`
}

// VaultBoot contains the Vault parameters not handled natively by the Vault SDK.
// VAULT_ADDR and VAULT_TOKEN are read directly by vaultapi.DefaultConfig().
// A service logs in with Kubernetes auth when KubernetesRole is set, with
// AppRole when RoleID is set, and otherwise uses VAULT_TOKEN; setting both
// methods is an error.
type VaultBoot struct {
	RoleID                string `koanf:"role_id"`                 // VAULT_ROLE_ID   — AppRole auth
	SecretID              string `koanf:"secret_id"`               // VAULT_SECRET_ID — AppRole auth
	KubernetesRole        string `koanf:"kubernetes_role"`         // VAULT_KUBERNETES_ROLE — Kubernetes auth
	KubernetesMountPath   string `koanf:"kubernetes_mount_path"`   // VAULT_KUBERNETES_MOUNT_PATH (default: "kubernetes")
	KubernetesTokenFile   string `koanf:"kubernetes_token_file"`   // VAULT_KUBERNETES_TOKEN_FILE (default: the pod's ServiceAccount token)
	MountPath             string `koanf:"mount_path"`              // VAULT_MOUNT_PATH (default: "secret")
	RenewIncrementSeconds int    `koanf:"renew_increment_seconds"` // VAULT_RENEW_INCREMENT_SECONDS (optional)
}

// App is the fully resolved configuration available after the boot sequence.
type App struct {
	Env             string          `koanf:"env"`
	ServiceName     string          `koanf:"service_name"`
	LogLevel        string          `koanf:"log_level"`
	DB              Database        `koanf:"db"`
	NATS            NATS            `koanf:"nats"`
	NATSTier        NATSTier        `koanf:"nats_client_tier"`
	ClickHouse      ClickHouse      `koanf:"clickhouse"`
	Accept          Accept          `koanf:"accept"`
	Etcd            Etcd            `koanf:"etcd"`
	SMTPSubmission  SMTPSubmission  `koanf:"smtp_submission"`
	SMTPMTA         SMTPMTA         `koanf:"smtp_mta"`
	ScriptHTTP      ScriptHTTP      `koanf:"script_http"`
	MailNotify      MailNotify      `koanf:"mail_notify"`
	S3Egress        S3Egress        `koanf:"s3_egress"`
	LedgerWriter    LedgerWriter    `koanf:"ledger_writer"`
	RawMessage      RawMessageHTTP  `koanf:"raw_message"`
	SMTPFeedback    SMTPFeedback    `koanf:"smtp_feedback"`
	Rspamd          Rspamd          `koanf:"rspamd"`
	ControlPlane    ControlPlane    `koanf:"control_plane"`
	Scheduler       Scheduler       `koanf:"scheduler"`
	NATSAuthCallout NATSAuthCallout `koanf:"nats_auth_callout"`
	Edge            Edge            `koanf:"edge"`
	Outcomes        Outcomes        `koanf:"outcomes"`
}

// ProbeServer controls an internal HTTP liveness/readiness endpoint.
type ProbeServer struct {
	Addr string `koanf:"addr"`
}

// ScriptHTTP guards routing-script calls (corbie.http) to registered endpoints.
// Loopback, private, link-local, multicast, unspecified, and reserved ranges
// are always refused; BlockedCIDRs adds ranges on top. AllowPrivateDestinations
// is for local development only and is rejected outside development and local. Timeouts and call
// budgets are compiled constants, not configuration.
type ScriptHTTP struct {
	AllowPrivateDestinations bool     `koanf:"allow_private_destinations"`
	BlockedCIDRs             []string `koanf:"blocked_cidrs"`
}

// allowsPrivateDestinations reports whether an environment may target private simulation endpoints.
// Development and local are local-only environments; staging and production must not.
func allowsPrivateDestinations(env string) bool {
	switch strings.ToLower(strings.TrimSpace(env)) {
	case "development", "local":
		return true
	default:
		return false
	}
}

// LoadBootstrap reads environment variables to build the minimum config needed
// to start the application. It is exported so services can inspect boot-time
// values (e.g. to label metrics with service_name) without a full Load call.
func LoadBootstrap() (*Bootstrap, error) {
	k := koanf.New(".")

	if err := k.Load(confmap.Provider(bootstrapDefaults, "."), nil); err != nil {
		return nil, fmt.Errorf("config: bootstrap defaults: %w", err)
	}

	// APP_ENV → env, APP_SERVICE_NAME → service_name, APP_LOG_LEVEL → log_level
	if err := k.Load(env.Provider(".", env.Opt{
		Prefix: "APP_",
		TransformFunc: func(key, value string) (string, any) {
			return strings.ToLower(strings.TrimPrefix(key, "APP_")), value
		},
	}), nil); err != nil {
		return nil, fmt.Errorf("config: APP_* env vars: %w", err)
	}

	// Load Vault-specific env vars explicitly; VAULT_ADDR and VAULT_TOKEN are
	// intentionally left for the Vault SDK to consume natively.
	vaultEnv := map[string]any{}
	for _, pair := range []struct{ envKey, cfgKey string }{
		{"VAULT_ROLE_ID", "vault.role_id"},
		{"VAULT_SECRET_ID", "vault.secret_id"},
		{"VAULT_KUBERNETES_ROLE", "vault.kubernetes_role"},
		{"VAULT_KUBERNETES_MOUNT_PATH", "vault.kubernetes_mount_path"},
		{"VAULT_KUBERNETES_TOKEN_FILE", "vault.kubernetes_token_file"},
		{"VAULT_MOUNT_PATH", "vault.mount_path"},
		{"VAULT_RENEW_INCREMENT_SECONDS", "vault.renew_increment_seconds"},
	} {
		if v := os.Getenv(pair.envKey); v != "" {
			vaultEnv[pair.cfgKey] = v
		}
	}
	if len(vaultEnv) > 0 {
		if err := k.Load(confmap.Provider(vaultEnv, "."), nil); err != nil {
			return nil, fmt.Errorf("config: VAULT_* env vars: %w", err)
		}
	}

	var b Bootstrap
	if err := k.Unmarshal("", &b); err != nil {
		return nil, fmt.Errorf("config: unmarshalling bootstrap: %w", err)
	}
	return &b, nil
}

// Load returns application settings without resolving sensitive values.
//
// APP_CONFIG_FILE can point to a YAML file in any environment. For development,
// the default file remains config.local.yaml and missing files are ignored for
// convenience. Sensitive values must be expressed as SecretRef values and
// resolved explicitly through a SecretProvider by the service that needs them.
//
// APP_CONFIG_OVERLAY_FILE optionally names a second YAML file loaded on top of
// the first. It exists so that replicas of one service that differ only in a
// small section can share the base config and override just that section, rather
// than duplicating the whole file per replica. It is required to exist when set.
//
// Pass "" for localFile to use APP_CONFIG_FILE or the development default.
func Load(ctx context.Context, localFile string) (*App, error) {
	_ = ctx
	k, boot, err := loadLayers(localFile, appDefaults)
	if err != nil {
		return nil, err
	}

	if k.Exists("control_plane.forwarding_verification") {
		return nil, fmt.Errorf("config: control_plane.forwarding_verification was renamed to control_plane.platform_mail; move enabled, confirmation_base_url, and the smtp block there, and move smtp.from_address up to from_address")
	}

	var cfg App
	if err := k.Unmarshal("", &cfg); err != nil {
		return nil, fmt.Errorf("config: unmarshalling: %w", err)
	}
	if err := rejectInlineSecrets(cfg); err != nil {
		return nil, err
	}
	if cfg.ScriptHTTP.AllowPrivateDestinations && !allowsPrivateDestinations(boot.Env) {
		return nil, fmt.Errorf("config: script_http.allow_private_destinations is only valid in development or local")
	}
	if cfg.Edge.Delivery.AllowPrivateDestinations && !allowsPrivateDestinations(boot.Env) {
		return nil, fmt.Errorf("config: edge.delivery.allow_private_destinations is only valid in development or local")
	}
	return &cfg, nil
}

// loadLayers reads the configuration in precedence order: the given defaults, the values the
// bootstrap phase resolved, the config file, and the overlay file.
func loadLayers(localFile string, defaults map[string]any) (*koanf.Koanf, *Bootstrap, error) {
	boot, err := LoadBootstrap()
	if err != nil {
		return nil, nil, err
	}

	k := koanf.New(".")

	if err := k.Load(confmap.Provider(defaults, "."), nil); err != nil {
		return nil, nil, fmt.Errorf("config: app defaults: %w", err)
	}

	// Carry bootstrap values forward so App reflects what was resolved at boot time.
	if err := k.Load(confmap.Provider(map[string]any{
		"env":          boot.Env,
		"service_name": boot.ServiceName,
		"log_level":    boot.LogLevel,
	}, "."), nil); err != nil {
		return nil, nil, fmt.Errorf("config: carrying bootstrap values: %w", err)
	}

	configFile := localFile
	if configFile == "" {
		configFile = strings.TrimSpace(boot.ConfigFile)
	}
	if configFile == "" && boot.Env == "development" {
		configFile = "config.local.yaml"
	}
	if configFile != "" {
		if err := loadConfigFile(k, configFile, boot.Env == "development"); err != nil {
			return nil, nil, err
		}
	}
	if overlayFile := strings.TrimSpace(boot.ConfigOverlayFile); overlayFile != "" {
		if err := loadConfigFile(k, overlayFile, false); err != nil {
			return nil, nil, err
		}
	}
	return k, boot, nil
}

func nonEmptyStrings(values []string) []string {
	if len(values) == 0 {
		return nil
	}
	out := values[:0]
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			out = append(out, value)
		}
	}
	return out
}

// loadConfigFile merges path into k. Development keeps the historical
// convenience of ignoring a missing config.local.yaml; other environments fail
// fast when an explicit config file is missing.
func loadConfigFile(k *koanf.Koanf, path string, optional bool) error {
	if _, err := os.Stat(path); os.IsNotExist(err) {
		if optional {
			return nil
		}
		return fmt.Errorf("config: %q does not exist", path)
	}
	if err := k.Load(file.Provider(path), yaml.Parser()); err != nil {
		return fmt.Errorf("config: loading %q: %w", path, err)
	}
	return nil
}

func rejectInlineSecrets(cfg App) error {
	var paths []string
	paths = appendInlineSecret(paths, "db.dsn", cfg.DB.DSN)
	paths = appendInlineSecret(paths, "nats.url", cfg.NATS.URL)
	paths = appendInlineSecret(paths, "nats_auth_callout.issuer_seed", cfg.NATSAuthCallout.IssuerSeed)
	paths = appendInlineSecret(paths, "nats_auth_callout.xkey_seed", cfg.NATSAuthCallout.XKeySeed)
	paths = appendInlineSecret(paths, "nats_auth_callout.valkey.password", cfg.NATSAuthCallout.Valkey.Password)
	paths = appendInlineSecret(paths, "nats_auth_callout.hub.issuer_seed", cfg.NATSAuthCallout.Hub.IssuerSeed)
	paths = appendInlineSecret(paths, "nats_auth_callout.hub.xkey_seed", cfg.NATSAuthCallout.Hub.XKeySeed)
	paths = appendInlineSecret(paths, "nats_auth_callout.hub.password", cfg.NATSAuthCallout.Hub.Password)
	paths = appendInlineSecret(paths, "nats.username", cfg.NATS.Username)
	paths = appendInlineSecret(paths, "nats.password", cfg.NATS.Password)
	paths = appendInlineSecret(paths, "nats_client_tier.url", cfg.NATSTier.URL)
	paths = appendInlineSecret(paths, "nats_client_tier.username", cfg.NATSTier.Username)
	paths = appendInlineSecret(paths, "nats_client_tier.password", cfg.NATSTier.Password)
	paths = appendInlineSecret(paths, "clickhouse.dsn", cfg.ClickHouse.DSN)
	paths = appendInlineSecret(paths, "etcd.password", cfg.Etcd.Password)
	// Unlike the others, the Rspamd password is not trimmed: whitespace alone is still inline.
	if cfg.Rspamd.ControllerPassword != "" {
		paths = append(paths, "rspamd.controller_password")
	}
	paths = appendInlineSecret(paths, "smtp_submission.reputation_throttle.valkey.password", cfg.SMTPSubmission.ReputationThrottle.Valkey.Password)
	paths = appendInlineSecret(paths, "smtp_submission.source_abuse.valkey.password", cfg.SMTPSubmission.SourceAbuse.Valkey.Password)
	paths = appendInlineSecret(paths, "smtp_mta.rate_limits.valkey.password", cfg.SMTPMTA.RateLimits.Valkey.Password)
	paths = appendInlineSecret(paths, "accept.platform_signing.arc.private_key", cfg.Accept.PlatformSigning.ARC.PrivateKey)
	paths = appendInlineSecret(paths, "accept.platform_signing.dsn.private_key", cfg.Accept.PlatformSigning.DSN.PrivateKey)
	paths = appendInlineKeySecrets(paths, "accept.platform_signing.srs", cfg.Accept.PlatformSigning.SRS.Keys)
	paths = appendInlineKeySecrets(paths, "accept.relay_grants", cfg.Accept.RelayGrants.Keys)
	paths = appendInlineSecret(paths, "control_plane.rate_limits.valkey.password", cfg.ControlPlane.RateLimits.Valkey.Password)
	paths = appendInlineSecret(paths, "control_plane.platform_mail.smtp.username", cfg.ControlPlane.PlatformMail.SMTP.Username)
	paths = appendInlineSecret(paths, "control_plane.platform_mail.smtp.password", cfg.ControlPlane.PlatformMail.SMTP.Password)
	paths = appendInlineKeySecrets(paths, "raw_message.signing", cfg.RawMessage.Signing.Keys)
	paths = appendInlineKeySecrets(paths, "mail_notify.signing", cfg.MailNotify.Signing.Keys)
	paths = appendInlineKeySecrets(paths, "smtp_feedback.one_click.signing", cfg.SMTPFeedback.OneClick.Signing.Keys)
	if len(paths) > 0 {
		return fmt.Errorf("config: inline secrets are not allowed; use secret refs for %s", strings.Join(paths, ", "))
	}
	return nil
}

// appendInlineSecret appends path when value holds an inline secret.
func appendInlineSecret(paths []string, path, value string) []string {
	if strings.TrimSpace(value) != "" {
		return append(paths, path)
	}
	return paths
}

// appendInlineKeySecrets appends ring.keys[i].secret for each key that holds an inline secret.
func appendInlineKeySecrets(paths []string, ring string, keys []HMACKey) []string {
	for i, key := range keys {
		paths = appendInlineSecret(paths, ring+".keys["+strconv.Itoa(i)+"].secret", key.Secret)
	}
	return paths
}
