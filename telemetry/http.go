// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package telemetry

import "net/http"

// PublicEndpoint marks every request to an otelhttp handler as coming from outside, for
// otelhttp.WithPublicEndpointFn: the caller's traceparent becomes a link and the request starts its
// own trace, so a client cannot choose which of its requests the server samples.
func PublicEndpoint(*http.Request) bool { return true }
