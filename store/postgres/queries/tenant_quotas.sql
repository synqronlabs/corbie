-- name: CreateTenantGuardrailProfile :one
INSERT INTO tenant_guardrail_profiles (
    profile_ref,
    display_name,
    description,
    is_active,
    is_default
) VALUES (
    sqlc.arg('profile_ref'),
    sqlc.arg('display_name'),
    sqlc.narg('description'),
    sqlc.arg('is_active'),
    sqlc.arg('is_default')
)
RETURNING *;

-- name: UpdateTenantGuardrailProfile :one
UPDATE tenant_guardrail_profiles
SET
    display_name = sqlc.arg('display_name'),
    description = sqlc.narg('description'),
    is_active = sqlc.arg('is_active'),
    is_default = sqlc.arg('is_default'),
    updated_at = CURRENT_TIMESTAMP
WHERE profile_ref = sqlc.arg('profile_ref')
RETURNING *;

-- name: DeleteTenantGuardrailProfile :exec
DELETE FROM tenant_guardrail_profiles
WHERE profile_ref = $1
  AND is_default = FALSE;

-- name: GetTenantGuardrailProfileByRef :one
SELECT *
FROM tenant_guardrail_profiles
WHERE profile_ref = $1;

-- name: ListTenantGuardrailProfiles :many
SELECT *
FROM tenant_guardrail_profiles
ORDER BY is_default DESC, profile_ref ASC
LIMIT sqlc.arg('limit')
OFFSET sqlc.arg('offset');

-- name: ListTenantGuardrailProfilesV2 :many
SELECT
    profiles.id AS profile_id,
    profiles.profile_ref,
    profiles.display_name,
    profiles.description,
    profiles.is_active,
    profiles.is_default,
    limits.max_submission_listeners,
    limits.max_mta_listeners,
    limits.max_domains,
    limits.max_inbound_routes,
    limits.max_api_keys,
    limits.max_api_keys_per_listener,
    limits.max_script_source_bytes,
    limits.max_script_revisions_per_listener,
    limits.max_smtp_relays,
    limits.max_storage_integrations,
    limits.max_http_endpoints,
    limits.max_auto_reply_templates,
    limits.max_identity_providers,
    limits.max_manual_tenant_suppressions,
    limits.max_recipient_sets,
    limits.max_recipient_set_members,
    limits.max_recipient_set_members_per_set,
    limits.max_dedicated_ip_leases,
    limits.max_dedicated_ip_addresses,
    limits.submission_base_recipient_rate_per_minute,
    limits.submission_burst,
    limits.submission_max_concurrency,
    limits.submission_min_rate_multiplier,
    limits.mta_message_rate_per_minute,
    limits.mta_recipient_rate_per_minute,
    limits.mta_task_rate_per_minute,
    limits.mta_burst,
    limits.mta_max_concurrency,
    limits.mta_rspamd_scanning_enabled,
    limits.reputation_recovery_target_score,
    limits.reputation_spam_complaint_weight,
    limits.reputation_policy_violation_weight,
    limits.reputation_hard_bounce_weight,
    limits.reputation_unsubscribe_weight,
    limits.reputation_negative_streak_bonus_cap,
    limits.reputation_unsubscribe_window_seconds,
    limits.reputation_unsubscribe_threshold,
    limits.reputation_recovery_quiet_period_seconds,
    limits.reputation_recovery_successes_per_point,
    limits.abuse_control_enabled,
    limits.abuse_auto_pause_enabled,
    limits.abuse_evaluation_window_seconds,
    limits.abuse_min_egress_tasks,
    limits.abuse_suppressed_send_rate_threshold,
    limits.abuse_suppression_applied_rate_threshold,
    limits.abuse_spam_complaint_rate_threshold,
    limits.abuse_hard_bounce_rate_threshold,
    limits.abuse_policy_violation_rate_threshold,
    limits.abuse_unsubscribe_rate_threshold,
    limits.abuse_low_reputation_score_threshold
FROM tenant_guardrail_profiles AS profiles
JOIN tenant_guardrail_limits AS limits ON limits.profile_id = profiles.id
WHERE NOT sqlc.arg('has_cursor')::boolean
   OR profiles.profile_ref > sqlc.arg('after_profile_ref')::text
ORDER BY profiles.profile_ref
LIMIT sqlc.arg('limit');

