// Package scheduler reconciles durable control-plane state with DNS, ZITADEL,
// and other external systems. Periodic scans and JetStream hints enqueue jobs
// in Postgres; the workflow table, leases, attempt counts, and capped backoff
// are the durable retry and idempotency model. The RECONCILIATION stream's
// dns.verification.requested and identity.tenant.reconcile.requested subjects
// are wake-up hints rather than the source of truth. Drivers must scope reads
// and writes by tenant and resource ownership, and must tolerate duplicate
// delivery after a crash or lease expiry. External failures remain retryable
// workflow errors and are surfaced in job state; invalid or missing owned
// resources fail explicitly.
//
// # Service shape
//
// service.go registers workflow drivers, ingests jobs from periodic scans and
// NATS subscriptions, claims and executes jobs from workflow_jobs, and serves
// liveness/readiness probes. Each workflow domain implements workflowDriver
// (Name, JobTypes, ScanInterval, Scan, SubscriptionSubjects,
// RegisterSubscriptions, ProcessJob); that interface is the extension point for
// new background workflows.
//
// # Drivers
//
// The DNS driver (dns.go) handles domain_dns_verify on a 5m scan, triggered by
// dns.verification.requested. It checks the bounces.<domain> CNAME and the
// platform wildcard SPF and priority-10 MX, both DKIM selector CNAMEs (mxr1,
// mxr2) against the Vault-derived public key, and _dmarc.<domain> policy. It
// then updates spf_verified, dkim_verified, dmarc_verified, and status: a fully
// good domain becomes verified, a previously verified regression becomes
// suspended, and everything else stays pending.
//
// The tenant identity driver (zitadel.go) handles tenant_zitadel_provision and
// tenant_zitadel_delete on a 1m scan, triggered by
// identity.tenant.reconcile.requested. Provisioning marks non-ready work
// provisioning, ensures the ZITADEL organization (named by tenant slug), the
// mxRaven project grant with exactly the configured tenant role keys, and the
// optional default user with exactly the configured project and organization
// admin roles, then marks the state ready or records last_error. Ready-state
// runs are drift-only: they do not return to provisioning, preserve ready on
// failure, and schedule the next check with ready_drift_interval_seconds plus
// deterministic jitter. Repair is authoritative only for mxRaven-managed
// objects; it never touches tenant-created users, service users, external IdPs,
// arbitrary tenant admins, or non-mxRaven grants. A missing stored default user
// is recreated from persisted bootstrap fields; a missing stored organization ID
// fails rather than creating a replacement organization. Deletion removes the
// ZITADEL organization first, then platform DNS projection records and Vault
// DKIM keys for every tenant domain, then the tenant row; failures keep the
// tenant in deleting for retry, and provision jobs no-op for deleting or
// deleted tenants. The ZITADEL operations are expected to be idempotent across
// duplicate hints, periodic scans, and job retries.
//
// # Workflow job model
//
// Postgres is the durable queue. EnqueueWorkflowJob persists a job with a dedupe
// key so one active job exists per resource and job type; the worker polls
// runnable jobs, StartWorkflowJob claims one by setting locked_by, the job is
// dispatched by job_type, and it finishes succeeded or is rescheduled with
// capped backoff (1m, 2m, 4m, 8m, 16m, 32m). Claims are leases: after
// scheduler.workflow.lease_timeout_seconds another process may reclaim a stale
// running job and increment attempt_count, because the prior attempt may have
// partially executed. Exhausted failed jobs remain for history but no longer
// block dedupe; a requeue creates a fresh active job. Identity scans bound work
// with scan_limit and space ZITADEL calls with zitadel_min_interval_ms. Trigger
// sources are api, periodic, nats, and manual; this service currently uses
// periodic scans plus NATS hints.
//
// # Messaging and health
//
// When NATS is available the service ensures the RECONCILIATION stream and
// subscribes to driver subjects. Messages are optimization triggers, not the
// source of truth: periodic scans still re-enqueue the same resources, so a
// dropped hint does not lose work. The probe server (scheduler.probes.addr,
// default :8082) serves GET /healthz for liveness and GET /readyz for readiness.
// Readiness turns ready only after the stream, subscriptions, scan loops, and
// worker loop initialize and the configured Postgres, NATS, etcd, DNS, Vault,
// and ZITADEL checks pass; shutdown flips readiness off before draining. Without
// a messaging client the service still scans periodically; without a ZITADEL
// client only the DNS driver registers.
//
// Invariants contributors must preserve: jobs stay idempotent and tolerate
// retries and duplicate triggers; dedupe stays resource-scoped; Postgres
// remains the durable queue rather than NATS delivery; failures are recorded so
// the worker reschedules with backoff; externally visible reconciliation leaves
// a system audit trail; and new workflows are added as workflowDriver
// implementations rather than by growing a shared switch.
package scheduler
