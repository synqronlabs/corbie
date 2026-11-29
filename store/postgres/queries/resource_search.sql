-- name: SearchTenantResources :many
-- Keep each branch's search predicate aligned with its expression index in
-- 00065_tenant_resource_search_trigram_indexes.sql.
WITH candidates AS (
    SELECT
        'domain'::text AS resource_type,
        d.id::text AS resource_id,
        NULL::text AS parent_resource_id,
        d.domain_name::text AS label,
        d.domain_name::text AS reference,
        concat('Sending domain · ', d.status)::text AS description
    FROM domains d
    WHERE d.tenant_id = sqlc.arg('tenant_id')
      AND d.sending_enabled = TRUE
      AND 'domain' = ANY(sqlc.arg('resource_types')::text[])
      AND lower(
          d.id::text || ' ' || d.domain_name || ' ' || d.domain_name || ' ' ||
          'Sending domain · ' || coalesce(d.status, '')
      ) LIKE '%' || sqlc.arg('query')::text || '%'

    UNION ALL

    SELECT
        'listener'::text,
        l.id::text,
        NULL::text,
        l.display_name::text,
        l.id::text,
        concat(initcap(l.stream_type), ' · ', l.listener_type)::text
    FROM listeners l
    WHERE l.tenant_id = sqlc.arg('tenant_id')
      AND 'listener' = ANY(sqlc.arg('resource_types')::text[])
      AND lower(
          l.id::text || ' ' || l.display_name || ' ' || l.id::text || ' ' ||
          initcap(l.stream_type) || ' · ' || l.listener_type
      ) LIKE '%' || sqlc.arg('query')::text || '%'

    UNION ALL

    SELECT
        'api_key'::text,
        ak.id::text,
        ak.listener_id::text,
        ak.key_prefix::text,
        ak.key_prefix::text,
        'Submission API key'::text
    FROM api_keys ak
    WHERE ak.tenant_id = sqlc.arg('tenant_id')
      AND 'api_key' = ANY(sqlc.arg('resource_types')::text[])
      AND lower(
          ak.id::text || ' ' || ak.key_prefix || ' ' || ak.key_prefix || ' ' ||
          'Submission API key'
      ) LIKE '%' || sqlc.arg('query')::text || '%'

    UNION ALL

    SELECT
        'inbound_route'::text,
        ir.id::text,
        ir.mta_listener_id::text,
        ir.domain_name::text,
        ir.domain_name::text,
        CASE WHEN ir.is_verified THEN 'Verified inbound route' ELSE 'Unverified inbound route' END::text
    FROM inbound_routes ir
    WHERE ir.tenant_id = sqlc.arg('tenant_id')
      AND 'inbound_route' = ANY(sqlc.arg('resource_types')::text[])
      AND lower(
          ir.id::text || ' ' || ir.domain_name || ' ' || ir.domain_name || ' ' ||
          CASE WHEN ir.is_verified THEN 'Verified inbound route' ELSE 'Unverified inbound route' END
      ) LIKE '%' || sqlc.arg('query')::text || '%'

    UNION ALL

    SELECT
        'smtp_relay'::text,
        sr.id::text,
        NULL::text,
        sr.display_name::text,
        sr.relay_ref::text,
        CASE WHEN sr.is_active THEN 'Active SMTP relay' ELSE 'Inactive SMTP relay' END::text
    FROM smtp_relays sr
    WHERE sr.tenant_id = sqlc.arg('tenant_id')
      AND 'smtp_relay' = ANY(sqlc.arg('resource_types')::text[])
      AND lower(
          sr.id::text || ' ' || sr.display_name || ' ' || sr.relay_ref || ' ' ||
          CASE WHEN sr.is_active THEN 'Active SMTP relay' ELSE 'Inactive SMTP relay' END
      ) LIKE '%' || sqlc.arg('query')::text || '%'

    UNION ALL

    SELECT
        'storage_integration'::text,
        si.id::text,
        NULL::text,
        si.display_name::text,
        si.storage_ref::text,
        CASE WHEN si.is_active THEN 'Active object storage' ELSE 'Inactive object storage' END::text
    FROM storage_integrations si
    WHERE si.tenant_id = sqlc.arg('tenant_id')
      AND 'storage_integration' = ANY(sqlc.arg('resource_types')::text[])
      AND lower(
          si.id::text || ' ' || si.display_name || ' ' || si.storage_ref || ' ' ||
          CASE WHEN si.is_active THEN 'Active object storage' ELSE 'Inactive object storage' END
      ) LIKE '%' || sqlc.arg('query')::text || '%'

    UNION ALL

    SELECT
        'webhook_endpoint'::text,
        we.id::text,
        NULL::text,
        we.display_name::text,
        we.webhook_ref::text,
        CASE WHEN we.is_active THEN 'Active webhook endpoint' ELSE 'Inactive webhook endpoint' END::text
    FROM webhook_endpoints we
    WHERE we.tenant_id = sqlc.arg('tenant_id')
      AND 'webhook_endpoint' = ANY(sqlc.arg('resource_types')::text[])
      AND lower(
          we.id::text || ' ' || we.display_name || ' ' || we.webhook_ref || ' ' ||
          CASE WHEN we.is_active THEN 'Active webhook endpoint' ELSE 'Inactive webhook endpoint' END
      ) LIKE '%' || sqlc.arg('query')::text || '%'

    UNION ALL

    SELECT
        'identity_provider'::text,
        idp.id::text,
        NULL::text,
        idp.display_name::text,
        idp.idp_ref::text,
        concat(upper(idp.provider_type), ' · ', idp.issuer)::text
    FROM tenant_identity_providers idp
    WHERE idp.tenant_id = sqlc.arg('tenant_id')
      AND 'identity_provider' = ANY(sqlc.arg('resource_types')::text[])
      AND lower(
          idp.id::text || ' ' || idp.display_name || ' ' || idp.idp_ref || ' ' ||
          upper(idp.provider_type) || ' · ' || idp.issuer
      ) LIKE '%' || sqlc.arg('query')::text || '%'

    UNION ALL

    SELECT
        'auto_reply_template'::text,
        art.id::text,
        NULL::text,
        art.display_name::text,
        art.template_ref::text,
        concat('Auto reply from ', art.from_address)::text
    FROM auto_reply_templates art
    WHERE art.tenant_id = sqlc.arg('tenant_id')
      AND 'auto_reply_template' = ANY(sqlc.arg('resource_types')::text[])
      AND lower(
          art.id::text || ' ' || art.display_name || ' ' || art.template_ref || ' ' ||
          'Auto reply from ' || art.from_address
      ) LIKE '%' || sqlc.arg('query')::text || '%'

    UNION ALL

    SELECT
        'recipient_set'::text,
        rs.id::text,
        NULL::text,
        coalesce(rs.display_name, rs.set_ref)::text,
        rs.set_ref::text,
        coalesce(rs.description, 'Recipient set')::text
    FROM recipient_sets rs
    WHERE rs.tenant_id = sqlc.arg('tenant_id')
      AND 'recipient_set' = ANY(sqlc.arg('resource_types')::text[])
      AND lower(
          rs.id::text || ' ' || coalesce(rs.display_name, rs.set_ref) || ' ' || rs.set_ref || ' ' ||
          coalesce(rs.description, 'Recipient set')
      ) LIKE '%' || sqlc.arg('query')::text || '%'

    UNION ALL

    SELECT
        'suppression'::text,
        tsl.email_address::text,
        NULL::text,
        tsl.email_address::text,
        tsl.email_address::text,
        coalesce(tsl.reason, 'Tenant suppression')::text
    FROM tenant_suppression_list tsl
    WHERE tsl.tenant_id = sqlc.arg('tenant_id')
      AND 'suppression' = ANY(sqlc.arg('resource_types')::text[])
      AND lower(
          tsl.email_address || ' ' || tsl.email_address || ' ' || tsl.email_address || ' ' ||
          coalesce(tsl.reason, 'Tenant suppression')
      ) LIKE '%' || sqlc.arg('query')::text || '%'
)
SELECT resource_type, resource_id, parent_resource_id, label, reference, description
FROM candidates
ORDER BY
    CASE
        WHEN lower(resource_id) = sqlc.arg('query')::text
          OR lower(label) = sqlc.arg('query')::text
          OR lower(reference) = sqlc.arg('query')::text THEN 0
        WHEN lower(label) LIKE sqlc.arg('query')::text || '%'
          OR lower(reference) LIKE sqlc.arg('query')::text || '%' THEN 1
        ELSE 2
    END,
    lower(label),
    resource_type,
    resource_id
