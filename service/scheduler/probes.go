// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package scheduler

import (
	"context"
	"net/http"

	"corbie.sh/telemetry/probes"
)

func (s *Service) probeHandler() http.Handler {
	checks := append([]probes.Check(nil), s.readinessChecks...)
	if s.readinessCheck != nil {
		checks = append(checks, probes.Named("dependencies", func(ctx context.Context) error {
			return s.readinessCheck(ctx)
		}))
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", probes.HealthHandler())
	mux.HandleFunc("GET /readyz", probes.ReadinessHandler(probes.Options{
		Logger: s.logger,
		Ready:  s.ready.Load,
		Checks: checks,
	}))
	return mux
}
