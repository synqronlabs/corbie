// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package recipientset

import (
	"context"
	"net/url"

	"corbie.sh/controlplane/api"
	"corbie.sh/controlplane/api/gen"
	"corbie.sh/controlplane/tenant"
	db "corbie.sh/store/postgres/gen"
)

// Handler answers the recipient-set operations. The composed server embeds it.
type Handler struct {
	svc  *Service
	errs *api.Errors
}

// NewHandler returns the Handler, answering failures with errs.
func NewHandler(svc *Service, errs *api.Errors) *Handler {
	return &Handler{svc: svc, errs: errs}
}

// CreateRecipientSet adds a recipient set to the workspace.
func (h *Handler) CreateRecipientSet(ctx context.Context, req *gen.CreateRecipientSetRequest, params gen.CreateRecipientSetParams) (gen.CreateRecipientSetRes, error) {
	t, err := tenant.Current(ctx)
	if err != nil {
		return api.Fail[gen.CreateRecipientSetRes](ctx, h.errs, err), nil
	}
	set, err := h.svc.Create(ctx, t, CreateInput{
		SetRef:      req.SetRef,
		DisplayName: optStringPtr(req.DisplayName),
		Description: optStringPtr(req.Description),
	})
	if err != nil {
		return api.Fail[gen.CreateRecipientSetRes](ctx, h.errs, err), nil
	}
	return &gen.RecipientSetHeaders{
		Location: gen.NewOptString(setLocation(params.Slug, set.SetRef)),
		XTraceID: api.TraceID(ctx),
		Response: toAPI(set),
	}, nil
}

