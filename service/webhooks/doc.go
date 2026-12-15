// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

// Package webhooks delivers listeners' client notification events to webhook endpoints, one
// delivery per webhook subscription. It owns delivery only: the control plane owns each
// subscription's consumer (hook-<subscription_id> on the hub's CLIENT_NOTIFY), and the producers
// that publish events are unchanged. A listener's SDK workers read their own consumer, so each
// subscription and the client stream receive every event. A subscription's consumer reads every
// event of its listener; the event types the subscription did not select are acknowledged without
// being sent.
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
