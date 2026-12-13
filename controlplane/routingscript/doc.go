// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

// Package routingscript is the control plane's routing-script resource: a listener's draft
// revisions, their compilation and dependency manifest, publication, rollback, export,
// simulation, and body-access switch (core/ARCHITECTURE.md, "Control plane").
//
// A revision is immutable once saved. Publishing moves the listener's active pointer, and the
// runtime services pick the change up within their 30 s cache window. The dependency mirror the
// publish writes is what stops a resource a live script uses from being removed or deactivated.
//
// This package does not run scripts: the SMTP services evaluate the published revision through
// routing/runtime. It compiles a draft only to decide whether it can be published and to answer a
// simulation.
package routingscript
