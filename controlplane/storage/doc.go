// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

// Package storage is the control plane's storage-integration resource: the workspace's
// S3-compatible object-storage integrations, which the archive worker resolves by storage_ref, and
// the credentials they hold in OpenBao. Postgres keeps only a Vault reference; bucket settings and
// keys are written to OpenBao and read back there by the services that archive mail
// (core/ARCHITECTURE.md, "Control plane").
package storage