-- name: UpsertTenantGuardrailLimits :one
INSERT INTO tenant_guardrail_limits (
    profile_id,
    max_submission_listeners,
    max_mta_listeners,
    max_domains,
    max_inbound_routes,
    max_api_keys,
    max_api_keys_per_listener,
    max_script_source_bytes,
    max_script_revisions_per_listener,
    max_smtp_relays,
    max_storage_integrations,
    max_http_endpoints,
    max_auto_reply_templates,
    max_identity_providers,
    max_manual_tenant_suppressions,
    max_recipient_sets,
    max_recipient_set_members,
    max_recipient_set_members_per_set,
    max_dedicated_ip_leases,
    max_dedicated_ip_addresses,
    submission_base_recipient_rate_per_minute,
    submission_burst,
    submission_max_concurrency,
    submission_min_rate_multiplier,
    mta_message_rate_per_minute,
    mta_recipient_rate_per_minute,
    mta_task_rate_per_minute,
    mta_burst,
    mta_max_concurrency,
    mta_rspamd_scanning_enabled,
    reputation_recovery_target_score,
    reputation_spam_complaint_weight,
    reputation_policy_violation_weight,
    reputation_hard_bounce_weight,
    reputation_unsubscribe_weight,
    reputation_negative_streak_bonus_cap,
    reputation_unsubscribe_window_seconds,
    reputation_unsubscribe_threshold,
    reputation_recovery_quiet_period_seconds,
    reputation_recovery_successes_per_point,
    abuse_control_enabled,
    abuse_auto_pause_enabled,
    abuse_evaluation_window_seconds,
    abuse_min_egress_tasks,
    abuse_suppressed_send_rate_threshold,
    abuse_suppression_applied_rate_threshold,
    abuse_spam_complaint_rate_threshold,
    abuse_hard_bounce_rate_threshold,
    abuse_policy_violation_rate_threshold,
    abuse_unsubscribe_rate_threshold,
    abuse_low_reputation_score_threshold
) VALUES (
    sqlc.arg('profile_id'),
    sqlc.arg('max_submission_listeners'),
    sqlc.arg('max_mta_listeners'),
    sqlc.arg('max_domains'),
    sqlc.arg('max_inbound_routes'),
    sqlc.arg('max_api_keys'),
    sqlc.arg('max_api_keys_per_listener'),
    sqlc.arg('max_script_source_bytes'),
    sqlc.arg('max_script_revisions_per_listener'),
    sqlc.arg('max_smtp_relays'),
    sqlc.arg('max_storage_integrations'),
    sqlc.arg('max_http_endpoints'),
    sqlc.arg('max_auto_reply_templates'),
    sqlc.arg('max_identity_providers'),
    sqlc.arg('max_manual_tenant_suppressions'),
    sqlc.arg('max_recipient_sets'),
    sqlc.arg('max_recipient_set_members'),
    sqlc.arg('max_recipient_set_members_per_set'),
    sqlc.arg('max_dedicated_ip_leases'),
    sqlc.arg('max_dedicated_ip_addresses'),
    sqlc.arg('submission_base_recipient_rate_per_minute'),
    sqlc.arg('submission_burst'),
    sqlc.arg('submission_max_concurrency'),
    sqlc.arg('submission_min_rate_multiplier'),
    sqlc.arg('mta_message_rate_per_minute'),
    sqlc.arg('mta_recipient_rate_per_minute'),
    sqlc.arg('mta_task_rate_per_minute'),
    sqlc.arg('mta_burst'),
    sqlc.arg('mta_max_concurrency'),
    sqlc.arg('mta_rspamd_scanning_enabled'),
    sqlc.arg('reputation_recovery_target_score'),
    sqlc.arg('reputation_spam_complaint_weight'),
    sqlc.arg('reputation_policy_violation_weight'),
    sqlc.arg('reputation_hard_bounce_weight'),
    sqlc.arg('reputation_unsubscribe_weight'),
    sqlc.arg('reputation_negative_streak_bonus_cap'),
    sqlc.arg('reputation_unsubscribe_window_seconds'),
    sqlc.arg('reputation_unsubscribe_threshold'),
    sqlc.arg('reputation_recovery_quiet_period_seconds'),
    sqlc.arg('reputation_recovery_successes_per_point'),
    sqlc.arg('abuse_control_enabled'),
    sqlc.arg('abuse_auto_pause_enabled'),
    sqlc.arg('abuse_evaluation_window_seconds'),
    sqlc.arg('abuse_min_egress_tasks'),
    sqlc.arg('abuse_suppressed_send_rate_threshold'),
    sqlc.arg('abuse_suppression_applied_rate_threshold'),
    sqlc.arg('abuse_spam_complaint_rate_threshold'),
    sqlc.arg('abuse_hard_bounce_rate_threshold'),
    sqlc.arg('abuse_policy_violation_rate_threshold'),
    sqlc.arg('abuse_unsubscribe_rate_threshold'),
    sqlc.arg('abuse_low_reputation_score_threshold')
)
ON CONFLICT (profile_id) DO UPDATE SET
    max_submission_listeners = EXCLUDED.max_submission_listeners,
    max_mta_listeners = EXCLUDED.max_mta_listeners,
    max_domains = EXCLUDED.max_domains,
    max_inbound_routes = EXCLUDED.max_inbound_routes,
    max_api_keys = EXCLUDED.max_api_keys,
    max_api_keys_per_listener = EXCLUDED.max_api_keys_per_listener,
    max_script_source_bytes = EXCLUDED.max_script_source_bytes,
    max_script_revisions_per_listener = EXCLUDED.max_script_revisions_per_listener,
    max_smtp_relays = EXCLUDED.max_smtp_relays,
    max_storage_integrations = EXCLUDED.max_storage_integrations,
    max_http_endpoints = EXCLUDED.max_http_endpoints,
    max_auto_reply_templates = EXCLUDED.max_auto_reply_templates,
    max_identity_providers = EXCLUDED.max_identity_providers,
    max_manual_tenant_suppressions = EXCLUDED.max_manual_tenant_suppressions,
    max_recipient_sets = EXCLUDED.max_recipient_sets,
    max_recipient_set_members = EXCLUDED.max_recipient_set_members,
    max_recipient_set_members_per_set = EXCLUDED.max_recipient_set_members_per_set,
    max_dedicated_ip_leases = EXCLUDED.max_dedicated_ip_leases,
    max_dedicated_ip_addresses = EXCLUDED.max_dedicated_ip_addresses,
    submission_base_recipient_rate_per_minute = EXCLUDED.submission_base_recipient_rate_per_minute,
    submission_burst = EXCLUDED.submission_burst,
    submission_max_concurrency = EXCLUDED.submission_max_concurrency,
    submission_min_rate_multiplier = EXCLUDED.submission_min_rate_multiplier,
    mta_message_rate_per_minute = EXCLUDED.mta_message_rate_per_minute,
    mta_recipient_rate_per_minute = EXCLUDED.mta_recipient_rate_per_minute,
    mta_task_rate_per_minute = EXCLUDED.mta_task_rate_per_minute,
    mta_burst = EXCLUDED.mta_burst,
    mta_max_concurrency = EXCLUDED.mta_max_concurrency,
    mta_rspamd_scanning_enabled = EXCLUDED.mta_rspamd_scanning_enabled,
    reputation_recovery_target_score = EXCLUDED.reputation_recovery_target_score,
    reputation_spam_complaint_weight = EXCLUDED.reputation_spam_complaint_weight,
    reputation_policy_violation_weight = EXCLUDED.reputation_policy_violation_weight,
    reputation_hard_bounce_weight = EXCLUDED.reputation_hard_bounce_weight,
    reputation_unsubscribe_weight = EXCLUDED.reputation_unsubscribe_weight,
    reputation_negative_streak_bonus_cap = EXCLUDED.reputation_negative_streak_bonus_cap,
    reputation_unsubscribe_window_seconds = EXCLUDED.reputation_unsubscribe_window_seconds,
    reputation_unsubscribe_threshold = EXCLUDED.reputation_unsubscribe_threshold,
    reputation_recovery_quiet_period_seconds = EXCLUDED.reputation_recovery_quiet_period_seconds,
    reputation_recovery_successes_per_point = EXCLUDED.reputation_recovery_successes_per_point,
    abuse_control_enabled = EXCLUDED.abuse_control_enabled,
    abuse_auto_pause_enabled = EXCLUDED.abuse_auto_pause_enabled,
    abuse_evaluation_window_seconds = EXCLUDED.abuse_evaluation_window_seconds,
    abuse_min_egress_tasks = EXCLUDED.abuse_min_egress_tasks,
    abuse_suppressed_send_rate_threshold = EXCLUDED.abuse_suppressed_send_rate_threshold,
    abuse_suppression_applied_rate_threshold = EXCLUDED.abuse_suppression_applied_rate_threshold,
    abuse_spam_complaint_rate_threshold = EXCLUDED.abuse_spam_complaint_rate_threshold,
    abuse_hard_bounce_rate_threshold = EXCLUDED.abuse_hard_bounce_rate_threshold,
    abuse_policy_violation_rate_threshold = EXCLUDED.abuse_policy_violation_rate_threshold,
    abuse_unsubscribe_rate_threshold = EXCLUDED.abuse_unsubscribe_rate_threshold,
    abuse_low_reputation_score_threshold = EXCLUDED.abuse_low_reputation_score_threshold,
    updated_at = CURRENT_TIMESTAMP
