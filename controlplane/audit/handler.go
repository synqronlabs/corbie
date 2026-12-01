package audit

import (
	"context"
	"encoding/json"
	"uuid"

	googleuuid "github.com/google/uuid"

	"corbie.sh/controlplane/api"
	"corbie.sh/controlplane/api/gen"
	"corbie.sh/controlplane/tenant"
	"corbie.sh/identity"
	db "corbie.sh/store/postgres/gen"
)

// Handler answers the audit operations. The composed server embeds it.
type Handler struct {
	svc  *Service
	errs *api.Errors
}

// NewHandler returns the Handler, answering failures with errs.
func NewHandler(svc *Service, errs *api.Errors) *Handler { return &Handler{svc: svc, errs: errs} }

// ListAuditLog returns one page of the workspace's audit log, newest first.
func (h *Handler) ListAuditLog(ctx context.Context, params gen.ListAuditLogParams) (gen.ListAuditLogRes, error) {
	t, err := tenant.Current(ctx)
	if err != nil {
		return api.Fail[gen.ListAuditLogRes](ctx, h.errs, err), nil
	}
	filter := listFilter(params)
	page, err := parseAuditPage(t, filter, params.PageSize.Or(api.DefaultPageSize), params.PageToken.Or(""))
	if err != nil {
		return api.Fail[gen.ListAuditLogRes](ctx, h.errs, err), nil
	}
	rows, err := h.svc.ListAudit(ctx, t, filter, page)
	if err != nil {
		return api.Fail[gen.ListAuditLogRes](ctx, h.errs, err), nil
	}
	rows, tokens, err := api.Paginate(rows, page, auditRowCursor)
	if err != nil {
		return api.Fail[gen.ListAuditLogRes](ctx, h.errs, err), nil
	}
	out := make([]gen.AuditLog, len(rows))
	for i, row := range rows {
		out[i] = auditToAPI(row)
	}
	res := &gen.ListAuditLogOKHeaders{XTraceID: api.TraceID(ctx), Response: out}
	if tokens.Previous != "" {
		res.XPreviousPageToken = gen.NewOptString(tokens.Previous)
	}
	if tokens.Next != "" {
		res.XNextPageToken = gen.NewOptString(tokens.Next)
	}
	if tokens.Last != "" {
		res.XLastPageToken = gen.NewOptString(tokens.Last)
	}
	return res, nil
}

// ListInboundRoutingOutcomes returns one page of the workspace's inbound recipient routing
// outcomes, newest first.
func (h *Handler) ListInboundRoutingOutcomes(ctx context.Context, params gen.ListInboundRoutingOutcomesParams) (gen.ListInboundRoutingOutcomesRes, error) {
	t, err := tenant.Current(ctx)
	if err != nil {
		return api.Fail[gen.ListInboundRoutingOutcomesRes](ctx, h.errs, err), nil
	}
	listenerID := listenerFilter(params)
	page, err := parseInboundPage(t, listenerID, params.PageSize.Or(api.DefaultPageSize), params.PageToken.Or(""))
	if err != nil {
		return api.Fail[gen.ListInboundRoutingOutcomesRes](ctx, h.errs, err), nil
	}
	rows, err := h.svc.ListInboundOutcomes(ctx, t, listenerID, page)
	if err != nil {
		return api.Fail[gen.ListInboundRoutingOutcomesRes](ctx, h.errs, err), nil
	}
	rows, tokens, err := api.Paginate(rows, page, outcomeRowCursor)
	if err != nil {
		return api.Fail[gen.ListInboundRoutingOutcomesRes](ctx, h.errs, err), nil
	}
	out := make([]gen.InboundRoutingOutcome, len(rows))
	for i, row := range rows {
		out[i] = outcomeToAPI(row)
	}
	res := &gen.ListInboundRoutingOutcomesOKHeaders{XTraceID: api.TraceID(ctx), Response: out}
	if tokens.Next != "" {
		res.XNextPageToken = gen.NewOptString(tokens.Next)
	}
	return res, nil
}

