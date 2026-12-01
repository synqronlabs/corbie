package inboundroute

import (
	"context"
	stduuid "uuid"

	"github.com/google/uuid"

	"corbie.sh/controlplane/api"
	"corbie.sh/controlplane/api/gen"
	"corbie.sh/controlplane/tenant"
	db "corbie.sh/store/postgres/gen"
)

// Handler answers the inbound-route operations. The composed server embeds it.
type Handler struct {
	svc  *Service
	errs *api.Errors
}

// NewHandler returns the Handler, answering failures with errs.
func NewHandler(svc *Service, errs *api.Errors) *Handler { return &Handler{svc: svc, errs: errs} }

// CreateInboundRoute adds an inbound route, optionally onboarding an inbound-only domain first.
func (h *Handler) CreateInboundRoute(ctx context.Context, req *gen.CreateInboundRouteRequest, params gen.CreateInboundRouteParams) (gen.CreateInboundRouteRes, error) {
	t, err := tenant.Current(ctx)
	if err != nil {
		return api.Fail[gen.CreateInboundRouteRes](ctx, h.errs, err), nil
	}
	route, err := h.svc.Create(ctx, t, CreateInput{
		ListenerID: uuid.UUID(req.MtaListenerID), DomainName: req.DomainName,
		OnboardDomainIfMissing: req.OnboardDomainIfMissing.Or(false),
	})
	if err != nil {
		return api.Fail[gen.CreateInboundRouteRes](ctx, h.errs, err), nil
	}
	return &gen.InboundRouteHeaders{
		Location: gen.NewOptString("/v1/tenants/" + string(params.Slug) + "/inbound-routes/" + route.ID.String()),
		XTraceID: api.TraceID(ctx),
		Response: h.toAPI(route),
	}, nil
}

// ListInboundRoutes returns one page of the workspace's inbound routes in domain order.
func (h *Handler) ListInboundRoutes(ctx context.Context, params gen.ListInboundRoutesParams) (gen.ListInboundRoutesRes, error) {
	t, err := tenant.Current(ctx)
	if err != nil {
		return api.Fail[gen.ListInboundRoutesRes](ctx, h.errs, err), nil
	}
	filter, err := listFilter(params)
	if err != nil {
		return api.Fail[gen.ListInboundRoutesRes](ctx, h.errs, err), nil
	}
	page, err := ParsePage(t, filter, params.PageSize.Or(api.DefaultPageSize), params.PageToken.Or(""))
	if err != nil {
		return api.Fail[gen.ListInboundRoutesRes](ctx, h.errs, err), nil
	}
	rows, err := h.svc.List(ctx, t, filter, page)
	if err != nil {
		return api.Fail[gen.ListInboundRoutesRes](ctx, h.errs, err), nil
	}
	rows, tokens, err := api.Paginate(rows, page, func(row db.InboundRoute) []string {
		return []string{row.DomainName, row.ID.String()}
	})
	if err != nil {
		return api.Fail[gen.ListInboundRoutesRes](ctx, h.errs, err), nil
	}
	out := make([]gen.InboundRoute, len(rows))
	for i, row := range rows {
		out[i] = h.toAPI(row)
	}
	res := &gen.ListInboundRoutesOKHeaders{XTraceID: api.TraceID(ctx), Response: out}
	if tokens.Next != "" {
		res.XNextPageToken = gen.NewOptString(tokens.Next)
	}
	return res, nil
}

// GetInboundRoute returns the workspace's inbound route.
func (h *Handler) GetInboundRoute(ctx context.Context, params gen.GetInboundRouteParams) (gen.GetInboundRouteRes, error) {
	t, err := tenant.Current(ctx)
	if err != nil {
		return api.Fail[gen.GetInboundRouteRes](ctx, h.errs, err), nil
	}
	route, err := h.svc.Get(ctx, t, uuid.UUID(params.RouteID))
	if err != nil {
		return api.Fail[gen.GetInboundRouteRes](ctx, h.errs, err), nil
	}
	return &gen.GetInboundRouteOKHeaders{XTraceID: api.TraceID(ctx), Response: h.toAPI(route)}, nil
}

