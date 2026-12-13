// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

// Package testutil provides shared local test fixtures for Postgres, NATS,
// and Silo integrations. Helpers own only test-process resources and
// are expected to register cleanup so containers and connections do not outlive
// their tests. They do not represent production retry or tenant-authorization
// behavior; tests must still assert the production boundaries explicitly.
package testutil
