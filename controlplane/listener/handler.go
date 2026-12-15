// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package listener

import (
	"context"

	"corbie.sh/controlplane/api"
	"corbie.sh/controlplane/api/gen"
	"corbie.sh/controlplane/tenant"
	db "corbie.sh/store/postgres/gen"
)

// Handler answers the listener operations. The composed server embeds it.
type Handler struct {
	svc  *Service
	errs *api.Errors
}

// NewHandler returns the Handler, answering failures with errs.
func NewHandler(svc *Service, errs *api.Errors) *Handler { return &Handler{svc: svc, errs: errs} }

// CreateListener adds a listener to the workspace.
func (h *Handler) CreateListener(ctx context.Context, req *gen.CreateListenerRequest, params gen.CreateListenerParams) (gen.CreateListenerRes, error) {
	t, err := tenant.Current(ctx)
	if err != nil {
		return api.Fail[gen.CreateListenerRes](ctx, h.errs, err), nil
	}
	rspamd, set := req.RspamdScanningEnabled.Get()
	var scanning *bool
	if set {
		scanning = &rspamd
	}
	row, err := h.svc.Create(ctx, t, CreateInput{
		DisplayName: req.DisplayName, ListenerType: string(req.ListenerType),
		StreamType: string(req.StreamType), RspamdScanning: scanning,
	})
	if err != nil {
		return api.Fail[gen.CreateListenerRes](ctx, h.errs, err), nil
	}
	return &gen.ListenerHeaders{
		Location: gen.NewOptString("/v1/tenants/" + string(params.Slug) + "/listeners/" + row.ID.String()),
		XTraceID: api.TraceID(ctx),
		Response: h.toAPI(row),
	}, nil
}

// ListListeners returns one page of the workspace's listeners.
func (h *Handler) ListListeners(ctx context.Context, params gen.ListListenersParams) (gen.ListListenersRes, error) {
	t, err := tenant.Current(ctx)
	if err != nil {
		return api.Fail[gen.ListListenersRes](ctx, h.errs, err), nil
	}
	filter := listFilter(params)
	page, err := ParsePage(t, filter, params.PageSize.Or(api.DefaultPageSize), params.PageToken.Or(""))
	if err != nil {
		return api.Fail[gen.ListListenersRes](ctx, h.errs, err), nil
	}
	rows, err := h.svc.List(ctx, t, filter, page)
	if err != nil {
		return api.Fail[gen.ListListenersRes](ctx, h.errs, err), nil
	}
	rows, tokens, err := api.Paginate(rows, page, func(row db.Listener) []string {
		return []string{row.DisplayName, row.ID.String()}
	})
	if err != nil {
		return api.Fail[gen.ListListenersRes](ctx, h.errs, err), nil
	}
	out := make([]gen.Listener, len(rows))
	for i, row := range rows {
		out[i] = h.toAPI(row)
	}
	res := &gen.ListListenersOKHeaders{XTraceID: api.TraceID(ctx), Response: out}
	if tokens.Next != "" {
		res.XNextPageToken = gen.NewOptString(tokens.Next)
	}
	return res, nil
}

// GetListener returns the workspace's listener.
func (h *Handler) GetListener(ctx context.Context, params gen.GetListenerParams) (gen.GetListenerRes, error) {
	t, err := tenant.Current(ctx)
	if err != nil {
		return api.Fail[gen.GetListenerRes](ctx, h.errs, err), nil
	}
	row, err := h.svc.Get(ctx, t, params.ListenerID)
	if err != nil {
		return api.Fail[gen.GetListenerRes](ctx, h.errs, err), nil
	}
	return &gen.GetListenerOKHeaders{XTraceID: api.TraceID(ctx), Response: h.toAPI(row)}, nil
}

// UpdateListener replaces the listener's display name.
func (h *Handler) UpdateListener(ctx context.Context, req *gen.UpdateListenerRequest, params gen.UpdateListenerParams) (gen.UpdateListenerRes, error) {
	t, err := tenant.Current(ctx)
	if err != nil {
		return api.Fail[gen.UpdateListenerRes](ctx, h.errs, err), nil
	}
	row, err := h.svc.UpdateDisplayName(ctx, t, params.ListenerID, req.DisplayName)
	if err != nil {
		return api.Fail[gen.UpdateListenerRes](ctx, h.errs, err), nil
	}
	return &gen.GetListenerOKHeaders{XTraceID: api.TraceID(ctx), Response: h.toAPI(row)}, nil
}