// ListRecipientSets returns one page of the workspace's sets in set-reference order.
func (h *Handler) ListRecipientSets(ctx context.Context, params gen.ListRecipientSetsParams) (gen.ListRecipientSetsRes, error) {
	t, err := tenant.Current(ctx)
	if err != nil {
		return api.Fail[gen.ListRecipientSetsRes](ctx, h.errs, err), nil
	}
	filter := listFilter(params)
	page, err := ParsePage(t, filter, params.PageSize.Or(api.DefaultPageSize), params.PageToken.Or(""))
	if err != nil {
		return api.Fail[gen.ListRecipientSetsRes](ctx, h.errs, err), nil
	}
	rows, err := h.svc.List(ctx, t, filter, page)
	if err != nil {
		return api.Fail[gen.ListRecipientSetsRes](ctx, h.errs, err), nil
	}
	rows, tokens, err := api.Paginate(rows, page, func(row db.RecipientSet) []string { return []string{row.SetRef} })
	if err != nil {
		return api.Fail[gen.ListRecipientSetsRes](ctx, h.errs, err), nil
	}
	out := make([]gen.RecipientSet, len(rows))
	for i, row := range rows {
		out[i] = toAPI(row)
	}
	res := &gen.ListRecipientSetsOKHeaders{XTraceID: api.TraceID(ctx), Response: out}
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

// GetRecipientSet returns the workspace's recipient set.
func (h *Handler) GetRecipientSet(ctx context.Context, params gen.GetRecipientSetParams) (gen.GetRecipientSetRes, error) {
	t, err := tenant.Current(ctx)
	if err != nil {
		return api.Fail[gen.GetRecipientSetRes](ctx, h.errs, err), nil
	}
	set, err := h.svc.Get(ctx, t, params.SetRef)
	if err != nil {
		return api.Fail[gen.GetRecipientSetRes](ctx, h.errs, err), nil
	}
	return &gen.GetRecipientSetOKHeaders{XTraceID: api.TraceID(ctx), Response: toAPI(set)}, nil
}

// UpdateRecipientSet replaces the set's display name and description; null or absent unsets one.
func (h *Handler) UpdateRecipientSet(ctx context.Context, req *gen.UpdateRecipientSetRequest, params gen.UpdateRecipientSetParams) (gen.UpdateRecipientSetRes, error) {
	t, err := tenant.Current(ctx)
	if err != nil {
		return api.Fail[gen.UpdateRecipientSetRes](ctx, h.errs, err), nil
	}
	set, err := h.svc.Update(ctx, t, params.SetRef, nilStringPtr(req.DisplayName), nilStringPtr(req.Description))
	if err != nil {
		return api.Fail[gen.UpdateRecipientSetRes](ctx, h.errs, err), nil
	}
	return &gen.GetRecipientSetOKHeaders{XTraceID: api.TraceID(ctx), Response: toAPI(set)}, nil
}

// DeleteRecipientSet removes the set and its members.
func (h *Handler) DeleteRecipientSet(ctx context.Context, params gen.DeleteRecipientSetParams) (gen.DeleteRecipientSetRes, error) {
	t, err := tenant.Current(ctx)
	if err != nil {
		return api.Fail[gen.DeleteRecipientSetRes](ctx, h.errs, err), nil
	}
	if err := h.svc.Delete(ctx, t, params.SetRef); err != nil {
		return api.Fail[gen.DeleteRecipientSetRes](ctx, h.errs, err), nil
	}
	return &gen.DeleteRecipientSetNoContent{XTraceID: api.TraceID(ctx)}, nil
}

// ListRecipientSetMembers returns one page of a set's members in address order.
func (h *Handler) ListRecipientSetMembers(ctx context.Context, params gen.ListRecipientSetMembersParams) (gen.ListRecipientSetMembersRes, error) {
	t, err := tenant.Current(ctx)
	if err != nil {
		return api.Fail[gen.ListRecipientSetMembersRes](ctx, h.errs, err), nil
	}
	filter, err := memberFilter(params)
	if err != nil {
		return api.Fail[gen.ListRecipientSetMembersRes](ctx, h.errs, err), nil
	}
	page, err := ParseMemberPage(t, params.SetRef, filter, params.PageSize.Or(api.DefaultPageSize), params.PageToken.Or(""))
	if err != nil {
		return api.Fail[gen.ListRecipientSetMembersRes](ctx, h.errs, err), nil
	}
	rows, err := h.svc.ListMembers(ctx, t, params.SetRef, filter, page)
	if err != nil {
		return api.Fail[gen.ListRecipientSetMembersRes](ctx, h.errs, err), nil
	}
	rows, tokens, err := api.Paginate(rows, page, func(row db.RecipientSetMember) []string { return []string{row.EmailAddress} })
	if err != nil {
		return api.Fail[gen.ListRecipientSetMembersRes](ctx, h.errs, err), nil
	}
	out := make([]gen.RecipientSetMember, len(rows))
	for i, row := range rows {
		out[i] = toAPIMember(row)
	}
	res := &gen.ListRecipientSetMembersOKHeaders{XTraceID: api.TraceID(ctx), Response: out}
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

// AddRecipientSetMember adds one address to the set.
func (h *Handler) AddRecipientSetMember(ctx context.Context, req *gen.RecipientSetMemberRequest, params gen.AddRecipientSetMemberParams) (gen.AddRecipientSetMemberRes, error) {
	t, err := tenant.Current(ctx)
	if err != nil {
		return api.Fail[gen.AddRecipientSetMemberRes](ctx, h.errs, err), nil
	}
	set, member, err := h.svc.AddMember(ctx, t, params.SetRef, req.EmailAddress)
	if err != nil {
		return api.Fail[gen.AddRecipientSetMemberRes](ctx, h.errs, err), nil
	}
	return &gen.RecipientSetMemberHeaders{
		Location: gen.NewOptString(memberLocation(params.Slug, set.SetRef, member.EmailAddress)),
		XTraceID: api.TraceID(ctx),
		Response: toAPIMember(member),
	}, nil
}

// DeleteRecipientSetMember removes one address from the set.
func (h *Handler) DeleteRecipientSetMember(ctx context.Context, params gen.DeleteRecipientSetMemberParams) (gen.DeleteRecipientSetMemberRes, error) {
	t, err := tenant.Current(ctx)
	if err != nil {
		return api.Fail[gen.DeleteRecipientSetMemberRes](ctx, h.errs, err), nil
	}
	if err := h.svc.DeleteMember(ctx, t, params.SetRef, params.EmailAddress); err != nil {
		return api.Fail[gen.DeleteRecipientSetMemberRes](ctx, h.errs, err), nil
	}
	return &gen.DeleteRecipientSetMemberNoContent{XTraceID: api.TraceID(ctx)}, nil
}

// BatchAddRecipientSetMembers adds every address the set does not hold and reports the rest.
func (h *Handler) BatchAddRecipientSetMembers(ctx context.Context, req *gen.RecipientSetMembersBatchRequest, params gen.BatchAddRecipientSetMembersParams) (gen.BatchAddRecipientSetMembersRes, error) {
	t, err := tenant.Current(ctx)
	if err != nil {
		return api.Fail[gen.BatchAddRecipientSetMembersRes](ctx, h.errs, err), nil
	}
	result, err := h.svc.BatchAddMembers(ctx, t, params.SetRef, req.EmailAddresses)
	if err != nil {
		return api.Fail[gen.BatchAddRecipientSetMembersRes](ctx, h.errs, err), nil
	}
	return &gen.RecipientSetBatchResultHeaders{XTraceID: api.TraceID(ctx), Response: toAPIBatch(result)}, nil
}

// BatchDeleteRecipientSetMembers deletes the addresses the set holds and reports the rest.
func (h *Handler) BatchDeleteRecipientSetMembers(ctx context.Context, req *gen.RecipientSetMembersBatchRequest, params gen.BatchDeleteRecipientSetMembersParams) (gen.BatchDeleteRecipientSetMembersRes, error) {
	t, err := tenant.Current(ctx)
	if err != nil {
		return api.Fail[gen.BatchDeleteRecipientSetMembersRes](ctx, h.errs, err), nil
	}
	result, err := h.svc.BatchDeleteMembers(ctx, t, params.SetRef, req.EmailAddresses)
	if err != nil {
		return api.Fail[gen.BatchDeleteRecipientSetMembersRes](ctx, h.errs, err), nil
	}
	return &gen.RecipientSetBatchResultHeaders{XTraceID: api.TraceID(ctx), Response: toAPIBatch(result)}, nil
}

// listFilter is the list's query parameters as a Filter.
func listFilter(params gen.ListRecipientSetsParams) Filter {
	var f Filter
	if q, ok := params.Q.Get(); ok {
		f.Search = &q
	}
	return f
}

// memberFilter is the member list's query parameters as a MemberFilter. The contract parses the
// timestamps; the order between them is this resource's rule, and the operation declares no
// validation failure, so an inverted range answers mxRaven's 400 invalid_request.
func memberFilter(params gen.ListRecipientSetMembersParams) (MemberFilter, error) {
	var f MemberFilter
	if q, ok := params.Q.Get(); ok {
		f.Search = &q
	}
	if from, ok := params.AddedFrom.Get(); ok {
		f.AddedFrom = &from
	}
	if to, ok := params.AddedTo.Get(); ok {
		f.AddedTo = &to
	}
	if f.AddedFrom != nil && f.AddedTo != nil && !f.AddedFrom.Before(*f.AddedTo) {
		return MemberFilter{}, ErrInvalidAddedRange
	}
	return f, nil
}

// setLocation is a set's API path, for the Location header.
func setLocation(slug gen.TenantSlug, ref string) string {
	return "/v1/tenants/" + string(slug) + "/recipient-sets/" + url.PathEscape(ref)
}

// memberLocation is a member's API path, for the Location header.
func memberLocation(slug gen.TenantSlug, ref, address string) string {
	return setLocation(slug, ref) + "/members/" + url.PathEscape(address)
}

func optStringPtr(value gen.OptString) *string {
	if item, ok := value.Get(); ok {
		return &item
	}
	return nil
}

func nilStringPtr(value gen.NilString) *string {
	if item, ok := value.Get(); ok {
		return &item
	}
	return nil
}

// toAPI is the set as the API shows it.
func toAPI(set db.RecipientSet) gen.RecipientSet {
	out := gen.RecipientSet{
		ID: set.ID, TenantID: set.TenantID, SetRef: set.SetRef,
		CreatedAt: set.CreatedAt.UTC(), UpdatedAt: set.UpdatedAt.UTC(),
	}
	if set.DisplayName != nil {
		out.DisplayName = gen.NewOptString(*set.DisplayName)
	}
	if set.Description != nil {
		out.Description = gen.NewOptString(*set.Description)
	}
	return out
}

// toAPIMember is the member as the API shows it.
func toAPIMember(member db.RecipientSetMember) gen.RecipientSetMember {
	return gen.RecipientSetMember{EmailAddress: member.EmailAddress, AddedAt: member.AddedAt.UTC()}
}

// toAPIBatch is a batch result as the API shows it.
func toAPIBatch(result BatchResult) gen.RecipientSetBatchResult {
	return gen.RecipientSetBatchResult{
		Requested: result.Requested, Normalized: result.Normalized,
		Added: result.Added, Existing: result.Existing,
		Deleted: result.Deleted, Missing: result.Missing,
	}
}
