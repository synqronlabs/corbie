// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package dns

// DomainDNSConfig carries platform DNS settings for domain provisioning:
// zone, inbound hostname, and record TTL.
type DomainDNSConfig struct {
	PlatformZone        string
	InboundSMTPHostname string
	RecordTTL           uint32
}
