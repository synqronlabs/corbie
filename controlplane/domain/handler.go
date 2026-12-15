// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package domain

import (
	"context"

	"corbie.sh/controlplane/api"
	"corbie.sh/controlplane/api/gen"
	"corbie.sh/controlplane/tenant"
	db "corbie.sh/store/postgres/gen"
)

// Handler answers the domain and sending-domain policy operations. The composed server embeds it.
type Handler struct {
	svc  *Service
	errs *api.Errors
}

// NewHandler returns the Handler, answering failures with errs.
func NewHandler(svc *Service, errs *api.Errors) *Handler {
	return &Handler{svc: svc, errs: errs}
}

// CreateDomain onboards a sending domain: 201 for a new one, 200 for an inbound-only domain now
// enabled for sending, and 202 when its DNS is still being published.
func (h *Handler) CreateDomain(ctx context.Context, req *gen.CreateDomainRequest, params gen.CreateDomainParams) (gen.CreateDomainRes, error) {
	t, err := tenant.Current(ctx)
	if err != nil {
		return api.Fail[gen.CreateDomainRes](ctx, h.errs, err), nil
	}
	domain, outcome, err := h.svc.Create(ctx, t, req.DomainName, req.DmarcReportAddress.Or(""))
	if err != nil {
		return api.Fail[gen.CreateDomainRes](ctx, h.errs, err), nil
	}
	headers := gen.DomainHeaders{
		Location: gen.NewOptString("/v1/tenants/" + string(params.Slug) + "/domains/" + domain.ID.String()),
		XTraceID: api.TraceID(ctx),
		Response: h.toAPI(domain),
	}
	switch outcome {
	case Promoted:
		return (*gen.CreateDomainOK)(&headers), nil
	case Queued:
		return (*gen.CreateDomainAccepted)(&headers), nil
	default:
		return (*gen.CreateDomainCreated)(&headers), nil
	}
}

// ListDomains returns one page of the workspace's domains in name order.
func (h *Handler) ListDomains(ctx context.Context, params gen.ListDomainsParams) (gen.ListDomainsRes, error) {
	t, err := tenant.Current(ctx)
	if err != nil {
		return api.Fail[gen.ListDomainsRes](ctx, h.errs, err), nil
	}
	filter := listFilter(params)
	page, err := ParsePage(t, filter, params.PageSize.Or(api.DefaultPageSize), params.PageToken.Or(""))
	if err != nil {
		return api.Fail[gen.ListDomainsRes](ctx, h.errs, err), nil
	}
	rows, err := h.svc.List(ctx, t, filter, page)
	if err != nil {
		return api.Fail[gen.ListDomainsRes](ctx, h.errs, err), nil
	}
	rows, tokens, err := api.Paginate(rows, page, func(d db.Domain) []string { return []string{d.DomainName, d.ID.String()} })
	if err != nil {
		return api.Fail[gen.ListDomainsRes](ctx, h.errs, err), nil
	}
	out := make([]gen.Domain, len(rows))
	for i, row := range rows {
		out[i] = h.toAPI(row)
	}
	res := &gen.ListDomainsOKHeaders{XTraceID: api.TraceID(ctx), Response: out}
	if tokens.Next != "" {
		res.XNextPageToken = gen.NewOptString(tokens.Next)
	}
	return res, nil
}

// GetDomain returns the workspace's domain.
func (h *Handler) GetDomain(ctx context.Context, params gen.GetDomainParams) (gen.GetDomainRes, error) {
	t, err := tenant.Current(ctx)
	if err != nil {
		return api.Fail[gen.GetDomainRes](ctx, h.errs, err), nil
	}
	domain, err := h.svc.Get(ctx, t, params.DomainID)
	if err != nil {
		return api.Fail[gen.GetDomainRes](ctx, h.errs, err), nil
	}
	return &gen.GetDomainOKHeaders{XTraceID: api.TraceID(ctx), Response: h.toAPI(domain)}, nil
}