RETURNING *;

-- name: GetTenantGuardrailLimits :one
SELECT *
FROM tenant_guardrail_limits
WHERE profile_id = $1;

-- name: ListTenantGuardrailProfilesWithLimits :many
SELECT
    sp.id AS profile_id,
    sp.profile_ref,
    sp.display_name,
    sp.description,
    sp.is_active,
    sp.is_default,
    sp.created_at,
    sp.updated_at,
    q.max_submission_listeners,
    q.max_mta_listeners,
    q.max_domains,
    q.max_inbound_routes,
    q.max_api_keys,
    q.max_api_keys_per_listener,
    q.max_script_source_bytes,
    q.max_script_revisions_per_listener,
    q.max_smtp_relays,
    q.max_storage_integrations,
    q.max_http_endpoints,
    q.max_auto_reply_templates,
    q.max_identity_providers,
    q.max_manual_tenant_suppressions,
    q.max_recipient_sets,
    q.max_recipient_set_members,
    q.max_recipient_set_members_per_set,
    q.max_dedicated_ip_leases,
    q.max_dedicated_ip_addresses,
    q.submission_base_recipient_rate_per_minute,
    q.submission_burst,
    q.submission_max_concurrency,
    q.submission_min_rate_multiplier,
    q.mta_message_rate_per_minute,
    q.mta_recipient_rate_per_minute,
    q.mta_task_rate_per_minute,
    q.mta_burst,
    q.mta_max_concurrency,
    q.mta_rspamd_scanning_enabled,
    q.reputation_recovery_target_score,
    q.reputation_spam_complaint_weight,
    q.reputation_policy_violation_weight,
    q.reputation_hard_bounce_weight,
    q.reputation_unsubscribe_weight,
    q.reputation_negative_streak_bonus_cap,
    q.reputation_unsubscribe_window_seconds,
    q.reputation_unsubscribe_threshold,
    q.reputation_recovery_quiet_period_seconds,
    q.reputation_recovery_successes_per_point,
    q.abuse_control_enabled,
    q.abuse_auto_pause_enabled,
    q.abuse_evaluation_window_seconds,
    q.abuse_min_egress_tasks,
    q.abuse_suppressed_send_rate_threshold,
    q.abuse_suppression_applied_rate_threshold,
    q.abuse_spam_complaint_rate_threshold,
    q.abuse_hard_bounce_rate_threshold,
    q.abuse_policy_violation_rate_threshold,
    q.abuse_unsubscribe_rate_threshold,
    q.abuse_low_reputation_score_threshold
FROM tenant_guardrail_profiles sp
JOIN tenant_guardrail_limits q ON q.profile_id = sp.id
ORDER BY sp.is_default DESC, sp.profile_ref ASC
LIMIT sqlc.arg('limit')
OFFSET sqlc.arg('offset');

-- name: GetTenantGuardrailProfileWithLimitsByRef :one
SELECT
    sp.id AS profile_id,
    sp.profile_ref,
    sp.display_name,
    sp.description,
    sp.is_active,
    sp.is_default,
    sp.created_at,
    sp.updated_at,
    q.max_submission_listeners,
    q.max_mta_listeners,
    q.max_domains,
    q.max_inbound_routes,
    q.max_api_keys,
    q.max_api_keys_per_listener,
    q.max_script_source_bytes,
    q.max_script_revisions_per_listener,
    q.max_smtp_relays,
    q.max_storage_integrations,
    q.max_http_endpoints,
    q.max_auto_reply_templates,
    q.max_identity_providers,
    q.max_manual_tenant_suppressions,
    q.max_recipient_sets,
    q.max_recipient_set_members,
    q.max_recipient_set_members_per_set,
    q.max_dedicated_ip_leases,
    q.max_dedicated_ip_addresses,
    q.submission_base_recipient_rate_per_minute,
    q.submission_burst,
    q.submission_max_concurrency,
    q.submission_min_rate_multiplier,
    q.mta_message_rate_per_minute,
    q.mta_recipient_rate_per_minute,
    q.mta_task_rate_per_minute,
    q.mta_burst,
    q.mta_max_concurrency,
    q.mta_rspamd_scanning_enabled,
    q.reputation_recovery_target_score,
    q.reputation_spam_complaint_weight,
    q.reputation_policy_violation_weight,
    q.reputation_hard_bounce_weight,
    q.reputation_unsubscribe_weight,
    q.reputation_negative_streak_bonus_cap,
    q.reputation_unsubscribe_window_seconds,
    q.reputation_unsubscribe_threshold,
    q.reputation_recovery_quiet_period_seconds,
    q.reputation_recovery_successes_per_point,
    q.abuse_control_enabled,
    q.abuse_auto_pause_enabled,
    q.abuse_evaluation_window_seconds,
    q.abuse_min_egress_tasks,
    q.abuse_suppressed_send_rate_threshold,
    q.abuse_suppression_applied_rate_threshold,
    q.abuse_spam_complaint_rate_threshold,
    q.abuse_hard_bounce_rate_threshold,
    q.abuse_policy_violation_rate_threshold,
    q.abuse_unsubscribe_rate_threshold,
    q.abuse_low_reputation_score_threshold
