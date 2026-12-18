---
title: Observability
description: The traces, metrics, and logs every Corbie service emits, and what a deployment provides for them.
sidebar:
  order: 5
---

Every Corbie service exports OpenTelemetry traces and metrics over OTLP/gRPC and writes JSON logs
to standard output. A deployment runs the collector and the backends; Corbie supplies the signals
and the names below. Names are stable: a rename is a breaking change and is called out in the
release notes.

## What the deployment provides

| Setting | Purpose |
| --- | --- |
| `OTEL_EXPORTER_OTLP_ENDPOINT` | The collector. `OTEL_EXPORTER_OTLP_TRACES_ENDPOINT` and `OTEL_EXPORTER_OTLP_METRICS_ENDPOINT` override it per signal. Unset, services send to `localhost:4317` without TLS, for a collector beside them. `OTEL_EXPORTER_OTLP_INSECURE`, `OTEL_EXPORTER_OTLP_CERTIFICATE`, and `OTEL_EXPORTER_OTLP_HEADERS` apply when the endpoint comes from the environment. |
| `OTEL_TRACES_SAMPLER`, `OTEL_TRACES_SAMPLER_ARG` | Sampling. Unset, production samples 1% of traces by trace ID (`parentbased_traceidratio`) and staging, development, and test keep every trace. |
| `K8S_NAMESPACE_NAME`, `K8S_POD_NAME`, `K8S_POD_UID`, `K8S_NODE_NAME` | Pod identity on the resource (`k8s.*`, `service.instance.id`, `host.name`), from the Kubernetes downward API. |
| `OTEL_RESOURCE_ATTRIBUTES` | Anything else the backend should group by, such as cluster or region. |

The edge agent runs outside the cluster and sends telemetry only when `edge.telemetry.enabled` is
set. It sends to `edge.telemetry.endpoint` over TLS, with optional authentication headers from a
file, unless `edge.telemetry.insecure` is set ([Configuration](configuration.md)). Those settings
apply only to that endpoint: when `OTEL_EXPORTER_OTLP_ENDPOINT` or a per-signal endpoint is set,
the SDK uses it with the `OTEL_EXPORTER_OTLP_*` TLS and header settings instead. A collector that
requires a client certificate needs that environment route, because `edge.telemetry` has no
client certificate setting.

Logs are not exported over OTLP; collect them from standard output. NATS stream and consumer
backlog come from the NATS server's own exporter, not from Corbie.

## Resource

Every signal carries `service.name` (the service, such as `smtp-mta`), `service.version` (the
build), and `deployment.environment.name`, plus the pod identity above.

## Traces

A message's trace starts at the SMTP session that accepted it and continues through every queue
it crosses: the bus carries W3C `traceparent` in message headers, and each consumer starts its
span from it. A delivery attempt on an edge agent (`corbie.edge.deliver`) and a webhook delivery
are therefore part of the trace that accepted the message, as are their retries.

Public HTTP endpoints (the control-plane API and the feedback endpoints) do not continue a
caller's trace: a request starts its own trace, linked to the caller's, so a client cannot choose
which of its requests are sampled.

Calls to Rspamd and MTA-STS policy fetches get client spans. A policy fetch does not send
`traceparent`, because the policy host belongs to the recipient's domain. Webhook posts and
routing script HTTP calls have no client span, because their URLs are the customer's and can
carry secrets.

A span is marked failed (status `Error`) only for a Corbie fault. An outcome that belongs to the
other side, such as a bounce or a webhook endpoint's error, is an attribute on a successful span.

Spans never carry an email address or an authentication identity: they carry a stable hash
(`*_hash`, the same value logs carry) and, for an address, its domain (`*_domain`).

Each ledger event in ClickHouse (`mail_events.trace_id`) records the trace that published it, when
that trace was sampled, so support can go from a message's events to its trace. Work queued
through the outbox, such as SRS returns, is published inside the trace that wrote the row.

## Logs

Logs are JSON objects with `time`, `level`, `msg`, `service`, and `env`. A log written inside a
traced operation carries `trace_id` and `span_id`, which join it to its trace.

## Metrics

Durations are in seconds (unit `s`) and sizes in bytes (`By`). Histograms use explicit buckets
chosen for what they measure: sub-millisecond to a minute for protocol work, ten milliseconds to
ten minutes for remote work, and a tenth of a second to three days for queue age and retry delay.
Labels are bounded sets; tenant, listener, and address dimensions live in the ledger, not in
metrics.

The Go runtime metrics (`go.*`: goroutines, memory, GC, scheduler latency) are emitted by every
service.

| Prefix | Service | Instruments |
| --- | --- | --- |
| `corbie.smtp_mta.` | MTA | `active_sessions`, `commands`, `command_duration`, `accepted_messages`, `accepted_message_size`, `recipient_count`, `context_count`, `egress_tasks`, `routing_context_outcomes`, `rspamd_scans`, `auto_reply_suppressions` |
| `corbie.smtp_submission.` | Submission | `active_sessions`, `commands`, `command_duration`, `auth_failures`, `accepted_messages`, `accepted_message_size`, `recipient_count`, `egress_tasks`, `message_outcomes` |
| `corbie.routing_script.` | MTA, submission | `invocations`, `faults`, `infrastructure_faults`, `duration`, `compute_target_exceeded`, `intents`, `quarantined`, `http_calls`, `http_duration` |
| `corbie.accept.` | MTA, submission, outcomes | `dkim_sign_failures` |
| `corbie.edge.` | Edge agent | `delivery_attempts`, `delivery_duration`, `queue_age`, `retry_delay`, `source_capacity_wait` |
| `corbie.webhooks.` | Webhooks | `delivery_attempts` (with `status_class`), `request_duration`, `paused_subscriptions` |
| `corbie.outcomes.` | Outcomes | `operations` (`handle`, `return_dsn`, with `result`), `operation_duration`, `queue_age` |
| `corbie.natscallout.` | NATS auth callout | `decisions` (by `tier`, `outcome`, `reason`), `decision_duration` |
| `corbie.outbox.` | MTA | `dispatches` (by `owner`, `kind`, `outcome`), `pending`, `oldest_age` |
| `corbie.s3_egress.` | Archive | `outcomes`, `upload_duration`, `retry_delay`, `processing_duration`, `queue_age` |
| `corbie.ledger_writer.` | Ledger writer | `events`, `invalid_messages`, `batches`, `batch_duration`, `batch_size`, `queue_age` |
| `corbie.raw_message.` | Raw message | `requests`, `response_bytes`, `verify_duration`, `token_failures` |
| `corbie.scheduler.` | Scheduler | `operations`, `operation_duration`, `jobs`, `job_duration`, `queue_age`, `polls`, `poll_jobs`, `enqueues` |
| `corbie.smtp_feedback.` | Feedback | `operations`, `operation_duration`, `queue_age` |
| `corbie.bus.` | Every bus consumer | `ack_errors`, `consumer_loop_errors`, `consumer_recoveries` |
| `corbie.postgres.pool.` | Every service with a database | `connections` (by `state`), `max_connections`, `empty_acquires`, `empty_acquire_wait`, `canceled_acquires` |

The control plane's HTTP server emits the OpenTelemetry HTTP server metrics
(`http.server.request.duration` and related) with `http.route`.
