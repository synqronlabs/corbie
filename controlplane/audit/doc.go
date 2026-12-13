// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

// Package audit is the control plane's audit resource: a workspace's audit log, the inbound
// recipient routing outcomes the mail path recorded, the dedicated IP pools leased to it, and
// resource search across its non-secret resource metadata (core/ARCHITECTURE.md, "Control plane").
//
// Every operation reads only the resolved workspace's rows. Resource search narrows its results to
// the caller's scopes: a type the caller may not read is omitted rather than refused, and only the
// resolved workspace's resources are searched.
package audit
