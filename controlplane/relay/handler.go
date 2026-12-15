// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package relay

import (
	"context"

	"corbie.sh/controlplane/api"
	"corbie.sh/controlplane/api/gen"
	"corbie.sh/controlplane/tenant"
	db "corbie.sh/store/postgres/gen"
)

// Handler answers the SMTP relay operations. The composed server embeds it.
type Handler struct {
	svc  *Service
	errs *api.Errors
}

// NewHandler returns the Handler, answering failures with errs.
func NewHandler(svc *Service, errs *api.Errors) *Handler { return &Handler{svc: svc, errs: errs} }

// CreateSMTPRelay adds a relay to the workspace with the credentials it was given.
func (h *Handler) CreateSMTPRelay(ctx context.Context, req *gen.CreateSMTPRelayRequest, params gen.CreateSMTPRelayParams) (gen.CreateSMTPRelayRes, error) {
	t, err := tenant.Current(ctx)
	if err != nil {
		return api.Fail[gen.CreateSMTPRelayRes](ctx, h.errs, err), nil
	}
	relay, err := h.svc.Create(ctx, t, CreateInput{
		RelayRef: req.RelayRef, DisplayName: req.DisplayName, Host: req.Host, Port: req.Port,
		Username: req.Username, Password: req.Password,
	})
	if err != nil {
		return api.Fail[gen.CreateSMTPRelayRes](ctx, h.errs, err), nil
	}
	out, err := h.view(ctx, relay)
	if err != nil {
		return api.Fail[gen.CreateSMTPRelayRes](ctx, h.errs, err), nil
	}
	return &gen.SMTPRelayHeaders{
		Location: gen.NewOptString("/v1/tenants/" + string(params.Slug) + "/smtp-relays/" + relay.ID.String()),
		XTraceID: api.TraceID(ctx),
		Response: out,
	}, nil
}