// UpdateInboundRoute replaces the route's listener and domain.
func (h *Handler) UpdateInboundRoute(ctx context.Context, req *gen.UpdateInboundRouteRequest, params gen.UpdateInboundRouteParams) (gen.UpdateInboundRouteRes, error) {
	t, err := tenant.Current(ctx)
	if err != nil {
		return api.Fail[gen.UpdateInboundRouteRes](ctx, h.errs, err), nil
	}
	route, err := h.svc.Update(ctx, t, uuid.UUID(params.RouteID), UpdateInput{
		ListenerID: uuid.UUID(req.MtaListenerID), DomainName: req.DomainName,
	})
	if err != nil {
		return api.Fail[gen.UpdateInboundRouteRes](ctx, h.errs, err), nil
	}
	return &gen.GetInboundRouteOKHeaders{XTraceID: api.TraceID(ctx), Response: h.toAPI(route)}, nil
}

// DeleteInboundRoute removes the workspace's inbound route.
func (h *Handler) DeleteInboundRoute(ctx context.Context, params gen.DeleteInboundRouteParams) (gen.DeleteInboundRouteRes, error) {
	t, err := tenant.Current(ctx)
	if err != nil {
		return api.Fail[gen.DeleteInboundRouteRes](ctx, h.errs, err), nil
	}
	if err := h.svc.Delete(ctx, t, uuid.UUID(params.RouteID)); err != nil {
		return api.Fail[gen.DeleteInboundRouteRes](ctx, h.errs, err), nil
	}
	return &gen.DeleteInboundRouteNoContent{XTraceID: api.TraceID(ctx)}, nil
}

// listFilter is the list's query parameters as a Filter. The domain filter is normalized as the
// route's own domain_name is, so a filter matches only the stored form.
func listFilter(params gen.ListInboundRoutesParams) (Filter, error) {
	var f Filter
	if q, ok := params.Q.Get(); ok {
		f.Search = &q
	}
	if id, ok := params.MtaListenerID.Get(); ok {
		listenerID := uuid.UUID(id)
		f.MTAListenerID = &listenerID
	}
	if name, ok := params.DomainName.Get(); ok {
		normalized, err := normalizeDomainName(name)
		if err != nil {
			return Filter{}, ErrInvalidDomainFilter
		}
		f.DomainName = &normalized
	}
	f.IsVerified = optBool(params.IsVerified)
	return f, nil
}

func optBool(o gen.OptBool) *bool {
	if v, ok := o.Get(); ok {
		return &v
	}
	return nil
}

// toAPI is the route as the API shows it, with the records the workspace needs in its DNS.
func (h *Handler) toAPI(route db.InboundRoute) gen.InboundRoute {
	out := gen.InboundRoute{
		ID: stduuid.UUID(route.ID), TenantID: stduuid.UUID(route.TenantID), MtaListenerID: stduuid.UUID(route.MtaListenerID),
		DomainName: route.DomainName, IsVerified: route.IsVerified != nil && *route.IsVerified,
		VerificationStatus: gen.InboundRouteVerificationStatus(route.InboundVerificationStatus),
		TxtVerified:        route.InboundTxtVerified, MxVerified: route.InboundMxVerified,
		VerificationToken: route.InboundVerificationToken,
	}
	if route.InboundDnsLastCheckedAt.Valid {
		out.DNSLastCheckedAt = gen.NewNilDateTime(route.InboundDnsLastCheckedAt.Time.UTC())
	} else {
		out.DNSLastCheckedAt.SetToNull()
	}
	for _, record := range h.svc.Records(route) {
		out.RequiredCustomerRecords = append(out.RequiredCustomerRecords, gen.DNSInstructionRecord{
			Name: record.Name, Type: gen.DNSInstructionRecordType(record.Type), Value: record.Value,
			Verified: gen.NewOptBool(record.Verified),
		})
	}
	return out
}
