// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

// Package autoreplytmpl parses and renders auto-reply subject, body, and
// header templates using the standard text and HTML template engines, and owns
// the authoring-time content policy applied to an HTML body before it is
// stored. Its validation context is a fixture for checking template syntax and
// known variables, not a source of tenant state. It owns no NATS subjects or
// durable state; malformed or missing template data is returned as an error to
// the caller and is not retried here.
package autoreplytmpl
