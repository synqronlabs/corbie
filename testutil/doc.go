// Package testutil provides shared local test fixtures for Postgres, NATS,
// Silo, and ZITADEL integrations. Helpers own only test-process resources and
// are expected to register cleanup so containers and connections do not outlive
// their tests. They do not represent production retry or tenant-authorization
// behavior; tests must still assert the production boundaries explicitly.
package testutil
