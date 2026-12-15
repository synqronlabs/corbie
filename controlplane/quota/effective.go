// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package quota

import (
	"encoding/json"

	"uuid"

	quotacheck "corbie.sh/quota"
	db "corbie.sh/store/postgres/gen"
)

// overLimit reports the limits a workspace has passed. A negative limit is unlimited and does not
// appear. Listener- and set-scoped limits use their high-watermark, not a workspace sum.
func overLimit(effective db.GetEffectiveTenantQuotasRow, usage db.GetTenantQuotaUsageRow) map[string]bool {
	out := map[string]bool{}
	setOverLimit(out, quotacheck.SubmissionListeners, effective.MaxSubmissionListeners, usage.SubmissionListeners)
	setOverLimit(out, quotacheck.MTAListeners, effective.MaxMtaListeners, usage.MtaListeners)
	setOverLimit(out, quotacheck.Domains, effective.MaxDomains, usage.Domains)
	setOverLimit(out, quotacheck.InboundRoutes, effective.MaxInboundRoutes, usage.InboundRoutes)
	setOverLimit(out, quotacheck.ListenerCredentials, effective.MaxListenerCredentials, usage.ListenerCredentials)
	setOverLimit(out, quotacheck.ScriptSourceBytes, effective.MaxScriptSourceBytes, usage.ScriptSourceBytes)
	setOverLimit(out, quotacheck.SMTPRelays, effective.MaxSmtpRelays, usage.SmtpRelays)
	setOverLimit(out, quotacheck.StorageIntegrations, effective.MaxStorageIntegrations, usage.StorageIntegrations)
	setOverLimit(out, quotacheck.HTTPEndpoints, effective.MaxHTTPEndpoints, usage.HTTPEndpoints)
	setOverLimit(out, quotacheck.AutoReplyTemplates, effective.MaxAutoReplyTemplates, usage.AutoReplyTemplates)
	setOverLimit(out, quotacheck.ManualSuppressions, effective.MaxManualTenantSuppressions, usage.ManualTenantSuppressions)
	setOverLimit(out, quotacheck.RecipientSets, effective.MaxRecipientSets, usage.RecipientSets)
	setOverLimit(out, quotacheck.RecipientSetMembers, effective.MaxRecipientSetMembers, usage.RecipientSetMembers)
	setOverLimit(out, quotacheck.DedicatedIPLeases, effective.MaxDedicatedIpLeases, usage.DedicatedIpLeases)
	setOverLimit(out, quotacheck.DedicatedIPAddresses, effective.MaxDedicatedIpAddresses, usage.DedicatedIpAddresses)
	setOverLimit(out, quotacheck.ListenerCredentialsPerListener, effective.MaxListenerCredentialsPerListener, listenerScopedValue(usage.ListenerCredentialsPerListener))
	setOverLimit(out, quotacheck.ScriptRevisionsPerListener, effective.MaxScriptRevisionsPerListener, listenerScopedValue(usage.ScriptRevisionsPerListener))
	setOverLimit(out, quotacheck.WebhookSubscriptionsPerListener, effective.MaxWebhookSubscriptionsPerListener, listenerScopedValue(usage.WebhookSubscriptionsPerListener))
	setOverLimit(out, quotacheck.RecipientSetMembersPerSet, effective.MaxRecipientSetMembersPerSet, setScopedValue(usage.RecipientSetMembersPerSet))
	return out
}

// setOverLimit records a passed limit. A negative limit is unlimited.
func setOverLimit(out map[string]bool, resource quotacheck.Resource, limit int32, usage int64) {
	if limit >= 0 {
		out[string(resource)] = usage > int64(limit)
	}
}

// listenerScopedQuotaUsage is the stored high-watermark for a limit that applies inside one
// listener.
type listenerScopedQuotaUsage struct {
	Usage               int64     `json:"usage"`
	ListenerID          uuid.UUID `json:"listener_id"`
	ListenerDisplayName string    `json:"listener_display_name"`
}

// recipientSetScopedQuotaUsage is the stored high-watermark for a limit that applies inside one
// recipient set.
type recipientSetScopedQuotaUsage struct {
	Usage          int64     `json:"usage"`
	RecipientSetID uuid.UUID `json:"recipient_set_id"`
	SetRef         string    `json:"set_ref"`
	DisplayName    *string   `json:"display_name"`
}

// decodeListenerScopedUsage reads a listener high-watermark, reporting false when the workspace has
// no listener.
func decodeListenerScopedUsage(raw []byte) (listenerScopedQuotaUsage, bool) {
	if len(raw) == 0 {
		return listenerScopedQuotaUsage{}, false
	}
	var decoded listenerScopedQuotaUsage
	if err := json.Unmarshal(raw, &decoded); err != nil {
		return listenerScopedQuotaUsage{}, false
	}
	return decoded, true
}

// decodeSetScopedUsage reads a recipient-set high-watermark, reporting false when the workspace has
// no set.
func decodeSetScopedUsage(raw []byte) (recipientSetScopedQuotaUsage, bool) {
	if len(raw) == 0 {
		return recipientSetScopedQuotaUsage{}, false
	}
	var decoded recipientSetScopedQuotaUsage
	if err := json.Unmarshal(raw, &decoded); err != nil {
		return recipientSetScopedQuotaUsage{}, false
	}
	return decoded, true
}

// listenerScopedValue is a listener high-watermark, or zero when there is none.
func listenerScopedValue(raw []byte) int64 {
	usage, ok := decodeListenerScopedUsage(raw)
	if !ok {
		return 0
	}
	return usage.Usage
}

// setScopedValue is a recipient-set high-watermark, or zero when there is none.
func setScopedValue(raw []byte) int64 {
	usage, ok := decodeSetScopedUsage(raw)
	if !ok {
		return 0
	}
	return usage.Usage
}
