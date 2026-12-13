// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

// Package relay is the control plane's SMTP relay resource: the smarthosts a workspace's outbound
// mail leaves through, their active switch, and the credentials the edge agents fetch for one
// delivery. The credentials live in OpenBao and never come back through the API
// (core/docs/design/delivery.md, "Smarthost relays").
package relay