FROM tenant_guardrail_profiles sp
JOIN tenant_guardrail_limits q ON q.profile_id = sp.id
WHERE sp.profile_ref = $1
FOR UPDATE OF sp, q;

-- name: SetTenantGuardrailAssignment :one
WITH locked_tenant AS MATERIALIZED (
    SELECT tenant.id FROM tenants tenant WHERE tenant.id = sqlc.arg('tenant_id') FOR UPDATE
), locked_profile AS MATERIALIZED (
    SELECT profile.id
    FROM tenant_guardrail_profiles profile
    WHERE profile.profile_ref = sqlc.arg('profile_ref')
      AND profile.is_active = TRUE
    FOR UPDATE
)
INSERT INTO tenant_guardrail_assignments (tenant_id, profile_id)
SELECT locked_tenant.id, locked_profile.id
FROM locked_tenant CROSS JOIN locked_profile
ON CONFLICT (tenant_id) DO UPDATE SET
    profile_id = EXCLUDED.profile_id,
    updated_at = CURRENT_TIMESTAMP
RETURNING tenant_guardrail_assignments.*;

-- name: SetTenantGuardrailAssignmentByProfileID :one
INSERT INTO tenant_guardrail_assignments (tenant_id, profile_id)
VALUES (
    sqlc.arg('tenant_id'),
    sqlc.arg('profile_id')
)
ON CONFLICT (tenant_id) DO UPDATE SET
    profile_id = EXCLUDED.profile_id,
    updated_at = CURRENT_TIMESTAMP
RETURNING *;

