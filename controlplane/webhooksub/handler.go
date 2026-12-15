// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package webhooksub

import (
	"context"

	"uuid"

	"corbie.sh/controlplane/api"
	"corbie.sh/controlplane/api/gen"
	"corbie.sh/controlplane/tenant"
	db "corbie.sh/store/postgres/gen"
)

// Handler answers the webhook subscription operations. The composed server embeds it.
type Handler struct {
	svc  *Service
	errs *api.Errors
}

// NewHandler returns the Handler, answering failures with errs.
func NewHandler(svc *Service, errs *api.Errors) *Handler { return &Handler{svc: svc, errs: errs} }

// ListWebhookSubscriptions returns one page of a listener's subscriptions.
func (h *Handler) ListWebhookSubscriptions(ctx context.Context, params gen.ListWebhookSubscriptionsParams) (gen.ListWebhookSubscriptionsRes, error) {
	t, err := tenant.Current(ctx)
	if err != nil {
		return api.Fail[gen.ListWebhookSubscriptionsRes](ctx, h.errs, err), nil
	}
	page, err := api.ParsePage(params.PageSize.Or(api.DefaultPageSize), params.PageToken.Or(""), pageKey(t, params.ListenerID), 1, false)
	if err != nil {
		return api.Fail[gen.ListWebhookSubscriptionsRes](ctx, h.errs, err), nil
	}
	rows, err := h.svc.List(ctx, t, params.ListenerID, page)
	if err != nil {
		return api.Fail[gen.ListWebhookSubscriptionsRes](ctx, h.errs, err), nil
	}
	rows, tokens, err := api.Paginate(rows, page, func(row db.WebhookSubscription) []string { return []string{row.ID.String()} })
	if err != nil {
		return api.Fail[gen.ListWebhookSubscriptionsRes](ctx, h.errs, err), nil
	}
	out := make([]gen.WebhookSubscription, len(rows))
	for i, row := range rows {
		out[i] = toAPI(row)
	}
	res := &gen.ListWebhookSubscriptionsOKHeaders{XTraceID: api.TraceID(ctx), Response: out}
	if tokens.Next != "" {
		res.XNextPageToken = gen.NewOptString(tokens.Next)
	}
	return res, nil
}

// CreateWebhookSubscription subscribes an endpoint to a listener's events.
func (h *Handler) CreateWebhookSubscription(ctx context.Context, req *gen.CreateWebhookSubscriptionRequest, params gen.CreateWebhookSubscriptionParams) (gen.CreateWebhookSubscriptionRes, error) {
	t, err := tenant.Current(ctx)
	if err != nil {
		return api.Fail[gen.CreateWebhookSubscriptionRes](ctx, h.errs, err), nil
	}
	row, err := h.svc.Create(ctx, t, params.ListenerID, CreateInput{
		WebhookEndpointID: req.WebhookEndpointID, EventTypes: fromAPI(req.EventTypes),
	})
	if err != nil {
		return api.Fail[gen.CreateWebhookSubscriptionRes](ctx, h.errs, err), nil
	}
	return &gen.WebhookSubscriptionHeaders{
		Location: gen.NewOptString("/v1/tenants/" + string(params.Slug) + "/listeners/" + row.ListenerID.String() + "/webhook-subscriptions/" + row.ID.String()),
		XTraceID: api.TraceID(ctx),
		Response: toAPI(row),
	}, nil
}

// GetWebhookSubscription returns one of a listener's subscriptions.
func (h *Handler) GetWebhookSubscription(ctx context.Context, params gen.GetWebhookSubscriptionParams) (gen.GetWebhookSubscriptionRes, error) {
	t, err := tenant.Current(ctx)
	if err != nil {
		return api.Fail[gen.GetWebhookSubscriptionRes](ctx, h.errs, err), nil
	}
	row, err := h.svc.Get(ctx, t, params.ListenerID, params.SubscriptionID)
	if err != nil {
		return api.Fail[gen.GetWebhookSubscriptionRes](ctx, h.errs, err), nil
	}
	return &gen.GetWebhookSubscriptionOKHeaders{XTraceID: api.TraceID(ctx), Response: toAPI(row)}, nil
}

// ReplaceWebhookSubscription changes which event types a subscription delivers.
func (h *Handler) ReplaceWebhookSubscription(ctx context.Context, req *gen.ReplaceWebhookSubscriptionRequest, params gen.ReplaceWebhookSubscriptionParams) (gen.ReplaceWebhookSubscriptionRes, error) {
	t, err := tenant.Current(ctx)
	if err != nil {
		return api.Fail[gen.ReplaceWebhookSubscriptionRes](ctx, h.errs, err), nil
	}
	row, err := h.svc.Replace(ctx, t, params.ListenerID, params.SubscriptionID, fromAPI(req.EventTypes))
	if err != nil {
		return api.Fail[gen.ReplaceWebhookSubscriptionRes](ctx, h.errs, err), nil
	}
	return &gen.GetWebhookSubscriptionOKHeaders{XTraceID: api.TraceID(ctx), Response: toAPI(row)}, nil
}

// DeleteWebhookSubscription stops delivery to a subscription's endpoint.
func (h *Handler) DeleteWebhookSubscription(ctx context.Context, params gen.DeleteWebhookSubscriptionParams) (gen.DeleteWebhookSubscriptionRes, error) {
	t, err := tenant.Current(ctx)
	if err != nil {
		return api.Fail[gen.DeleteWebhookSubscriptionRes](ctx, h.errs, err), nil
	}
	if err := h.svc.Delete(ctx, t, params.ListenerID, params.SubscriptionID); err != nil {
		return api.Fail[gen.DeleteWebhookSubscriptionRes](ctx, h.errs, err), nil
	}
	return &gen.DeleteWebhookSubscriptionNoContent{XTraceID: api.TraceID(ctx)}, nil
}

// pageKey binds a subscription list's page tokens to the workspace and listener they were issued
// for.
func pageKey(t tenant.Tenant, listenerID uuid.UUID) string {
	return "webhook-subscriptions/" + t.ID.String() + "/" + listenerID.String()
}

func toAPI(row db.WebhookSubscription) gen.WebhookSubscription {
	eventTypes := make(gen.WebhookEventTypes, len(row.EventTypes))
	for i, kind := range row.EventTypes {
		eventTypes[i] = gen.WebhookEventTypesItem(kind)
	}
	return gen.WebhookSubscription{
		ID: row.ID, TenantID: row.TenantID, ListenerID: row.ListenerID,
		WebhookEndpointID: row.WebhookEndpointID, EventTypes: eventTypes, CreatedAt: row.CreatedAt,
	}
}

func fromAPI(eventTypes gen.WebhookEventTypes) []string {
	out := make([]string, len(eventTypes))
	for i, kind := range eventTypes {
		out[i] = string(kind)
	}
	return out
}
