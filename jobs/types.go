package jobs

// Scheduler job types enqueued by control-plane producers and executed by the
// scheduler. They are part of the cross-service message contract and must stay
// compatible between producers and consumers.
const (
	// JobTypeTenantZitadelProvision provisions or reconciles a tenant identity in Zitadel.
	JobTypeTenantZitadelProvision = "tenant_zitadel_provision"
	// JobTypeTenantZitadelDelete removes a tenant identity from Zitadel.
	JobTypeTenantZitadelDelete = "tenant_zitadel_delete"
	// JobTypeTenantZitadelIDP reconciles a tenant identity provider in Zitadel.
	JobTypeTenantZitadelIDP = "tenant_zitadel_idp"
	// JobTypeTenantZitadelIDPGrant reconciles an identity-provider grant in Zitadel.
	JobTypeTenantZitadelIDPGrant = "tenant_zitadel_idp_grant"
	// JobTypeDomainDNSProvision provisions managed DNS records for a domain.
	JobTypeDomainDNSProvision = "domain_dns_provision"
	// JobTypeDomainDNSDeprovision removes managed DNS records for a domain.
	JobTypeDomainDNSDeprovision = "domain_dns_deprovision"
	// JobTypeDomainDNSVerify verifies domain DNS ownership records.
	JobTypeDomainDNSVerify = "domain_dns_verify"
	// JobTypeInboundRouteDNSVerify verifies inbound-route DNS records.
	JobTypeInboundRouteDNSVerify = "inbound_route_dns_verify"
)

// DomainDNSDeprovisionPayload carries the tenant and domain identity needed to
// remove managed DNS records and their verification token.
type DomainDNSDeprovisionPayload struct {
	DomainID          string `json:"domain_id"`
	TenantID          string `json:"tenant_id"`
	DomainName        string `json:"domain_name"`
	VerificationToken string `json:"verification_token"`
}

// TenantIdentityProviderPayload identifies the tenant-owned identity provider
// a scheduler job must reconcile.
type TenantIdentityProviderPayload struct {
	TenantID   string `json:"tenant_id"`
	ProviderID string `json:"provider_id"`
}

// NATS trigger subjects emitted when scheduler work is requested. Consumers
// must treat redelivery as normal and keep handlers idempotent.
const (
	// SubjectDNSVerificationRequested signals that DNS verification was requested.
	SubjectDNSVerificationRequested = "dns.verification.requested"
	// SubjectTenantIdentityReconcileRequested signals that tenant identity needs reconciling.
	SubjectTenantIdentityReconcileRequested = "identity.tenant.reconcile.requested"
)

// Trigger sources identifying why scheduler work was requested. They are
// observability and routing metadata only and do not change job semantics.
const (
	// TriggerSourceAPI marks work requested directly by an API call.
	TriggerSourceAPI = "api"
	// TriggerSourcePeriodic marks work requested by a periodic scan.
	TriggerSourcePeriodic = "periodic"
	// TriggerSourceNATS marks work requested by a NATS hint.
	TriggerSourceNATS = "nats"
	// TriggerSourceManual marks work requested manually by an operator.
	TriggerSourceManual = "manual"
)

// Resource types used for scheduler dedupe keys and workflow identity. They
// scope a resource ID to its owning domain so unrelated resources never share
// a workflow.
const (
	// ResourceTypeTenantIdentity scopes a workflow to a tenant identity.
	ResourceTypeTenantIdentity = "tenant_identity"
	// ResourceTypeTenantIDP scopes a workflow to a tenant identity provider.
	ResourceTypeTenantIDP = "tenant_identity_provider"
	// ResourceTypeTenantIDPGrant scopes a workflow to an identity-provider grant.
	ResourceTypeTenantIDPGrant = "tenant_idp_grant"
	// ResourceTypeDomain scopes a workflow to a sending domain.
	ResourceTypeDomain = "domain"
	// ResourceTypeInboundRoute scopes a workflow to an inbound route.
	ResourceTypeInboundRoute = "inbound_route"
)

// DedupeKey joins resource type and ID so periodic scans and duplicate NATS hints
// converge on the same active workflow job instead of multiplying side effects.
func DedupeKey(resourceType, resourceID string) string {
	if resourceType == "" || resourceID == "" {
		return ""
	}
	return resourceType + ":" + resourceID
}
