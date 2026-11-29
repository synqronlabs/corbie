package config

import (
	"corbie.sh/bus"
)

// Service defaults applied when YAML leaves fields unset: listen addresses,
// probe ports, secret paths, timeouts, and rate limits. They keep local
// development working with an empty config; production overrides them.
const (
	DefaultSMTPSubmissionAddr                       = ":587"
	DefaultSMTPSubmissionProbeAddr                  = ":8085"
	DefaultSMTPSubmissionTLSSecretPath              = "services/smtp-submission/tls"
	DefaultSMTPTLSRefreshIntervalSeconds            = 300
	DefaultSMTPSubmissionSourceAbuseBackend         = "memory"
	DefaultSMTPSubmissionSourceAbuseValkeyAddress   = "localhost:6379"
	DefaultSMTPSubmissionSourceAbuseValkeyKeyPrefix = "mxraven:smtp-submission:source-abuse"
	DefaultSMTPSubmissionSourceAbuseValkeyConnect   = 5

	// DefaultNATSAuthCalloutAccount is the client-facing account a minted user
	// JWT targets.
	DefaultNATSAuthCalloutAccount = "CLIENT"
	// DefaultNATSAuthCalloutHubAccount is the bus account edge agents join on the hub.
	DefaultNATSAuthCalloutHubAccount = "BUS"
	// DefaultNATSAuthCalloutHubJWTLifetimeSeconds bounds a revoked agent's existing connection.
	DefaultNATSAuthCalloutHubJWTLifetimeSeconds = 300

	// DefaultNATSAuthCalloutJWTLifetimeSeconds bounds how long an admitted
	// connection may live before the server ends it.
	DefaultNATSAuthCalloutJWTLifetimeSeconds = 3600
	// DefaultNATSAuthCalloutCacheTTLSeconds bounds how long a successful
	// verification is reused; it must not exceed the JWT lifetime.
	DefaultNATSAuthCalloutCacheTTLSeconds = 60
	// DefaultNATSAuthCalloutCacheEntries bounds process memory for cached
	// verifications.
	DefaultNATSAuthCalloutCacheEntries = 4096
	// DefaultNATSAuthCalloutValkeyKeyPrefix namespaces this service's failure
	// budget. It is its own namespace because the identity is the API key prefix,
	// not a client address.
	DefaultNATSAuthCalloutValkeyKeyPrefix = "mxraven:nats-auth-callout:budget"
	// DefaultNATSAuthCalloutValkeyHashTag keeps every budget key in one cluster
	// slot so the counter and its lock are read together.
	DefaultNATSAuthCalloutValkeyHashTag = "{nats-auth-callout-budget}"
	// DefaultNATSAuthCalloutProbeAddr is the readiness and liveness listen address.
	DefaultNATSAuthCalloutProbeAddr                 = ":8090"
	DefaultSMTPSubmissionSourceSessionRate          = 60.0
	DefaultSMTPSubmissionSourceSessionBurst         = 20
	DefaultSMTPSubmissionSourceMaxConcurrency       = 10
	DefaultSMTPSubmissionFailedAuthRate             = 10.0
	DefaultSMTPSubmissionFailedAuthBurst            = 5
	DefaultSMTPSubmissionAuthLockoutSeconds         = 300
	DefaultSMTPSubmissionSourceReservationTTL       = 600
	DefaultSMTPSubmissionThrottleBackend            = "memory"
	DefaultSMTPSubmissionThrottleValkeyAddress      = "localhost:6379"
	DefaultSMTPSubmissionThrottleValkeyKeyPrefix    = "mxraven:smtp-submission:reputation-throttle"
	DefaultSMTPSubmissionThrottleValkeyConnect      = 5
	DefaultSMTPSubmissionThrottleRecipientRate      = 6000.0
	DefaultSMTPSubmissionThrottleBurst              = 200
	DefaultSMTPSubmissionThrottleMaxConcurrency     = 50
	DefaultSMTPSubmissionThrottleReservationTTL     = 300
	DefaultSMTPSubmissionThrottleMinRateMultiplier  = 0.05
	DefaultSMTPMTAAddr                              = ":25"
	DefaultSMTPMTAProbeAddr                         = ":8086"
	DefaultSMTPMTATLSSecretPath                     = "services/smtp-mta/tls"
	DefaultSMTPMTARateLimitBackend                  = "memory"
	DefaultSMTPMTARateLimitValkeyAddress            = "localhost:6379"
	DefaultSMTPMTARateLimitValkeyKeyPrefix          = "mxraven:smtp-mta:rate-limit"
	DefaultSMTPMTARateLimitValkeyConnectTimeout     = 5
	DefaultSMTPMTARateLimitMessageRatePerMinute     = 600.0
	DefaultSMTPMTARateLimitRecipientRatePerMinute   = 6000.0
	DefaultSMTPMTARateLimitTaskRatePerMinute        = 6000.0
	DefaultSMTPMTARateLimitBurst                    = 200
	DefaultSMTPMTARateLimitMaxConcurrency           = 50
	DefaultSMTPMTAAutoReplyTenantRatePerMinute      = 120.0
	DefaultSMTPMTAAutoReplyTemplateRatePerMinute    = 60.0
	DefaultSMTPMTAAutoReplySenderRatePerMinute      = 60.0
	DefaultSMTPMTAAutoReplyBurst                    = 20
	DefaultSMTPMTAAutoReplyRecipientCooldownSeconds = 86400
	DefaultSMTPMTASourceSessionRatePerMinute        = 120.0
	DefaultSMTPMTASourceRecipientRatePerMinute      = 1200.0
	DefaultSMTPMTASourceDataRatePerMinute           = 120.0
	DefaultSMTPMTASourceInvalidRatePerMinute        = 60.0
	DefaultSMTPMTASourceBurst                       = 50
	DefaultSMTPMTASourceInvalidBurst                = 10
	DefaultSMTPMTASourceMaxConcurrency              = 20
	DefaultSMTPMTAMaxConcurrentSessions             = 1000
	DefaultSMTPMTAMaxConcurrentData                 = 100
	DefaultSMTPMTAMaxRecipientsPerMessage           = 100
	DefaultSMTPMTAMaxMessageBytes                   = 100 * 1024 * 1024
	DefaultSMTPMTAReservationTTLSeconds             = 300
	DefaultSMTPMTAPolicyCacheTTLSeconds             = 30
	// DefaultSMTPEgressStreamName is the stream the service/egress staging copy consumes. Pools now
	// have their own streams (bus.PoolStreamName) and relays RELAY; the copy and this setting go
	// when T13a deletes service/egress.
	DefaultSMTPEgressStreamName                     = "SMTP_EGRESS"
	DefaultSMTPEgressProbeAddr                      = ":8087"
	DefaultSMTPEgressSubjectPrefix                  = bus.SMTPEgressSubjectPrefix
	DefaultSMTPEgressSmarthostSubject               = bus.RelaySubject
	DefaultSMTPEgressEHLOHostname                   = "localhost"
	DefaultSMTPEgressAdaptiveWindow                 = 600
	DefaultSMTPEgressAdaptiveMinSamples             = 20
	DefaultSMTPEgressAdaptiveMinRate                = 0.10
	DefaultSMTPEgressAdaptiveRecovery               = 120
	DefaultRawMessageMaxPayloadBytes                = 25 * 1024 * 1024
	DefaultRawMessageTokenIssuer                    = "mxraven.webhook-egress"
	DefaultRawMessageTokenAudience                  = "mxraven.raw-message"
	DefaultMailNotifyTokenIssuer                    = DefaultRawMessageTokenIssuer
	DefaultRawMessageTokenTTL                       = 24 * 60 * 60
	DefaultMailNotifyTokenTTLSeconds                = 25 * 60 * 60
	DefaultS3EgressStreamName                       = bus.S3EgressStreamName
	DefaultS3EgressProbeAddr                        = ":8089"
	DefaultS3EgressSubject                          = bus.S3EgressSubject
	DefaultS3EgressMaxPayloadBytes                  = 25 * 1024 * 1024
	DefaultS3PerBucketRate                          = 10.0
	DefaultS3PerBucketBurst                         = 20
	DefaultS3PerBucketConcurrency                   = 4
	DefaultRawMessageAddr                           = ":8083"
	DefaultRawMessageReadTimeout                    = 15
	DefaultRawMessageWriteTimeout                   = 60
	DefaultRawMessageShutdownTimeout                = 10
	DefaultSMTPFeedbackAddr                         = ":8084"
	DefaultSMTPFeedbackReadTimeout                  = 15
	DefaultSMTPFeedbackWriteTimeout                 = 15
	DefaultSMTPFeedbackShutdownTimeout              = 10
	DefaultSMTPFeedbackStreamName                   = bus.SMTPFeedbackStreamName
	DefaultSMTPFeedbackSubject                      = bus.SMTPFeedbackSubject
	DefaultSMTPFeedbackRawSubject                   = bus.SMTPFeedbackRawSubject
	DefaultSMTPFeedbackConsumerName                 = "smtp-feedback"
	DefaultSMTPFeedbackRawConsumerName              = "smtp-feedback-raw"
	DefaultSMTPFeedbackAckWaitSeconds               = 120
	DefaultSMTPFeedbackMaxPending                   = 1024
	DefaultSMTPFeedbackMaxReportBytes               = 1024 * 1024
	DefaultSMTPFeedbackTokenIssuer                  = "mxraven.smtp-feedback"
	DefaultSMTPFeedbackTokenAudience                = "mxraven.smtp-feedback"
	DefaultSMTPFeedbackTokenTTL                     = 15552000
	DefaultSMTPFeedbackForwardTimeout               = 5
	DefaultSMTPFeedbackGlobalThreshold              = 5
	DefaultSMTPFeedbackGlobalWindowDays             = 90
	DefaultSMTPFeedbackLearningPreAuthRatePerMinute = 60.0
	DefaultSMTPFeedbackLearningPreAuthBurst         = 10
	DefaultSMTPFeedbackLearningTenantRatePerMinute  = 120.0
	DefaultSMTPFeedbackLearningTenantBurst          = 20
	DefaultSMTPFeedbackLearningMaxConcurrency       = 16
	DefaultClickHouseDatabase                       = "default"
	DefaultLedgerWriterStreamName                   = bus.MailLedgerStreamName
	DefaultLedgerWriterProbeAddr                    = ":8090"
	DefaultLedgerWriterSubject                      = bus.MailLedgerSubject
	DefaultLedgerWriterBatchSubject                 = bus.MailLedgerBatchSubject
	DefaultLedgerWriterSubjectWildcard              = bus.MailLedgerSubjectWildcard
	DefaultLedgerWriterConsumerName                 = "ledger-writer"
	DefaultLedgerWriterBatchSize                    = 1000
	DefaultLedgerWriterFlushIntervalMS              = 1000
	DefaultLedgerWriterAckWaitSeconds               = 120
	DefaultLedgerWriterMaxPending                   = 4096
	DefaultLedgerWriterInsertTimeout                = 30
	DefaultMessageSpoolRoot                         = "temp/mxraven-spool"
	DefaultMessageSpoolWorkRoot                     = "temp/mxraven-work"
	DefaultAcceptScratchDir                         = "temp/corbie-scratch"
	DefaultAcceptScratchMaxBytes                    = int64(4 << 30)
	DefaultAcceptMaxSessions                        = 500
	DefaultRspamdAddr                               = "http://localhost:11333"
	DefaultRspamdControllerAddr                     = "http://localhost:11334"
	DefaultRspamdTimeoutSeconds                     = 30
	DefaultControlPlaneAddr                         = ":8080"
	DefaultControlPlaneRateLimitBackend             = "valkey"
	DefaultControlPlaneRateLimitValkeyAddress       = "localhost:6379"
	DefaultControlPlaneRateLimitValkeyKeyPrefix     = "mxraven:control-plane:rate-limit"
	DefaultControlPlaneRateLimitValkeyConnect       = 5
	DefaultSchedulerWorkflowLease                   = 900
	DefaultEdgeProbeAddr                            = ":8091"
	DefaultOutcomesProbeAddr                        = ":8092"
	DefaultRelayProbeAddr                           = ":8093"
	DefaultSchedulerProbeAddr                       = ":8082"
)

