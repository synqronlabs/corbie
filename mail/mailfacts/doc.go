// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

// Package mailfacts builds the immutable, versioned fact model that routing
// scripts read as `mail` (schema corbie/mail/v1) for both submission and MTA
// listeners. The listener-type asymmetry is explicit data: groups a listener
// does not produce (route, auth, verdicts, and body for submission) are
// absent rather than zero. Facts are platform-produced; in particular Auth is
// the verifier's output and cannot be forged by a script.
//
// Facts are served lazily through Lookup, one group per host crossing, so a
// script pays only for the facts it reads. Adding a fact is a new key in a
// group or a new group, never a new sandbox import.
//
// Content is the decoded body behind mail.body:text(), :attachments(), and
// :links(), present only when an MTA listener grants body access. It is
// parsed on first use within the bounds in body.go and content.go, and one
// value serves every recipient context of a message.
package mailfacts