-- name: UpsertTenantGuardrailOverrides :one
INSERT INTO tenant_guardrail_overrides (
    tenant_id,
    max_submission_listeners,
    max_mta_listeners,
    max_domains,
    max_inbound_routes,
    max_api_keys,
    max_api_keys_per_listener,
    max_script_source_bytes,
    max_script_revisions_per_listener,
    max_smtp_relays,
    max_storage_integrations,
    max_http_endpoints,
    max_auto_reply_templates,
    max_identity_providers,
    max_manual_tenant_suppressions,
    max_recipient_sets,
    max_recipient_set_members,
    max_recipient_set_members_per_set,
    max_dedicated_ip_leases,
    max_dedicated_ip_addresses,
    submission_base_recipient_rate_per_minute,
    submission_burst,
    submission_max_concurrency,
    submission_min_rate_multiplier,
    mta_message_rate_per_minute,
    mta_recipient_rate_per_minute,
    mta_task_rate_per_minute,
    mta_burst,
    mta_max_concurrency,
    mta_rspamd_scanning_enabled,
    reputation_recovery_target_score,
    reputation_spam_complaint_weight,
    reputation_policy_violation_weight,
    reputation_hard_bounce_weight,
    reputation_unsubscribe_weight,
    reputation_negative_streak_bonus_cap,
    reputation_unsubscribe_window_seconds,
    reputation_unsubscribe_threshold,
    reputation_recovery_quiet_period_seconds,
    reputation_recovery_successes_per_point,
    abuse_control_enabled,
    abuse_auto_pause_enabled,
    abuse_evaluation_window_seconds,
    abuse_min_egress_tasks,
    abuse_suppressed_send_rate_threshold,
    abuse_suppression_applied_rate_threshold,
    abuse_spam_complaint_rate_threshold,
    abuse_hard_bounce_rate_threshold,
    abuse_policy_violation_rate_threshold,
    abuse_unsubscribe_rate_threshold,
    abuse_low_reputation_score_threshold
) VALUES (
    sqlc.arg('tenant_id'),
    sqlc.narg('max_submission_listeners'),
    sqlc.narg('max_mta_listeners'),
    sqlc.narg('max_domains'),
    sqlc.narg('max_inbound_routes'),
    sqlc.narg('max_api_keys'),
    sqlc.narg('max_api_keys_per_listener'),
    sqlc.narg('max_script_source_bytes'),
    sqlc.narg('max_script_revisions_per_listener'),
    sqlc.narg('max_smtp_relays'),
    sqlc.narg('max_storage_integrations'),
    sqlc.narg('max_http_endpoints'),
    sqlc.narg('max_auto_reply_templates'),
    sqlc.narg('max_identity_providers'),
    sqlc.narg('max_manual_tenant_suppressions'),
    sqlc.narg('max_recipient_sets'),
    sqlc.narg('max_recipient_set_members'),
    sqlc.narg('max_recipient_set_members_per_set'),
    sqlc.narg('max_dedicated_ip_leases'),
    sqlc.narg('max_dedicated_ip_addresses'),
    sqlc.narg('submission_base_recipient_rate_per_minute'),
    sqlc.narg('submission_burst'),
    sqlc.narg('submission_max_concurrency'),
    sqlc.narg('submission_min_rate_multiplier'),
    sqlc.narg('mta_message_rate_per_minute'),
    sqlc.narg('mta_recipient_rate_per_minute'),
    sqlc.narg('mta_task_rate_per_minute'),
    sqlc.narg('mta_burst'),
    sqlc.narg('mta_max_concurrency'),
    sqlc.narg('mta_rspamd_scanning_enabled'),
    sqlc.narg('reputation_recovery_target_score'),
    sqlc.narg('reputation_spam_complaint_weight'),
    sqlc.narg('reputation_policy_violation_weight'),
    sqlc.narg('reputation_hard_bounce_weight'),
    sqlc.narg('reputation_unsubscribe_weight'),
    sqlc.narg('reputation_negative_streak_bonus_cap'),
    sqlc.narg('reputation_unsubscribe_window_seconds'),
    sqlc.narg('reputation_unsubscribe_threshold'),
    sqlc.narg('reputation_recovery_quiet_period_seconds'),
    sqlc.narg('reputation_recovery_successes_per_point'),
    sqlc.narg('abuse_control_enabled'),
    sqlc.narg('abuse_auto_pause_enabled'),
    sqlc.narg('abuse_evaluation_window_seconds'),
    sqlc.narg('abuse_min_egress_tasks'),
    sqlc.narg('abuse_suppressed_send_rate_threshold'),
    sqlc.narg('abuse_suppression_applied_rate_threshold'),
    sqlc.narg('abuse_spam_complaint_rate_threshold'),
    sqlc.narg('abuse_hard_bounce_rate_threshold'),
    sqlc.narg('abuse_policy_violation_rate_threshold'),
    sqlc.narg('abuse_unsubscribe_rate_threshold'),
    sqlc.narg('abuse_low_reputation_score_threshold')
)
ON CONFLICT (tenant_id) DO UPDATE SET
    max_submission_listeners = EXCLUDED.max_submission_listeners,
    max_mta_listeners = EXCLUDED.max_mta_listeners,
    max_domains = EXCLUDED.max_domains,
    max_inbound_routes = EXCLUDED.max_inbound_routes,
    max_api_keys = EXCLUDED.max_api_keys,
    max_api_keys_per_listener = EXCLUDED.max_api_keys_per_listener,
    max_script_source_bytes = EXCLUDED.max_script_source_bytes,
    max_script_revisions_per_listener = EXCLUDED.max_script_revisions_per_listener,
    max_smtp_relays = EXCLUDED.max_smtp_relays,
    max_storage_integrations = EXCLUDED.max_storage_integrations,
    max_http_endpoints = EXCLUDED.max_http_endpoints,
    max_auto_reply_templates = EXCLUDED.max_auto_reply_templates,
    max_identity_providers = EXCLUDED.max_identity_providers,
    max_manual_tenant_suppressions = EXCLUDED.max_manual_tenant_suppressions,
    max_recipient_sets = EXCLUDED.max_recipient_sets,
    max_recipient_set_members = EXCLUDED.max_recipient_set_members,
    max_recipient_set_members_per_set = EXCLUDED.max_recipient_set_members_per_set,
    max_dedicated_ip_leases = EXCLUDED.max_dedicated_ip_leases,
    max_dedicated_ip_addresses = EXCLUDED.max_dedicated_ip_addresses,
    submission_base_recipient_rate_per_minute = EXCLUDED.submission_base_recipient_rate_per_minute,
    submission_burst = EXCLUDED.submission_burst,
    submission_max_concurrency = EXCLUDED.submission_max_concurrency,
    submission_min_rate_multiplier = EXCLUDED.submission_min_rate_multiplier,
    mta_message_rate_per_minute = EXCLUDED.mta_message_rate_per_minute,
    mta_recipient_rate_per_minute = EXCLUDED.mta_recipient_rate_per_minute,
    mta_task_rate_per_minute = EXCLUDED.mta_task_rate_per_minute,
    mta_burst = EXCLUDED.mta_burst,
    mta_max_concurrency = EXCLUDED.mta_max_concurrency,
    mta_rspamd_scanning_enabled = EXCLUDED.mta_rspamd_scanning_enabled,
    reputation_recovery_target_score = EXCLUDED.reputation_recovery_target_score,
    reputation_spam_complaint_weight = EXCLUDED.reputation_spam_complaint_weight,
    reputation_policy_violation_weight = EXCLUDED.reputation_policy_violation_weight,
    reputation_hard_bounce_weight = EXCLUDED.reputation_hard_bounce_weight,
    reputation_unsubscribe_weight = EXCLUDED.reputation_unsubscribe_weight,
    reputation_negative_streak_bonus_cap = EXCLUDED.reputation_negative_streak_bonus_cap,
    reputation_unsubscribe_window_seconds = EXCLUDED.reputation_unsubscribe_window_seconds,
    reputation_unsubscribe_threshold = EXCLUDED.reputation_unsubscribe_threshold,
    reputation_recovery_quiet_period_seconds = EXCLUDED.reputation_recovery_quiet_period_seconds,
    reputation_recovery_successes_per_point = EXCLUDED.reputation_recovery_successes_per_point,
    abuse_control_enabled = EXCLUDED.abuse_control_enabled,
    abuse_auto_pause_enabled = EXCLUDED.abuse_auto_pause_enabled,
    abuse_evaluation_window_seconds = EXCLUDED.abuse_evaluation_window_seconds,
    abuse_min_egress_tasks = EXCLUDED.abuse_min_egress_tasks,
    abuse_suppressed_send_rate_threshold = EXCLUDED.abuse_suppressed_send_rate_threshold,
    abuse_suppression_applied_rate_threshold = EXCLUDED.abuse_suppression_applied_rate_threshold,
    abuse_spam_complaint_rate_threshold = EXCLUDED.abuse_spam_complaint_rate_threshold,
    abuse_hard_bounce_rate_threshold = EXCLUDED.abuse_hard_bounce_rate_threshold,
    abuse_policy_violation_rate_threshold = EXCLUDED.abuse_policy_violation_rate_threshold,
    abuse_unsubscribe_rate_threshold = EXCLUDED.abuse_unsubscribe_rate_threshold,
    abuse_low_reputation_score_threshold = EXCLUDED.abuse_low_reputation_score_threshold,
    updated_at = CURRENT_TIMESTAMP
RETURNING *;

-- name: GetTenantGuardrailOverrides :one
SELECT *
FROM tenant_guardrail_overrides
WHERE tenant_id = $1;

-- name: DeleteTenantGuardrailOverrides :exec
DELETE FROM tenant_guardrail_overrides
WHERE tenant_id = $1;