var bootstrapDefaults = map[string]any{
	"env":              "development",
	"log_level":        "info",
	"vault.mount_path": "secret",
}

// appDefaults are every section's defaults; the edge and relay sections add their delivery
// settings'.
var appDefaults = withSectionDefaults(map[string]any{
	"db.max_open_conns":                                                  25,
	"db.max_idle_conns":                                                  5,
	"db.conn_max_lifetime_seconds":                                       300,
	"clickhouse.database":                                                DefaultClickHouseDatabase,
	"etcd.endpoints":                                                     []string{"http://localhost:2379"},
	"etcd.dial_timeout_seconds":                                          5,
	"etcd.dns_path_prefix":                                               "/skydns",
	"nats.connect_timeout_seconds":                                       10,
	"message_spool.root_path":                                            DefaultMessageSpoolRoot,
	"message_spool.work_root_path":                                       DefaultMessageSpoolWorkRoot,
	"accept.scratch.dir":                                                 DefaultAcceptScratchDir,
	"accept.scratch.max_bytes":                                           DefaultAcceptScratchMaxBytes,
	"accept.max_sessions":                                                DefaultAcceptMaxSessions,
	"smtp_submission.domain":                                             "localhost",
	"smtp_submission.addr":                                               DefaultSMTPSubmissionAddr,
	"smtp_submission.probes.addr":                                        DefaultSMTPSubmissionProbeAddr,
	"smtp_submission.tls.secret_path":                                    DefaultSMTPSubmissionTLSSecretPath,
	"smtp_submission.tls.refresh_interval_seconds":                       DefaultSMTPTLSRefreshIntervalSeconds,
	"smtp_submission.source_abuse.enabled":                               true,
	"smtp_submission.source_abuse.backend":                               DefaultSMTPSubmissionSourceAbuseBackend,
	"smtp_submission.source_abuse.valkey.addresses":                      []string{DefaultSMTPSubmissionSourceAbuseValkeyAddress},
	"smtp_submission.source_abuse.valkey.key_prefix":                     DefaultSMTPSubmissionSourceAbuseValkeyKeyPrefix,
	"smtp_submission.source_abuse.valkey.connect_timeout_seconds":        DefaultSMTPSubmissionSourceAbuseValkeyConnect,
	"smtp_submission.source_abuse.session_rate_per_minute":               DefaultSMTPSubmissionSourceSessionRate,
	"smtp_submission.source_abuse.session_burst":                         DefaultSMTPSubmissionSourceSessionBurst,
	"smtp_submission.source_abuse.max_concurrent_sessions":               DefaultSMTPSubmissionSourceMaxConcurrency,
	"smtp_submission.source_abuse.failed_auth_rate_per_minute":           DefaultSMTPSubmissionFailedAuthRate,
	"smtp_submission.source_abuse.failed_auth_burst":                     DefaultSMTPSubmissionFailedAuthBurst,
	"smtp_submission.source_abuse.auth_lockout_seconds":                  DefaultSMTPSubmissionAuthLockoutSeconds,
	"nats_auth_callout.account":                                          DefaultNATSAuthCalloutAccount,
	"nats_auth_callout.hub.enabled":                                      false,
	"nats_auth_callout.hub.account":                                      DefaultNATSAuthCalloutHubAccount,
	"nats_auth_callout.hub.jwt_lifetime_seconds":                         DefaultNATSAuthCalloutHubJWTLifetimeSeconds,
	"nats_auth_callout.probes.addr":                                      DefaultNATSAuthCalloutProbeAddr,
	"nats_auth_callout.jwt_lifetime_seconds":                             DefaultNATSAuthCalloutJWTLifetimeSeconds,
	"nats_auth_callout.cache_ttl_seconds":                                DefaultNATSAuthCalloutCacheTTLSeconds,
	"nats_auth_callout.cache_entries":                                    DefaultNATSAuthCalloutCacheEntries,
	"nats_auth_callout.failed_auth.rate_per_minute":                      DefaultSMTPSubmissionFailedAuthRate,
	"nats_auth_callout.failed_auth.burst":                                DefaultSMTPSubmissionFailedAuthBurst,
	"nats_auth_callout.failed_auth.lockout_seconds":                      DefaultSMTPSubmissionAuthLockoutSeconds,
	"nats_auth_callout.valkey.addresses":                                 []string{DefaultSMTPSubmissionSourceAbuseValkeyAddress},
	"nats_auth_callout.valkey.key_prefix":                                DefaultNATSAuthCalloutValkeyKeyPrefix,
	"nats_auth_callout.valkey.hash_tag":                                  DefaultNATSAuthCalloutValkeyHashTag,
	"nats_auth_callout.valkey.connect_timeout_seconds":                   DefaultSMTPSubmissionSourceAbuseValkeyConnect,
	"smtp_submission.source_abuse.reservation_ttl_seconds":               DefaultSMTPSubmissionSourceReservationTTL,
	"smtp_submission.reputation_throttle.enabled":                        false,
	"smtp_submission.header_fixups.enabled":                              true,
	"smtp_submission.reputation_throttle.backend":                        DefaultSMTPSubmissionThrottleBackend,
	"smtp_submission.reputation_throttle.valkey.addresses":               []string{DefaultSMTPSubmissionThrottleValkeyAddress},
	"smtp_submission.reputation_throttle.valkey.key_prefix":              DefaultSMTPSubmissionThrottleValkeyKeyPrefix,
	"smtp_submission.reputation_throttle.valkey.connect_timeout_seconds": DefaultSMTPSubmissionThrottleValkeyConnect,
	"smtp_submission.reputation_throttle.reservation_ttl_seconds":        DefaultSMTPSubmissionThrottleReservationTTL,
	"smtp_mta.domain":                                                    "localhost",
	"smtp_mta.addr":                                                      DefaultSMTPMTAAddr,
	"smtp_mta.probes.addr":                                               DefaultSMTPMTAProbeAddr,
	"smtp_mta.tls.secret_path":                                           DefaultSMTPMTATLSSecretPath,
	"smtp_mta.tls.refresh_interval_seconds":                              DefaultSMTPTLSRefreshIntervalSeconds,
	"smtp_mta.rate_limits.enabled":                                       true,
	"smtp_mta.rate_limits.backend":                                       DefaultSMTPMTARateLimitBackend,
	"smtp_mta.rate_limits.valkey.addresses":                              []string{DefaultSMTPMTARateLimitValkeyAddress},
	"smtp_mta.rate_limits.valkey.key_prefix":                             DefaultSMTPMTARateLimitValkeyKeyPrefix,
	"smtp_mta.rate_limits.valkey.connect_timeout_seconds":                DefaultSMTPMTARateLimitValkeyConnectTimeout,
	"smtp_mta.rate_limits.default_policy.message_rate_per_minute":        DefaultSMTPMTARateLimitMessageRatePerMinute,
	"smtp_mta.rate_limits.default_policy.recipient_rate_per_minute":      DefaultSMTPMTARateLimitRecipientRatePerMinute,
	"smtp_mta.rate_limits.default_policy.task_rate_per_minute":           DefaultSMTPMTARateLimitTaskRatePerMinute,
	"smtp_mta.rate_limits.default_policy.burst":                          DefaultSMTPMTARateLimitBurst,
	"smtp_mta.rate_limits.default_policy.max_concurrency":                DefaultSMTPMTARateLimitMaxConcurrency,
	"smtp_mta.rate_limits.auto_reply.enabled":                            true,
	"smtp_mta.rate_limits.auto_reply.tenant_rate_per_minute":             DefaultSMTPMTAAutoReplyTenantRatePerMinute,
	"smtp_mta.rate_limits.auto_reply.template_rate_per_minute":           DefaultSMTPMTAAutoReplyTemplateRatePerMinute,
	"smtp_mta.rate_limits.auto_reply.sender_rate_per_minute":             DefaultSMTPMTAAutoReplySenderRatePerMinute,
	"smtp_mta.rate_limits.auto_reply.burst":                              DefaultSMTPMTAAutoReplyBurst,
	"smtp_mta.rate_limits.auto_reply.recipient_cooldown_seconds":         DefaultSMTPMTAAutoReplyRecipientCooldownSeconds,
	"smtp_mta.rate_limits.source.session_rate_per_minute":                DefaultSMTPMTASourceSessionRatePerMinute,
	"smtp_mta.rate_limits.source.recipient_rate_per_minute":              DefaultSMTPMTASourceRecipientRatePerMinute,
	"smtp_mta.rate_limits.source.data_rate_per_minute":                   DefaultSMTPMTASourceDataRatePerMinute,
	"smtp_mta.rate_limits.source.invalid_recipient_rate_per_minute":      DefaultSMTPMTASourceInvalidRatePerMinute,
	"smtp_mta.rate_limits.source.burst":                                  DefaultSMTPMTASourceBurst,
	"smtp_mta.rate_limits.source.invalid_recipient_burst":                DefaultSMTPMTASourceInvalidBurst,
	"smtp_mta.rate_limits.source.max_concurrency":                        DefaultSMTPMTASourceMaxConcurrency,
	"smtp_mta.rate_limits.max_concurrent_sessions":                       DefaultSMTPMTAMaxConcurrentSessions,
	"smtp_mta.rate_limits.max_concurrent_data":                           DefaultSMTPMTAMaxConcurrentData,
	"smtp_mta.rate_limits.max_recipients_per_message":                    DefaultSMTPMTAMaxRecipientsPerMessage,
	"smtp_mta.rate_limits.max_message_bytes":                             int64(DefaultSMTPMTAMaxMessageBytes),
	"smtp_mta.rate_limits.reservation_ttl_seconds":                       DefaultSMTPMTAReservationTTLSeconds,
	"smtp_mta.rate_limits.policy_cache_ttl_seconds":                      DefaultSMTPMTAPolicyCacheTTLSeconds,
	"smtp_egress.stream_name":                                            DefaultSMTPEgressStreamName,
	"smtp_egress.probes.addr":                                            DefaultSMTPEgressProbeAddr,
	"smtp_egress.subject_prefix":                                         DefaultSMTPEgressSubjectPrefix,
	"smtp_egress.smarthost_subject":                                      DefaultSMTPEgressSmarthostSubject,
	"smtp_egress.consume_smarthost":                                      true,
	"smtp_egress.ehlo_hostname":                                          DefaultSMTPEgressEHLOHostname,
	"smtp_egress.direct_mx_port":                                         25,
	"smtp_egress.max_concurrent":                                         16,
	"smtp_egress.ack_wait_seconds":                                       900,
	"smtp_egress.connect_timeout_seconds":                                30,
	"smtp_egress.read_timeout_seconds":                                   300,
	"smtp_egress.write_timeout_seconds":                                  300,
	"smtp_egress.connection_pool_size":                                   5,
	"smtp_egress.max_messages_per_connection":                            100,
	"smtp_egress.max_connection_idle_seconds":                            300,
	"smtp_egress.bdat_chunk_bytes":                                       65536,
	"smtp_egress.burst_window_seconds":                                   300,
	"smtp_egress.max_burst":                                              100,
	"smtp_egress.starttls_opportunistic":                                 true,
	"smtp_egress.validate_host_owned_source_ips":                         true,
	"smtp_egress.retry.attempt_1_min_seconds":                            30,
	"smtp_egress.retry.attempt_1_max_seconds":                            120,
	"smtp_egress.retry.attempt_2_min_seconds":                            120,
	"smtp_egress.retry.attempt_2_max_seconds":                            300,
	"smtp_egress.retry.attempt_3_min_seconds":                            300,
	"smtp_egress.retry.attempt_3_max_seconds":                            900,
	"smtp_egress.retry.attempt_4_min_seconds":                            900,
	"smtp_egress.retry.attempt_4_max_seconds":                            2700,
	"smtp_egress.retry.attempt_5_min_seconds":                            2700,
	"smtp_egress.retry.attempt_5_max_seconds":                            7200,
	"smtp_egress.retry.jitter_percent":                                   20,
	"smtp_egress.destination_default.rate_per_second":                    1.0,
	"smtp_egress.destination_default.burst":                              5,
	"smtp_egress.destination_default.max_concurrency":                    2,
	"smtp_egress.destination_default.adaptive.enabled":                   true,
	"smtp_egress.destination_default.adaptive.window_seconds":            DefaultSMTPEgressAdaptiveWindow,
	"smtp_egress.destination_default.adaptive.min_samples":               DefaultSMTPEgressAdaptiveMinSamples,
	"smtp_egress.destination_default.adaptive.min_rate_multiplier":       DefaultSMTPEgressAdaptiveMinRate,
	"smtp_egress.destination_default.adaptive.recovery_seconds":          DefaultSMTPEgressAdaptiveRecovery,
	"mail_notify.token_issuer":                                           DefaultMailNotifyTokenIssuer,
	"mail_notify.token_audience":                                         DefaultRawMessageTokenAudience,
	"mail_notify.token_ttl_seconds":                                      DefaultMailNotifyTokenTTLSeconds,
	"s3_egress.stream_name":                                              DefaultS3EgressStreamName,
	"s3_egress.probes.addr":                                              DefaultS3EgressProbeAddr,
	"s3_egress.subject":                                                  DefaultS3EgressSubject,
	"s3_egress.max_concurrent":                                           16,
	"s3_egress.ack_wait_seconds":                                         120,
	"s3_egress.request_timeout_seconds":                                  60,
	"s3_egress.max_payload_bytes":                                        DefaultS3EgressMaxPayloadBytes,
	"s3_egress.per_bucket_rate_per_second":                               DefaultS3PerBucketRate,
	"s3_egress.per_bucket_burst":                                         DefaultS3PerBucketBurst,
	"s3_egress.per_bucket_max_concurrency":                               DefaultS3PerBucketConcurrency,
	"s3_egress.retry.attempt_1_min_seconds":                              30,
	"s3_egress.retry.attempt_1_max_seconds":                              120,
	"s3_egress.retry.attempt_2_min_seconds":                              120,
	"s3_egress.retry.attempt_2_max_seconds":                              300,
	"s3_egress.retry.attempt_3_min_seconds":                              300,
	"s3_egress.retry.attempt_3_max_seconds":                              900,
	"s3_egress.retry.attempt_4_min_seconds":                              900,
	"s3_egress.retry.attempt_4_max_seconds":                              2700,
	"s3_egress.retry.attempt_5_min_seconds":                              2700,
	"s3_egress.retry.attempt_5_max_seconds":                              7200,
	"s3_egress.retry.jitter_percent":                                     20,
	"ledger_writer.stream_name":                                          DefaultLedgerWriterStreamName,
	"ledger_writer.probes.addr":                                          DefaultLedgerWriterProbeAddr,
	"ledger_writer.subject":                                              DefaultLedgerWriterSubject,
	"ledger_writer.subject_wildcard":                                     DefaultLedgerWriterSubjectWildcard,
	"ledger_writer.consumer_name":                                        DefaultLedgerWriterConsumerName,
	"ledger_writer.batch_size":                                           DefaultLedgerWriterBatchSize,
	"ledger_writer.flush_interval_ms":                                    DefaultLedgerWriterFlushIntervalMS,
	"ledger_writer.ack_wait_seconds":                                     DefaultLedgerWriterAckWaitSeconds,
	"ledger_writer.max_pending":                                          DefaultLedgerWriterMaxPending,
	"ledger_writer.insert_timeout_seconds":                               DefaultLedgerWriterInsertTimeout,
	"raw_message.addr":                                                   DefaultRawMessageAddr,
	"raw_message.read_timeout_seconds":                                   DefaultRawMessageReadTimeout,
	"raw_message.write_timeout_seconds":                                  DefaultRawMessageWriteTimeout,
	"raw_message.shutdown_timeout_seconds":                               DefaultRawMessageShutdownTimeout,
	"raw_message.token_issuer":                                           DefaultRawMessageTokenIssuer,
	"raw_message.token_audience":                                         DefaultRawMessageTokenAudience,
	"raw_message.max_payload_bytes":                                      DefaultRawMessageMaxPayloadBytes,
	"smtp_feedback.addr":                                                 DefaultSMTPFeedbackAddr,
	"smtp_feedback.read_timeout_seconds":                                 DefaultSMTPFeedbackReadTimeout,
	"smtp_feedback.write_timeout_seconds":                                DefaultSMTPFeedbackWriteTimeout,
	"smtp_feedback.shutdown_timeout_seconds":                             DefaultSMTPFeedbackShutdownTimeout,
	"smtp_feedback.stream_name":                                          DefaultSMTPFeedbackStreamName,
	"smtp_feedback.subject":                                              DefaultSMTPFeedbackSubject,
	"smtp_feedback.raw_subject":                                          DefaultSMTPFeedbackRawSubject,
	"smtp_feedback.consumer_name":                                        DefaultSMTPFeedbackConsumerName,
	"smtp_feedback.raw_consumer_name":                                    DefaultSMTPFeedbackRawConsumerName,
	"smtp_feedback.ack_wait_seconds":                                     DefaultSMTPFeedbackAckWaitSeconds,
	"smtp_feedback.max_pending":                                          DefaultSMTPFeedbackMaxPending,
	"smtp_feedback.max_report_bytes":                                     DefaultSMTPFeedbackMaxReportBytes,
	"smtp_feedback.one_click.token_issuer":                               DefaultSMTPFeedbackTokenIssuer,
	"smtp_feedback.one_click.token_audience":                             DefaultSMTPFeedbackTokenAudience,
	"smtp_feedback.one_click.token_ttl_seconds":                          DefaultSMTPFeedbackTokenTTL,
	"smtp_feedback.one_click.forward_timeout_seconds":                    DefaultSMTPFeedbackForwardTimeout,
	"smtp_feedback.global_suppression.distinct_tenant_threshold":         DefaultSMTPFeedbackGlobalThreshold,
	"smtp_feedback.global_suppression.window_days":                       DefaultSMTPFeedbackGlobalWindowDays,
	"smtp_feedback.learning.pre_auth_rate_per_minute":                    DefaultSMTPFeedbackLearningPreAuthRatePerMinute,
	"smtp_feedback.learning.pre_auth_burst":                              DefaultSMTPFeedbackLearningPreAuthBurst,
	"smtp_feedback.learning.tenant_rate_per_minute":                      DefaultSMTPFeedbackLearningTenantRatePerMinute,
	"smtp_feedback.learning.tenant_burst":                                DefaultSMTPFeedbackLearningTenantBurst,
	"smtp_feedback.learning.max_concurrency":                             DefaultSMTPFeedbackLearningMaxConcurrency,
	"rspamd.enabled":                                                     false,
	"rspamd.addr":                                                        DefaultRspamdAddr,
	"rspamd.controller_addr":                                             DefaultRspamdControllerAddr,
	"rspamd.timeout_seconds":                                             DefaultRspamdTimeoutSeconds,
	"control_plane.addr":                                                 DefaultControlPlaneAddr,
	"control_plane.rate_limits.backend":                                  DefaultControlPlaneRateLimitBackend,
	"control_plane.rate_limits.valkey.addresses":                         []string{DefaultControlPlaneRateLimitValkeyAddress},
	"control_plane.rate_limits.valkey.key_prefix":                        DefaultControlPlaneRateLimitValkeyKeyPrefix,
	"control_plane.rate_limits.valkey.connect_timeout_seconds":           DefaultControlPlaneRateLimitValkeyConnect,
	"control_plane.dns.platform_zone":                                    "corbie.mx",
	"control_plane.dns.record_ttl_seconds":                               300,
	"scheduler.workflow.lease_timeout_seconds":                           DefaultSchedulerWorkflowLease,
	"scheduler.probes.addr":                                              DefaultSchedulerProbeAddr,
})

// withSectionDefaults adds the defaults of the sections that build theirs to defaults.
func withSectionDefaults(defaults map[string]any) map[string]any {
	for _, section := range []map[string]any{edgeDefaults(), relayDefaults()} {
		for key, value := range section {
			defaults[key] = value
		}
	}
	return defaults
}
