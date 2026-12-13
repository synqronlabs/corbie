// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package config

// SMTPForwarding configures the platform identity used when Corbie forwards
// inbound mail. The same domain is used for ARC sealing and SRS reverse paths.
type SMTPForwarding struct {
	Domain string            `koanf:"domain"`
	ARC    SMTPForwardingARC `koanf:"arc"`
	DSN    SMTPForwardingDSN `koanf:"dsn"`
	SRS    HMACKeyRing       `koanf:"srs"`
}

// SMTPForwardingARC identifies the platform ARC key. PrivateKey is resolved
// from PrivateKeyRef and must never be supplied inline in settings YAML.
type SMTPForwardingARC struct {
	Selector      string    `koanf:"selector"`
	AuthServID    string    `koanf:"authserv_id"`
	PrivateKey    string    `koanf:"private_key"`
	PrivateKeyRef SecretRef `koanf:"private_key_ref"`
}

// SMTPForwardingDSN configures the platform DKIM identity used for locally
// generated delivery status notifications.
type SMTPForwardingDSN struct {
	Selector      string    `koanf:"selector"`
	PrivateKey    string    `koanf:"private_key"`
	PrivateKeyRef SecretRef `koanf:"private_key_ref"`
}
