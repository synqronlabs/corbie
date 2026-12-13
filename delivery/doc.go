// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

// Package delivery holds the retry policy shared by the services that deliver a task to a remote
// server: the edge agent and archive. It schedules the backoff of a negatively acknowledged task
// from the delivery count, within configured windows plus jitter.
package delivery