-- name: GetEffectiveTenantQuotas :one
WITH selected_plan AS (
    SELECT sp.*, 0 AS preference
    FROM tenant_guardrail_assignments a
    JOIN tenant_guardrail_profiles sp ON sp.id = a.profile_id
    WHERE a.tenant_id = sqlc.arg('tenant_id')
    UNION ALL
    SELECT sp.*, 1 AS preference
    FROM tenant_guardrail_profiles sp
    WHERE sp.is_default = TRUE
      AND NOT EXISTS (
          SELECT 1
          FROM tenant_guardrail_assignments a
          WHERE a.tenant_id = sqlc.arg('tenant_id')
      )
    ORDER BY preference
    LIMIT 1
)
SELECT
    sp.id AS profile_id,
    sp.profile_ref,
    sp.display_name AS profile_display_name,
    sp.is_active AS profile_is_active,
    COALESCE(o.max_submission_listeners, q.max_submission_listeners)::int AS max_submission_listeners,
    COALESCE(o.max_mta_listeners, q.max_mta_listeners)::int AS max_mta_listeners,
    COALESCE(o.max_domains, q.max_domains)::int AS max_domains,
    COALESCE(o.max_inbound_routes, q.max_inbound_routes)::int AS max_inbound_routes,
    COALESCE(o.max_api_keys, q.max_api_keys)::int AS max_api_keys,
    COALESCE(o.max_api_keys_per_listener, q.max_api_keys_per_listener)::int AS max_api_keys_per_listener,
    COALESCE(o.max_script_source_bytes, q.max_script_source_bytes)::int AS max_script_source_bytes,
    COALESCE(o.max_script_revisions_per_listener, q.max_script_revisions_per_listener)::int AS max_script_revisions_per_listener,
    COALESCE(o.max_smtp_relays, q.max_smtp_relays)::int AS max_smtp_relays,
    COALESCE(o.max_storage_integrations, q.max_storage_integrations)::int AS max_storage_integrations,
    COALESCE(o.max_http_endpoints, q.max_http_endpoints)::int AS max_http_endpoints,
    COALESCE(o.max_auto_reply_templates, q.max_auto_reply_templates)::int AS max_auto_reply_templates,
    COALESCE(o.max_identity_providers, q.max_identity_providers)::int AS max_identity_providers,
    COALESCE(o.max_manual_tenant_suppressions, q.max_manual_tenant_suppressions)::int AS max_manual_tenant_suppressions,
    COALESCE(o.max_recipient_sets, q.max_recipient_sets)::int AS max_recipient_sets,
    COALESCE(o.max_recipient_set_members, q.max_recipient_set_members)::int AS max_recipient_set_members,
    COALESCE(o.max_recipient_set_members_per_set, q.max_recipient_set_members_per_set)::int AS max_recipient_set_members_per_set,
    COALESCE(o.max_dedicated_ip_leases, q.max_dedicated_ip_leases)::int AS max_dedicated_ip_leases,
    COALESCE(o.max_dedicated_ip_addresses, q.max_dedicated_ip_addresses)::int AS max_dedicated_ip_addresses,
    COALESCE(o.submission_base_recipient_rate_per_minute, q.submission_base_recipient_rate_per_minute)::float8 AS submission_base_recipient_rate_per_minute,
    COALESCE(o.submission_burst, q.submission_burst)::int AS submission_burst,
    COALESCE(o.submission_max_concurrency, q.submission_max_concurrency)::int AS submission_max_concurrency,
    COALESCE(o.submission_min_rate_multiplier, q.submission_min_rate_multiplier)::float8 AS submission_min_rate_multiplier,
    COALESCE(o.mta_message_rate_per_minute, q.mta_message_rate_per_minute)::float8 AS mta_message_rate_per_minute,
    COALESCE(o.mta_recipient_rate_per_minute, q.mta_recipient_rate_per_minute)::float8 AS mta_recipient_rate_per_minute,
    COALESCE(o.mta_task_rate_per_minute, q.mta_task_rate_per_minute)::float8 AS mta_task_rate_per_minute,
    COALESCE(o.mta_burst, q.mta_burst)::int AS mta_burst,
    COALESCE(o.mta_max_concurrency, q.mta_max_concurrency)::int AS mta_max_concurrency,
    COALESCE(o.mta_rspamd_scanning_enabled, q.mta_rspamd_scanning_enabled)::boolean AS mta_rspamd_scanning_enabled,
    COALESCE(o.reputation_recovery_target_score, q.reputation_recovery_target_score)::int AS reputation_recovery_target_score,
    COALESCE(o.reputation_spam_complaint_weight, q.reputation_spam_complaint_weight)::int AS reputation_spam_complaint_weight,
    COALESCE(o.reputation_policy_violation_weight, q.reputation_policy_violation_weight)::int AS reputation_policy_violation_weight,
    COALESCE(o.reputation_hard_bounce_weight, q.reputation_hard_bounce_weight)::int AS reputation_hard_bounce_weight,
    COALESCE(o.reputation_unsubscribe_weight, q.reputation_unsubscribe_weight)::int AS reputation_unsubscribe_weight,
    COALESCE(o.reputation_negative_streak_bonus_cap, q.reputation_negative_streak_bonus_cap)::int AS reputation_negative_streak_bonus_cap,
    COALESCE(o.reputation_unsubscribe_window_seconds, q.reputation_unsubscribe_window_seconds)::bigint AS reputation_unsubscribe_window_seconds,
    COALESCE(o.reputation_unsubscribe_threshold, q.reputation_unsubscribe_threshold)::bigint AS reputation_unsubscribe_threshold,
    COALESCE(o.reputation_recovery_quiet_period_seconds, q.reputation_recovery_quiet_period_seconds)::bigint AS reputation_recovery_quiet_period_seconds,
    COALESCE(o.reputation_recovery_successes_per_point, q.reputation_recovery_successes_per_point)::bigint AS reputation_recovery_successes_per_point,
    COALESCE(o.abuse_control_enabled, q.abuse_control_enabled)::boolean AS abuse_control_enabled,
    COALESCE(o.abuse_auto_pause_enabled, q.abuse_auto_pause_enabled)::boolean AS abuse_auto_pause_enabled,
    COALESCE(o.abuse_evaluation_window_seconds, q.abuse_evaluation_window_seconds)::bigint AS abuse_evaluation_window_seconds,
    COALESCE(o.abuse_min_egress_tasks, q.abuse_min_egress_tasks)::bigint AS abuse_min_egress_tasks,
    COALESCE(o.abuse_suppressed_send_rate_threshold, q.abuse_suppressed_send_rate_threshold)::float8 AS abuse_suppressed_send_rate_threshold,
    COALESCE(o.abuse_suppression_applied_rate_threshold, q.abuse_suppression_applied_rate_threshold)::float8 AS abuse_suppression_applied_rate_threshold,
    COALESCE(o.abuse_spam_complaint_rate_threshold, q.abuse_spam_complaint_rate_threshold)::float8 AS abuse_spam_complaint_rate_threshold,
    COALESCE(o.abuse_hard_bounce_rate_threshold, q.abuse_hard_bounce_rate_threshold)::float8 AS abuse_hard_bounce_rate_threshold,
    COALESCE(o.abuse_policy_violation_rate_threshold, q.abuse_policy_violation_rate_threshold)::float8 AS abuse_policy_violation_rate_threshold,
    COALESCE(o.abuse_unsubscribe_rate_threshold, q.abuse_unsubscribe_rate_threshold)::float8 AS abuse_unsubscribe_rate_threshold,
    COALESCE(o.abuse_low_reputation_score_threshold, q.abuse_low_reputation_score_threshold)::int AS abuse_low_reputation_score_threshold