LIMIT sqlc.arg('limit')
OFFSET sqlc.arg('offset');

-- name: SearchTenantResourcesV2 :many
-- Keep each branch's search predicate aligned with its expression index in
-- 00065_tenant_resource_search_trigram_indexes.sql.
WITH candidates AS (
    SELECT
        'domain'::text AS resource_type,
        d.id::text AS resource_id,
        NULL::text AS parent_resource_id,
        d.domain_name::text AS label,
        d.domain_name::text AS reference,
        concat('Sending domain · ', d.status)::text AS description
    FROM domains d
    WHERE d.tenant_id = sqlc.arg('tenant_id')
      AND 'domain' = ANY(sqlc.arg('resource_types')::text[])
      AND lower(
          d.id::text || ' ' || d.domain_name || ' ' || d.domain_name || ' ' ||
          'Sending domain · ' || coalesce(d.status, '')
      ) LIKE '%' || sqlc.arg('query')::text || '%'

    UNION ALL

    SELECT
        'listener'::text,
        l.id::text,
        NULL::text,
        l.display_name::text,
        l.id::text,
        concat(initcap(l.stream_type), ' · ', l.listener_type)::text
    FROM listeners l
    WHERE l.tenant_id = sqlc.arg('tenant_id')
      AND 'listener' = ANY(sqlc.arg('resource_types')::text[])
      AND lower(
          l.id::text || ' ' || l.display_name || ' ' || l.id::text || ' ' ||
          initcap(l.stream_type) || ' · ' || l.listener_type
      ) LIKE '%' || sqlc.arg('query')::text || '%'

    UNION ALL

    SELECT
        'api_key'::text,
        ak.id::text,
        ak.listener_id::text,
        ak.key_prefix::text,
        ak.key_prefix::text,
        'Submission API key'::text
    FROM api_keys ak
    WHERE ak.tenant_id = sqlc.arg('tenant_id')
      AND 'api_key' = ANY(sqlc.arg('resource_types')::text[])
      AND lower(
          ak.id::text || ' ' || ak.key_prefix || ' ' || ak.key_prefix || ' ' ||
          'Submission API key'
      ) LIKE '%' || sqlc.arg('query')::text || '%'

    UNION ALL

    SELECT
        'inbound_route'::text,
        ir.id::text,
        ir.mta_listener_id::text,
        ir.domain_name::text,
        ir.domain_name::text,
        CASE WHEN ir.is_verified THEN 'Verified inbound route' ELSE 'Unverified inbound route' END::text
    FROM inbound_routes ir
    WHERE ir.tenant_id = sqlc.arg('tenant_id')
      AND 'inbound_route' = ANY(sqlc.arg('resource_types')::text[])
      AND lower(
          ir.id::text || ' ' || ir.domain_name || ' ' || ir.domain_name || ' ' ||
          CASE WHEN ir.is_verified THEN 'Verified inbound route' ELSE 'Unverified inbound route' END
      ) LIKE '%' || sqlc.arg('query')::text || '%'

    UNION ALL

    SELECT
        'smtp_relay'::text,
        sr.id::text,
        NULL::text,
        sr.display_name::text,
        sr.relay_ref::text,
        CASE WHEN sr.is_active THEN 'Active SMTP relay' ELSE 'Inactive SMTP relay' END::text
    FROM smtp_relays sr
    WHERE sr.tenant_id = sqlc.arg('tenant_id')
      AND 'smtp_relay' = ANY(sqlc.arg('resource_types')::text[])
      AND lower(
          sr.id::text || ' ' || sr.display_name || ' ' || sr.relay_ref || ' ' ||
          CASE WHEN sr.is_active THEN 'Active SMTP relay' ELSE 'Inactive SMTP relay' END
      ) LIKE '%' || sqlc.arg('query')::text || '%'

    UNION ALL

    SELECT
        'storage_integration'::text,
        si.id::text,
        NULL::text,
        si.display_name::text,
        si.storage_ref::text,
        CASE WHEN si.is_active THEN 'Active object storage' ELSE 'Inactive object storage' END::text
    FROM storage_integrations si
    WHERE si.tenant_id = sqlc.arg('tenant_id')
      AND 'storage_integration' = ANY(sqlc.arg('resource_types')::text[])
      AND lower(
          si.id::text || ' ' || si.display_name || ' ' || si.storage_ref || ' ' ||
          CASE WHEN si.is_active THEN 'Active object storage' ELSE 'Inactive object storage' END
      ) LIKE '%' || sqlc.arg('query')::text || '%'

    UNION ALL

    SELECT
        'webhook_endpoint'::text,
        we.id::text,
        NULL::text,
        we.display_name::text,
        we.webhook_ref::text,
        CASE WHEN we.is_active THEN 'Active webhook endpoint' ELSE 'Inactive webhook endpoint' END::text
    FROM webhook_endpoints we
    WHERE we.tenant_id = sqlc.arg('tenant_id')
      AND 'webhook_endpoint' = ANY(sqlc.arg('resource_types')::text[])
      AND lower(
          we.id::text || ' ' || we.display_name || ' ' || we.webhook_ref || ' ' ||
          CASE WHEN we.is_active THEN 'Active webhook endpoint' ELSE 'Inactive webhook endpoint' END
      ) LIKE '%' || sqlc.arg('query')::text || '%'

    UNION ALL

    SELECT
        'identity_provider'::text,
        idp.id::text,
        NULL::text,
        idp.display_name::text,
        idp.idp_ref::text,
        concat(upper(idp.provider_type), ' · ', idp.issuer)::text
    FROM tenant_identity_providers idp
    WHERE idp.tenant_id = sqlc.arg('tenant_id')
      AND 'identity_provider' = ANY(sqlc.arg('resource_types')::text[])
      AND lower(
          idp.id::text || ' ' || idp.display_name || ' ' || idp.idp_ref || ' ' ||
          upper(idp.provider_type) || ' · ' || idp.issuer
      ) LIKE '%' || sqlc.arg('query')::text || '%'

    UNION ALL

    SELECT
        'auto_reply_template'::text,
        art.id::text,
        NULL::text,
        art.display_name::text,
        art.template_ref::text,
        concat('Auto reply from ', art.from_address)::text
    FROM auto_reply_templates art
    WHERE art.tenant_id = sqlc.arg('tenant_id')
      AND 'auto_reply_template' = ANY(sqlc.arg('resource_types')::text[])
      AND lower(
          art.id::text || ' ' || art.display_name || ' ' || art.template_ref || ' ' ||
          'Auto reply from ' || art.from_address
      ) LIKE '%' || sqlc.arg('query')::text || '%'

    UNION ALL

    SELECT
        'recipient_set'::text,
        rs.id::text,
        NULL::text,
        coalesce(rs.display_name, rs.set_ref)::text,
        rs.set_ref::text,
        coalesce(rs.description, 'Recipient set')::text
    FROM recipient_sets rs
    WHERE rs.tenant_id = sqlc.arg('tenant_id')
      AND 'recipient_set' = ANY(sqlc.arg('resource_types')::text[])
      AND lower(
          rs.id::text || ' ' || coalesce(rs.display_name, rs.set_ref) || ' ' || rs.set_ref || ' ' ||
          coalesce(rs.description, 'Recipient set')
      ) LIKE '%' || sqlc.arg('query')::text || '%'

    UNION ALL

    SELECT
        'suppression'::text,
        tsl.email_address::text,
        NULL::text,
        tsl.email_address::text,
        tsl.email_address::text,
        coalesce(tsl.reason, 'Tenant suppression')::text
    FROM tenant_suppression_list tsl
    WHERE tsl.tenant_id = sqlc.arg('tenant_id')
      AND 'suppression' = ANY(sqlc.arg('resource_types')::text[])
      AND lower(
          tsl.email_address || ' ' || tsl.email_address || ' ' || tsl.email_address || ' ' ||
          coalesce(tsl.reason, 'Tenant suppression')
      ) LIKE '%' || sqlc.arg('query')::text || '%'
), scored AS (
    SELECT *, CASE WHEN lower(resource_id) = sqlc.arg('query')::text OR lower(label) = sqlc.arg('query')::text OR lower(reference) = sqlc.arg('query')::text THEN 0 WHEN lower(label) LIKE sqlc.arg('query')::text || '%' OR lower(reference) LIKE sqlc.arg('query')::text || '%' THEN 1 ELSE 2 END::int AS relevance, lower(label)::text AS sort_label
    FROM candidates
)
SELECT resource_type, resource_id, parent_resource_id, label, reference, description, relevance, sort_label
FROM scored
WHERE NOT sqlc.arg('has_cursor')::boolean
   OR (relevance, sort_label, resource_type, resource_id) > (sqlc.arg('after_relevance')::int, sqlc.arg('after_label')::text, sqlc.arg('after_resource_type')::text, sqlc.arg('after_resource_id')::text)
ORDER BY relevance, sort_label, resource_type, resource_id
LIMIT sqlc.arg('limit');