// ListSMTPRelays returns one page of the workspace's relays in display-name order.
func (h *Handler) ListSMTPRelays(ctx context.Context, params gen.ListSMTPRelaysParams) (gen.ListSMTPRelaysRes, error) {
	t, err := tenant.Current(ctx)
	if err != nil {
		return api.Fail[gen.ListSMTPRelaysRes](ctx, h.errs, err), nil
	}
	page, err := ParsePage(t, params.PageSize.Or(api.DefaultPageSize), params.PageToken.Or(""))
	if err != nil {
		return api.Fail[gen.ListSMTPRelaysRes](ctx, h.errs, err), nil
	}
	rows, err := h.svc.List(ctx, t, page)
	if err != nil {
		return api.Fail[gen.ListSMTPRelaysRes](ctx, h.errs, err), nil
	}
	rows, tokens, err := api.Paginate(rows, page, func(row db.SmtpRelay) []string {
		return []string{row.DisplayName, row.ID.String()}
	})
	if err != nil {
		return api.Fail[gen.ListSMTPRelaysRes](ctx, h.errs, err), nil
	}
	out := make([]gen.SMTPRelay, len(rows))
	for i, row := range rows {
		if out[i], err = h.view(ctx, row); err != nil {
			return api.Fail[gen.ListSMTPRelaysRes](ctx, h.errs, err), nil
		}
	}
	res := &gen.ListSMTPRelaysOKHeaders{XTraceID: api.TraceID(ctx), Response: out}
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

// GetSMTPRelay returns the workspace's relay.
func (h *Handler) GetSMTPRelay(ctx context.Context, params gen.GetSMTPRelayParams) (gen.GetSMTPRelayRes, error) {
	t, err := tenant.Current(ctx)
	if err != nil {
		return api.Fail[gen.GetSMTPRelayRes](ctx, h.errs, err), nil
	}
	relay, err := h.svc.Get(ctx, t, params.RelayID)
	if err != nil {
		return api.Fail[gen.GetSMTPRelayRes](ctx, h.errs, err), nil
	}
	out, err := h.view(ctx, relay)
	if err != nil {
		return api.Fail[gen.GetSMTPRelayRes](ctx, h.errs, err), nil
	}
	return &gen.GetSMTPRelayByRefOKHeaders{XTraceID: api.TraceID(ctx), Response: out}, nil
}

// GetSMTPRelayByRef returns the workspace's relay by the reference a routing script names.
func (h *Handler) GetSMTPRelayByRef(ctx context.Context, params gen.GetSMTPRelayByRefParams) (gen.GetSMTPRelayByRefRes, error) {
	t, err := tenant.Current(ctx)
	if err != nil {
		return api.Fail[gen.GetSMTPRelayByRefRes](ctx, h.errs, err), nil
	}
	relay, err := h.svc.GetByRef(ctx, t, params.RelayRef)
	if err != nil {
		return api.Fail[gen.GetSMTPRelayByRefRes](ctx, h.errs, err), nil
	}
	out, err := h.view(ctx, relay)
	if err != nil {
		return api.Fail[gen.GetSMTPRelayByRefRes](ctx, h.errs, err), nil
	}
	return &gen.GetSMTPRelayByRefOKHeaders{XTraceID: api.TraceID(ctx), Response: out}, nil
}

// UpdateSMTPRelay replaces the relay's configuration and credentials.
func (h *Handler) UpdateSMTPRelay(ctx context.Context, req *gen.UpdateSMTPRelayRequest, params gen.UpdateSMTPRelayParams) (gen.UpdateSMTPRelayRes, error) {
	t, err := tenant.Current(ctx)
	if err != nil {
		return api.Fail[gen.UpdateSMTPRelayRes](ctx, h.errs, err), nil
	}
	relay, err := h.svc.Update(ctx, t, params.RelayID, UpdateInput{
		DisplayName: req.DisplayName, Host: req.Host, Port: req.Port,
		Username: req.Username, Password: req.Password,
	})
	if err != nil {
		return api.Fail[gen.UpdateSMTPRelayRes](ctx, h.errs, err), nil
	}
	out, err := h.view(ctx, relay)
	if err != nil {
		return api.Fail[gen.UpdateSMTPRelayRes](ctx, h.errs, err), nil
	}
	return &gen.GetSMTPRelayByRefOKHeaders{XTraceID: api.TraceID(ctx), Response: out}, nil
}

// SetSMTPRelayActive turns the relay on or off.
func (h *Handler) SetSMTPRelayActive(ctx context.Context, req *gen.SetIntegrationActiveRequest, params gen.SetSMTPRelayActiveParams) (gen.SetSMTPRelayActiveRes, error) {
	t, err := tenant.Current(ctx)
	if err != nil {
		return api.Fail[gen.SetSMTPRelayActiveRes](ctx, h.errs, err), nil
	}
	relay, err := h.svc.SetActive(ctx, t, params.RelayID, req.IsActive)
	if err != nil {
		return api.Fail[gen.SetSMTPRelayActiveRes](ctx, h.errs, err), nil
	}
	out, err := h.view(ctx, relay)
	if err != nil {
		return api.Fail[gen.SetSMTPRelayActiveRes](ctx, h.errs, err), nil
	}
	return &gen.GetSMTPRelayByRefOKHeaders{XTraceID: api.TraceID(ctx), Response: out}, nil
}

// DeleteSMTPRelay removes the workspace's relay.
func (h *Handler) DeleteSMTPRelay(ctx context.Context, params gen.DeleteSMTPRelayParams) (gen.DeleteSMTPRelayRes, error) {
	t, err := tenant.Current(ctx)
	if err != nil {
		return api.Fail[gen.DeleteSMTPRelayRes](ctx, h.errs, err), nil
	}
	if err := h.svc.Delete(ctx, t, params.RelayID); err != nil {
		return api.Fail[gen.DeleteSMTPRelayRes](ctx, h.errs, err), nil
	}
	return &gen.DeleteSMTPRelayNoContent{XTraceID: api.TraceID(ctx)}, nil
}

// view is the relay as the API shows it, with its configuration.
func (h *Handler) view(ctx context.Context, row db.SmtpRelay) (gen.SMTPRelay, error) {
	config, err := h.svc.Config(ctx, row)
	if err != nil {
		return gen.SMTPRelay{}, err
	}
	return toAPI(row, config), nil
}

// toAPI is the relay as the API shows it: its configuration as the client wrote it, and of the
// password only whether it is set and its length. The password itself is read only by the edge
// agents, one delivery at a time.
func toAPI(row db.SmtpRelay, config Config) gen.SMTPRelay {
	return gen.SMTPRelay{
		ID: row.ID, TenantID: row.TenantID, RelayRef: row.RelayRef,
		DisplayName: row.DisplayName, IsActive: row.IsActive != nil && *row.IsActive,
		CredentialsPresent: row.SecretPresent,
		Host:               config.Host, Port: config.Port, Username: config.Username,
		Password: gen.MaskedCredential{Present: row.SecretPresent, Length: config.PasswordLength},
	}
}