FROM selected_plan sp
JOIN tenant_guardrail_limits q ON q.profile_id = sp.id
LEFT JOIN tenant_guardrail_overrides o ON o.tenant_id = sqlc.arg('tenant_id');

-- name: GetTenantMTARspamdEntitlement :one
WITH selected_plan AS (
    SELECT sp.*, 0 AS preference
    FROM tenant_guardrail_assignments a
    JOIN tenant_guardrail_profiles sp ON sp.id = a.profile_id
    WHERE a.tenant_id = sqlc.arg('tenant_id')
    UNION ALL
    SELECT sp.*, 1 AS preference
    FROM tenant_guardrail_profiles sp
    WHERE sp.is_default = TRUE
      AND NOT EXISTS (
          SELECT 1
          FROM tenant_guardrail_assignments a
          WHERE a.tenant_id = sqlc.arg('tenant_id')
      )
    ORDER BY preference
    LIMIT 1
)
SELECT COALESCE(o.mta_rspamd_scanning_enabled, q.mta_rspamd_scanning_enabled)::boolean
FROM selected_plan sp
JOIN tenant_guardrail_limits q ON q.profile_id = sp.id
LEFT JOIN tenant_guardrail_overrides o ON o.tenant_id = sqlc.arg('tenant_id');

-- name: GetTenantQuotaUsage :one
SELECT
    (SELECT COUNT(*) FROM listeners l WHERE l.tenant_id = sqlc.arg('tenant_id') AND l.listener_type = 'submission')::bigint AS submission_listeners,
    (SELECT COUNT(*) FROM listeners l WHERE l.tenant_id = sqlc.arg('tenant_id') AND l.listener_type = 'mta')::bigint AS mta_listeners,
    (SELECT COUNT(*) FROM domains d WHERE d.tenant_id = sqlc.arg('tenant_id'))::bigint AS domains,
    (SELECT COUNT(*) FROM inbound_routes ir WHERE ir.tenant_id = sqlc.arg('tenant_id'))::bigint AS inbound_routes,
    (SELECT COUNT(*) FROM api_keys ak WHERE ak.tenant_id = sqlc.arg('tenant_id'))::bigint AS api_keys,
    (
        SELECT COALESCE(MAX(octet_length(script.source)), 0)
        FROM listeners l
        JOIN listener_scripts script ON script.id = l.active_script_revision_id
        WHERE l.tenant_id = sqlc.arg('tenant_id')
    )::bigint AS script_source_bytes,
    (SELECT COUNT(*) FROM smtp_relays sr WHERE sr.tenant_id = sqlc.arg('tenant_id'))::bigint AS smtp_relays,
    (SELECT COUNT(*) FROM storage_integrations si WHERE si.tenant_id = sqlc.arg('tenant_id'))::bigint AS storage_integrations,
    (SELECT COUNT(*) FROM webhook_endpoints we WHERE we.tenant_id = sqlc.arg('tenant_id'))::bigint AS http_endpoints,
    (SELECT COUNT(*) FROM auto_reply_templates art WHERE art.tenant_id = sqlc.arg('tenant_id'))::bigint AS auto_reply_templates,
    (SELECT COUNT(*) FROM tenant_identity_providers tip WHERE tip.tenant_id = sqlc.arg('tenant_id'))::bigint AS identity_providers,
    (
        SELECT COUNT(*)
        FROM tenant_suppression_list tsl
        WHERE tsl.tenant_id = sqlc.arg('tenant_id')
          AND tsl.source IS NULL
    )::bigint AS manual_tenant_suppressions,
    (SELECT COUNT(*) FROM recipient_sets rs WHERE rs.tenant_id = sqlc.arg('tenant_id'))::bigint AS recipient_sets,
    (
        SELECT COUNT(*)
        FROM recipient_set_members rsm
        JOIN recipient_sets rs ON rs.id = rsm.recipient_set_id
        WHERE rs.tenant_id = sqlc.arg('tenant_id')
    )::bigint AS recipient_set_members,
    (SELECT COUNT(*) FROM dedicated_ip_leases dil WHERE dil.tenant_id = sqlc.arg('tenant_id'))::bigint AS dedicated_ip_leases,
    (
        SELECT COUNT(*)
        FROM dedicated_ip_leases dil
        JOIN ip_addresses ip ON ip.pool_id = dil.pool_id
        WHERE dil.tenant_id = sqlc.arg('tenant_id')
    )::bigint AS dedicated_ip_addresses,
    (
        SELECT jsonb_build_object(
            'usage', COUNT(ak.id),
            'listener_id', l.id,
            'listener_display_name', l.display_name
        )
        FROM listeners l
        LEFT JOIN api_keys ak ON ak.listener_id = l.id
        WHERE l.tenant_id = sqlc.arg('tenant_id')
        GROUP BY l.id, l.display_name
        ORDER BY COUNT(ak.id) DESC, l.id ASC
        LIMIT 1
    ) AS api_keys_per_listener,
    (
        SELECT jsonb_build_object(
            'usage', COUNT(script.id),
            'listener_id', l.id,
            'listener_display_name', l.display_name
        )
        FROM listeners l
        LEFT JOIN listener_scripts script ON script.listener_id = l.id
        WHERE l.tenant_id = sqlc.arg('tenant_id')
        GROUP BY l.id, l.display_name
        ORDER BY COUNT(script.id) DESC, l.id ASC
        LIMIT 1
    ) AS script_revisions_per_listener,
    (
        SELECT jsonb_build_object(
            'usage', COUNT(rsm.email_address),
            'recipient_set_id', rs.id,
            'set_ref', rs.set_ref,
            'display_name', rs.display_name
        )
        FROM recipient_sets rs
        LEFT JOIN recipient_set_members rsm ON rsm.recipient_set_id = rs.id
        WHERE rs.tenant_id = sqlc.arg('tenant_id')
        GROUP BY rs.id, rs.set_ref, rs.display_name
        ORDER BY COUNT(rsm.email_address) DESC, rs.id ASC
        LIMIT 1
    ) AS recipient_set_members_per_set;

