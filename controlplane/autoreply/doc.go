// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

// Package autoreply is the control plane's auto-reply template resource: the workspace's reusable
// reply templates, the content policy their stored HTML follows, and whether their sender address
// can send now (core/ARCHITECTURE.md, "Control plane"). Routing scripts reference a template by its
// immutable reference; this package stores and validates templates and does not render a reply.
package autoreply