// ListTenantDedicatedIPPools returns one page of the active dedicated IP pools leased to the
// workspace.
func (h *Handler) ListTenantDedicatedIPPools(ctx context.Context, params gen.ListTenantDedicatedIPPoolsParams) (gen.ListTenantDedicatedIPPoolsRes, error) {
	t, err := tenant.Current(ctx)
	if err != nil {
		return api.Fail[gen.ListTenantDedicatedIPPoolsRes](ctx, h.errs, err), nil
	}
	page, err := parsePoolPage(t, params.PageSize.Or(api.DefaultPageSize), params.PageToken.Or(""))
	if err != nil {
		return api.Fail[gen.ListTenantDedicatedIPPoolsRes](ctx, h.errs, err), nil
	}
	rows, err := h.svc.ListDedicatedIPPools(ctx, t, page)
	if err != nil {
		return api.Fail[gen.ListTenantDedicatedIPPoolsRes](ctx, h.errs, err), nil
	}
	rows, tokens, err := api.Paginate(rows, page, poolRowCursor)
	if err != nil {
		return api.Fail[gen.ListTenantDedicatedIPPoolsRes](ctx, h.errs, err), nil
	}
	out := make([]gen.TenantDedicatedIPPool, len(rows))
	for i, row := range rows {
		out[i] = poolToAPI(row)
	}
	res := &gen.ListTenantDedicatedIPPoolsOKHeaders{XTraceID: api.TraceID(ctx), Response: out}
	if tokens.Next != "" {
		res.XNextPageToken = gen.NewOptString(tokens.Next)
	}
	return res, nil
}

// SearchTenantResources searches the workspace's resources the caller may read.
func (h *Handler) SearchTenantResources(ctx context.Context, params gen.SearchTenantResourcesParams) (gen.SearchTenantResourcesRes, error) {
	t, err := tenant.Current(ctx)
	if err != nil {
		return api.Fail[gen.SearchTenantResourcesRes](ctx, h.errs, err), nil
	}
	principal, ok := identity.FromContext(ctx)
	if !ok {
		return api.Fail[gen.SearchTenantResourcesRes](ctx, h.errs, identity.ErrForbidden), nil
	}
	query, err := searchQuery(params.Q)
	if err != nil {
		return api.Fail[gen.SearchTenantResourcesRes](ctx, h.errs, err), nil
	}
	types, err := searchTypes(principal, typeNames(params.Types))
	if err != nil {
		return api.Fail[gen.SearchTenantResourcesRes](ctx, h.errs, err), nil
	}
	page, err := parseSearchPage(t, query, types, params.PageSize.Or(api.DefaultPageSize), params.PageToken.Or(""))
	if err != nil {
		return api.Fail[gen.SearchTenantResourcesRes](ctx, h.errs, err), nil
	}
	rows, err := h.svc.Search(ctx, t, query, types, page)
	if err != nil {
		return api.Fail[gen.SearchTenantResourcesRes](ctx, h.errs, err), nil
	}
	rows, tokens, err := api.Paginate(rows, page, searchRowCursor)
	if err != nil {
		return api.Fail[gen.SearchTenantResourcesRes](ctx, h.errs, err), nil
	}
	out := make([]gen.TenantResourceSearchResult, len(rows))
	for i, row := range rows {
		out[i] = searchToAPI(row)
	}
	res := &gen.SearchTenantResourcesOKHeaders{XTraceID: api.TraceID(ctx), Response: out}
	if tokens.Next != "" {
		res.XNextPageToken = gen.NewOptString(tokens.Next)
	}
	return res, nil
}

// listFilter is the audit list's query parameters as a Filter.
func listFilter(params gen.ListAuditLogParams) Filter {
	var f Filter
	if value, ok := params.Q.Get(); ok {
		f.Search = &value
	}
	if value, ok := params.ActorKind.Get(); ok {
		actorKind := string(value)
		f.ActorKind = &actorKind
	}
	if value, ok := params.ActorID.Get(); ok {
		f.ActorID = &value
	}
	if value, ok := params.Action.Get(); ok {
		f.Action = &value
	}
	if value, ok := params.ResourceType.Get(); ok {
		f.ResourceType = &value
	}
	if value, ok := params.Status.Get(); ok {
		status := string(value)
		f.Status = &status
	}
	if value, ok := params.CreatedFrom.Get(); ok {
		f.CreatedFrom = &value
	}
	if value, ok := params.CreatedTo.Get(); ok {
		f.CreatedTo = &value
	}
	return f
}

