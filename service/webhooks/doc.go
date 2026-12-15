// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

// Package webhooks delivers listeners' client notification events to the webhook endpoints their
// notification settings name. It owns delivery only: the control plane owns each listener's
// webhook consumer (hook-<listener_id> on CLIENT_NOTIFY), and the producers that publish events
// are unchanged. A listener's SDK workers read their own consumer, so a webhook and the client
// stream each receive every event.
//
// Every event is POSTed, exactly as published, to the endpoint's URL, signed with the endpoint's
// secret as routing-script calls are, or carrying the endpoint's stored credential instead. Any
// 2xx acknowledges the event. Every other answer, a redirect, a timeout, or a transport failure is
// retried with a growing delay until the stream's retention removes the event (24 hours). The
// request ID is stable across retries, so a receiver can drop duplicates. Delivery is at least once
// and unordered.
//
// The service reads no message content and never logs an event body.
package webhooks
