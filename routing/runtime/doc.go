// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

// Package runtime evaluates listener routing scripts inside the SMTP
// runtime services. It loads a listener's published revision (cached for 30
// seconds, the publish propagation window), runs it through
// internal/mailpolicy with internal/httpendpoints for corbie.http, and records the
// smtp.routing.script span, invocation and fault metrics, and fault logs.
//
// A listener without a published script gets the listener-type default.
// Script faults are returned inside the outcome; infrastructure faults are
// returned as errors and the caller answers 451, because dropping or
// delivering on our own failure would lose or misroute mail.
package runtime