// listenerFilter is the outcome list's listener filter; a missing or zero listener is no filter.
func listenerFilter(params gen.ListInboundRoutingOutcomesParams) *googleuuid.UUID {
	value, ok := params.ListenerID.Get()
	if !ok || value == uuid.Nil() {
		return nil
	}
	listenerID := googleuuid.UUID(value)
	return &listenerID
}

// typeNames is the search request's types as the strings the allow-list matches.
func typeNames(types []gen.TenantSearchResourceType) []string {
	out := make([]string, len(types))
	for i, value := range types {
		out[i] = string(value)
	}
	return out
}

// auditToAPI is an audit entry as the API shows it. Details that are not a JSON object become an
// empty object, preserving mxRaven's fallback for a malformed legacy row.
func auditToAPI(row db.AuditLog) gen.AuditLog {
	out := gen.AuditLog{
		ID: uuid.UUID(row.ID), ActorID: row.ActorID,
		ActorKind: gen.AuditLogActorKind(row.ActorKind), Action: row.Action,
		ResourceType: row.ResourceType, Status: gen.AuditLogStatus(row.Status),
		Details: auditDetails(row.Details), CreatedAt: row.CreatedAt.Time.UTC(),
	}
	if row.TenantID.Valid {
		out.TenantID = gen.NewOptNilUUID(uuid.UUID(row.TenantID.Bytes))
	}
	if row.ResourceID != nil {
		out.ResourceID = gen.NewOptNilString(*row.ResourceID)
	}
	return out
}

// auditDetails decodes an audit entry's stored details.
func auditDetails(raw []byte) gen.AuditLogDetails {
	var details gen.AuditLogDetails
	if len(raw) > 0 {
		_ = json.Unmarshal(raw, &details)
	}
	if details == nil {
		return gen.AuditLogDetails{}
	}
	return details
}

// outcomeToAPI is an inbound routing outcome as the API shows it. The storage constraint accepts
// only REJECT, so the response states it rather than trusting a row.
func outcomeToAPI(row db.MtaRecipientOutcome) gen.InboundRoutingOutcome {
	out := gen.InboundRoutingOutcome{
		ID: uuid.UUID(row.ID), ListenerID: uuid.UUID(row.ListenerID),
		MessageRef: row.MessageRef, RecipientOrdinal: row.RecipientOrdinal,
		RecipientDomain: row.RecipientDomain, UsedListenerDefault: row.UsedListenerDefault,
		TerminalAction: gen.InboundRoutingOutcomeTerminalActionREJECT,
		Disposition:    gen.InboundRoutingOutcomeDisposition(row.Disposition),
		SMTPStatusCode: row.SmtpStatusCode, EnhancedStatusCode: row.EnhancedStatusCode,
		AuditReason: row.AuditReason, CreatedAt: row.CreatedAt.UTC(),
	}
	if row.ScriptRevisionID.Valid {
		out.ScriptRevisionID = gen.NewOptUUID(uuid.UUID(row.ScriptRevisionID.Bytes))
	}
	return out
}

// poolToAPI is a leased dedicated IP pool as the API shows it.
func poolToAPI(row db.ListDedicatedIPPoolsByTenantRow) gen.TenantDedicatedIPPool {
	return gen.TenantDedicatedIPPool{
		ID: uuid.UUID(row.ID), Name: row.Name,
		StreamType: gen.TenantDedicatedIPPoolStreamType(row.StreamType), Ref: row.Ref,
	}
}

// searchToAPI is a search result as the API shows it.
func searchToAPI(row db.SearchTenantResourcesRow) gen.TenantResourceSearchResult {
	out := gen.TenantResourceSearchResult{
		ResourceType: gen.TenantSearchResourceType(row.ResourceType),
		ResourceID:   row.ResourceID, Label: row.Label, Reference: row.Reference,
		Description: row.Description,
	}
	if row.ParentResourceID != nil {
		out.ParentResourceID = gen.NewOptString(*row.ParentResourceID)
	}
	return out
}