// ReplaceDomain replaces the domain's DMARC report address, null unsetting it, and switches its
// sending on or off.
func (h *Handler) ReplaceDomain(ctx context.Context, req *gen.ReplaceDomainRequest, params gen.ReplaceDomainParams) (gen.ReplaceDomainRes, error) {
	t, err := tenant.Current(ctx)
	if err != nil {
		return api.Fail[gen.ReplaceDomainRes](ctx, h.errs, err), nil
	}
	// Null and an empty string are told apart: only null is allowed when sending is switched off.
	var report *string
	if value, ok := req.DmarcReportAddress.Get(); ok {
		report = &value
	}
	domain, err := h.svc.Replace(ctx, t, params.DomainID, ReplaceInput{ReportAddress: report, SendingEnabled: req.SendingEnabled})
	if err != nil {
		return api.Fail[gen.ReplaceDomainRes](ctx, h.errs, err), nil
	}
	return &gen.GetDomainOKHeaders{XTraceID: api.TraceID(ctx), Response: h.toAPI(domain)}, nil
}

// DeleteDomain removes the workspace's domain.
func (h *Handler) DeleteDomain(ctx context.Context, params gen.DeleteDomainParams) (gen.DeleteDomainRes, error) {
	t, err := tenant.Current(ctx)
	if err != nil {
		return api.Fail[gen.DeleteDomainRes](ctx, h.errs, err), nil
	}
	if err := h.svc.Delete(ctx, t, params.DomainID); err != nil {
		return api.Fail[gen.DeleteDomainRes](ctx, h.errs, err), nil
	}
	return &gen.DeleteDomainNoContent{XTraceID: api.TraceID(ctx)}, nil
}

// listFilter is the list's query parameters as a Filter.
func listFilter(params gen.ListDomainsParams) Filter {
	var f Filter
	if q, ok := params.Q.Get(); ok {
		f.Search = &q
	}
	if status, ok := params.Status.Get(); ok {
		value := string(status)
		f.Status = &value
	}
	f.SPFVerified = optBool(params.SpfVerified)
	f.DKIMVerified = optBool(params.DkimVerified)
	f.DMARCVerified = optBool(params.DmarcVerified)
	f.SendingEnabled = optBool(params.SendingEnabled)
	return f
}

func optBool(o gen.OptBool) *bool {
	if v, ok := o.Get(); ok {
		return &v
	}
	return nil
}

// RotateDomainDKIMKey asks for a rotation of the domain's DKIM key now.
func (h *Handler) RotateDomainDKIMKey(ctx context.Context, params gen.RotateDomainDKIMKeyParams) (gen.RotateDomainDKIMKeyRes, error) {
	t, err := tenant.Current(ctx)
	if err != nil {
		return api.Fail[gen.RotateDomainDKIMKeyRes](ctx, h.errs, err), nil
	}
	domain, err := h.svc.RotateDKIMKey(ctx, t, params.DomainID)
	if err != nil {
		return api.Fail[gen.RotateDomainDKIMKeyRes](ctx, h.errs, err), nil
	}
	return &gen.GetDomainOKHeaders{XTraceID: api.TraceID(ctx), Response: h.toAPI(domain)}, nil
}

// toAPI is the domain as the API shows it, with the records it needs in the workspace's DNS.
func (h *Handler) toAPI(domain db.Domain) gen.Domain {
	out := gen.Domain{
		ID: domain.ID, TenantID: domain.TenantID, DomainName: domain.DomainName,
		VerificationToken: domain.VerificationToken, SendingEnabled: domain.SendingEnabled,
		SpfVerified: isTrue(domain.SpfVerified), DkimVerified: isTrue(domain.DkimVerified), DmarcVerified: isTrue(domain.DmarcVerified),
		Status: gen.DomainStatus(text(domain.Status)), DkimActiveSelector: text(domain.DkimActiveSelector),
		DkimRotatedAt: domain.DkimRotatedAt.UTC(),
	}
	if domain.DkimRotationRequestedAt.Valid {
		out.DkimRotationRequestedAt = gen.NewNilDateTime(domain.DkimRotationRequestedAt.Time.UTC())
	}
	if domain.DmarcReportAddress != nil {
		out.DmarcReportAddress = gen.NewNilString(*domain.DmarcReportAddress)
	}
	if domain.DnsLastCheckedAt.Valid {
		out.DNSLastCheckedAt = gen.NewNilDateTime(domain.DnsLastCheckedAt.Time.UTC())
	}
	for _, record := range h.svc.Instructions(domain) {
		out.RequiredCustomerRecords = append(out.RequiredCustomerRecords, gen.DNSInstructionRecord{
			Purpose: gen.NewOptString(record.Purpose), Name: record.Name, Type: gen.DNSInstructionRecordType(record.Type),
			Value: record.Value, Verified: gen.NewOptBool(record.Verified),
		})
	}
	return out
}

func text(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}