// DeleteListener removes the workspace's listener.
func (h *Handler) DeleteListener(ctx context.Context, params gen.DeleteListenerParams) (gen.DeleteListenerRes, error) {
	t, err := tenant.Current(ctx)
	if err != nil {
		return api.Fail[gen.DeleteListenerRes](ctx, h.errs, err), nil
	}
	if err := h.svc.Delete(ctx, t, params.ListenerID); err != nil {
		return api.Fail[gen.DeleteListenerRes](ctx, h.errs, err), nil
	}
	return &gen.DeleteListenerNoContent{XTraceID: api.TraceID(ctx)}, nil
}

// UpdateListenerRspamdScanning switches inbound Rspamd scanning on an MTA listener.
func (h *Handler) UpdateListenerRspamdScanning(ctx context.Context, req *gen.UpdateListenerRspamdScanningRequest, params gen.UpdateListenerRspamdScanningParams) (gen.UpdateListenerRspamdScanningRes, error) {
	t, err := tenant.Current(ctx)
	if err != nil {
		return api.Fail[gen.UpdateListenerRspamdScanningRes](ctx, h.errs, err), nil
	}
	row, err := h.svc.UpdateRspamdScanning(ctx, t, params.ListenerID, req.Enabled)
	if err != nil {
		return api.Fail[gen.UpdateListenerRspamdScanningRes](ctx, h.errs, err), nil
	}
	return &gen.GetListenerOKHeaders{XTraceID: api.TraceID(ctx), Response: h.toAPI(row)}, nil
}

// GetListenerNotifications returns the listener's notification setting.
func (h *Handler) GetListenerNotifications(ctx context.Context, params gen.GetListenerNotificationsParams) (gen.GetListenerNotificationsRes, error) {
	t, err := tenant.Current(ctx)
	if err != nil {
		return api.Fail[gen.GetListenerNotificationsRes](ctx, h.errs, err), nil
	}
	setting, err := h.svc.Notifications(ctx, t, params.ListenerID)
	if err != nil {
		return api.Fail[gen.GetListenerNotificationsRes](ctx, h.errs, err), nil
	}
	return &gen.ListenerNotificationSettingHeaders{XTraceID: api.TraceID(ctx), Response: toAPISetting(setting)}, nil
}

// UpdateListenerNotifications enables or disables client notifications for a listener, and sets or
// removes the webhook they are also delivered to.
func (h *Handler) UpdateListenerNotifications(ctx context.Context, req *gen.UpdateListenerNotificationsRequest, params gen.UpdateListenerNotificationsParams) (gen.UpdateListenerNotificationsRes, error) {
	t, err := tenant.Current(ctx)
	if err != nil {
		return api.Fail[gen.UpdateListenerNotificationsRes](ctx, h.errs, err), nil
	}
	update := NotificationUpdate{Enabled: req.Enabled, SetWebhook: req.WebhookEndpointID.Set}
	if id, ok := req.WebhookEndpointID.Get(); ok {
		update.WebhookEndpointID = &id
	}
	setting, err := h.svc.SetNotifications(ctx, t, params.ListenerID, update)
	if err != nil {
		return api.Fail[gen.UpdateListenerNotificationsRes](ctx, h.errs, err), nil
	}
	return &gen.ListenerNotificationSettingHeaders{XTraceID: api.TraceID(ctx), Response: toAPISetting(setting)}, nil
}

// listFilter is the list's query parameters as a Filter.
func listFilter(params gen.ListListenersParams) Filter {
	var f Filter
	if q, ok := params.Q.Get(); ok {
		f.Search = &q
	}
	if value, ok := params.ListenerType.Get(); ok {
		text := string(value)
		f.ListenerType = &text
	}
	if value, ok := params.StreamType.Get(); ok {
		text := string(value)
		f.StreamType = &text
	}
	if value, ok := params.RspamdScanningEnabled.Get(); ok {
		f.RspamdScanning = &value
	}
	return f
}

// toAPI is the listener as the API shows it.
func (h *Handler) toAPI(row db.Listener) gen.Listener {
	out := gen.Listener{
		ID: row.ID, TenantID: row.TenantID, DisplayName: row.DisplayName,
		ListenerType: gen.ListenerType(row.ListenerType), StreamType: gen.ListenerStreamType(row.StreamType),
		RspamdScanningEnabled: row.RspamdScanningEnabled, ScriptBodyAccess: row.ScriptBodyAccess,
	}
	if row.ActiveScriptRevisionID != nil {
		out.ActiveScriptRevisionID = gen.NewOptUUID(*row.ActiveScriptRevisionID)
	}
	return out
}

func toAPISetting(setting Setting) gen.ListenerNotificationSetting {
	out := gen.ListenerNotificationSetting{
		Enabled: setting.Enabled, Subject: setting.Subject, Consumer: setting.Consumer,
	}
	if setting.WebhookEndpointID != nil {
		out.WebhookEndpointID = gen.NewOptUUID(*setting.WebhookEndpointID)
	}
	return out
}