-- name: CountAPIKeysByListener :one
SELECT COUNT(*)::bigint
FROM api_keys
WHERE listener_id = $1;

-- name: CountListenerScriptRevisions :one
SELECT COUNT(*)::bigint
FROM listener_scripts
WHERE listener_id = $1;

-- name: GetTenantSubmissionThrottlePolicy :one
WITH selected_plan AS (
    SELECT sp.*, 0 AS preference
    FROM tenant_guardrail_assignments a
    JOIN tenant_guardrail_profiles sp ON sp.id = a.profile_id
    WHERE a.tenant_id = sqlc.arg('tenant_id')
    UNION ALL
    SELECT sp.*, 1 AS preference
    FROM tenant_guardrail_profiles sp
    WHERE sp.is_default = TRUE
      AND NOT EXISTS (
          SELECT 1
          FROM tenant_guardrail_assignments a
          WHERE a.tenant_id = sqlc.arg('tenant_id')
      )
    ORDER BY preference
    LIMIT 1
)
SELECT
    COALESCE(o.submission_base_recipient_rate_per_minute, q.submission_base_recipient_rate_per_minute)::float8 AS submission_base_recipient_rate_per_minute,
    COALESCE(o.submission_burst, q.submission_burst)::int AS submission_burst,
    COALESCE(o.submission_max_concurrency, q.submission_max_concurrency)::int AS submission_max_concurrency,
    COALESCE(o.submission_min_rate_multiplier, q.submission_min_rate_multiplier)::float8 AS submission_min_rate_multiplier,
    COALESCE(s.score, 100)::int AS reputation_score
FROM selected_plan sp
JOIN tenant_guardrail_limits q ON q.profile_id = sp.id
LEFT JOIN tenant_guardrail_overrides o ON o.tenant_id = sqlc.arg('tenant_id')
LEFT JOIN tenant_reputation_states s ON s.tenant_id = sqlc.arg('tenant_id');

-- name: GetTenantReputationPolicy :one
WITH selected_plan AS (
    SELECT sp.*, 0 AS preference
    FROM tenant_guardrail_assignments a
    JOIN tenant_guardrail_profiles sp ON sp.id = a.profile_id
    WHERE a.tenant_id = sqlc.arg('tenant_id')
    UNION ALL
    SELECT sp.*, 1 AS preference
    FROM tenant_guardrail_profiles sp
    WHERE sp.is_default = TRUE
      AND NOT EXISTS (
          SELECT 1
          FROM tenant_guardrail_assignments a
          WHERE a.tenant_id = sqlc.arg('tenant_id')
      )
    ORDER BY preference
    LIMIT 1
)
SELECT
    COALESCE(o.reputation_recovery_target_score, q.reputation_recovery_target_score)::int AS reputation_recovery_target_score,
    COALESCE(o.reputation_spam_complaint_weight, q.reputation_spam_complaint_weight)::int AS reputation_spam_complaint_weight,
    COALESCE(o.reputation_policy_violation_weight, q.reputation_policy_violation_weight)::int AS reputation_policy_violation_weight,
    COALESCE(o.reputation_hard_bounce_weight, q.reputation_hard_bounce_weight)::int AS reputation_hard_bounce_weight,
    COALESCE(o.reputation_unsubscribe_weight, q.reputation_unsubscribe_weight)::int AS reputation_unsubscribe_weight,
    COALESCE(o.reputation_negative_streak_bonus_cap, q.reputation_negative_streak_bonus_cap)::int AS reputation_negative_streak_bonus_cap,
    COALESCE(o.reputation_unsubscribe_window_seconds, q.reputation_unsubscribe_window_seconds)::bigint AS reputation_unsubscribe_window_seconds,
    COALESCE(o.reputation_unsubscribe_threshold, q.reputation_unsubscribe_threshold)::bigint AS reputation_unsubscribe_threshold,
    COALESCE(o.reputation_recovery_quiet_period_seconds, q.reputation_recovery_quiet_period_seconds)::bigint AS reputation_recovery_quiet_period_seconds,
    COALESCE(o.reputation_recovery_successes_per_point, q.reputation_recovery_successes_per_point)::bigint AS reputation_recovery_successes_per_point
FROM selected_plan sp
JOIN tenant_guardrail_limits q ON q.profile_id = sp.id
LEFT JOIN tenant_guardrail_overrides o ON o.tenant_id = sqlc.arg('tenant_id');
