// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package storage

import (
	"context"

	"corbie.sh/controlplane/api"
	"corbie.sh/controlplane/api/gen"
	"corbie.sh/controlplane/tenant"
	db "corbie.sh/store/postgres/gen"
)

// Handler answers the storage-integration operations. The composed server embeds it.
type Handler struct {
	svc  *Service
	errs *api.Errors
}

// NewHandler returns the Handler, answering failures with errs.
func NewHandler(svc *Service, errs *api.Errors) *Handler {
	return &Handler{svc: svc, errs: errs}
}

// CreateStorageIntegration adds a storage integration to the workspace.
func (h *Handler) CreateStorageIntegration(ctx context.Context, req *gen.CreateStorageIntegrationRequest, params gen.CreateStorageIntegrationParams) (gen.CreateStorageIntegrationRes, error) {
	t, err := tenant.Current(ctx)
	if err != nil {
		return api.Fail[gen.CreateStorageIntegrationRes](ctx, h.errs, err), nil
	}
	row, err := h.svc.Create(ctx, t, CreateInput{StorageRef: req.StorageRef, Input: input(req)})
	if err != nil {
		return api.Fail[gen.CreateStorageIntegrationRes](ctx, h.errs, err), nil
	}
	out, err := h.view(ctx, row)
	if err != nil {
		return api.Fail[gen.CreateStorageIntegrationRes](ctx, h.errs, err), nil
	}
	return &gen.StorageIntegrationHeaders{
		Location: gen.NewOptString("/v1/tenants/" + string(params.Slug) + "/storage-integrations/" + row.ID.String()),
		XTraceID: api.TraceID(ctx),
		Response: out,
	}, nil
}

// ListStorageIntegrations returns one page of the workspace's storage integrations.
func (h *Handler) ListStorageIntegrations(ctx context.Context, params gen.ListStorageIntegrationsParams) (gen.ListStorageIntegrationsRes, error) {
	t, err := tenant.Current(ctx)
	if err != nil {
		return api.Fail[gen.ListStorageIntegrationsRes](ctx, h.errs, err), nil
	}
	page, err := ParsePage(t, params.PageSize.Or(api.DefaultPageSize), params.PageToken.Or(""))
	if err != nil {
		return api.Fail[gen.ListStorageIntegrationsRes](ctx, h.errs, err), nil
	}
	rows, err := h.svc.List(ctx, t, page)
	if err != nil {
		return api.Fail[gen.ListStorageIntegrationsRes](ctx, h.errs, err), nil
	}
	rows, tokens, err := api.Paginate(rows, page, func(row db.StorageIntegration) []string {
		return []string{row.DisplayName, row.ID.String()}
	})
	if err != nil {
		return api.Fail[gen.ListStorageIntegrationsRes](ctx, h.errs, err), nil
	}
	out := make([]gen.StorageIntegration, len(rows))
	for i, row := range rows {
		if out[i], err = h.view(ctx, row); err != nil {
			return api.Fail[gen.ListStorageIntegrationsRes](ctx, h.errs, err), nil
		}
	}
	res := &gen.ListStorageIntegrationsOKHeaders{XTraceID: api.TraceID(ctx), Response: out}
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

// GetStorageIntegration returns the workspace's storage integration.
func (h *Handler) GetStorageIntegration(ctx context.Context, params gen.GetStorageIntegrationParams) (gen.GetStorageIntegrationRes, error) {
	t, err := tenant.Current(ctx)
	if err != nil {
		return api.Fail[gen.GetStorageIntegrationRes](ctx, h.errs, err), nil
	}
	row, err := h.svc.Get(ctx, t, params.IntegrationID)
	if err != nil {
		return api.Fail[gen.GetStorageIntegrationRes](ctx, h.errs, err), nil
	}
	out, err := h.view(ctx, row)
	if err != nil {
		return api.Fail[gen.GetStorageIntegrationRes](ctx, h.errs, err), nil
	}
	return &gen.GetStorageIntegrationByRefOKHeaders{XTraceID: api.TraceID(ctx), Response: out}, nil
}

// GetStorageIntegrationByRef returns the workspace's storage integration with this storage_ref.
func (h *Handler) GetStorageIntegrationByRef(ctx context.Context, params gen.GetStorageIntegrationByRefParams) (gen.GetStorageIntegrationByRefRes, error) {
	t, err := tenant.Current(ctx)
	if err != nil {
		return api.Fail[gen.GetStorageIntegrationByRefRes](ctx, h.errs, err), nil
	}
	row, err := h.svc.GetByRef(ctx, t, params.StorageRef)
	if err != nil {
		return api.Fail[gen.GetStorageIntegrationByRefRes](ctx, h.errs, err), nil
	}
	out, err := h.view(ctx, row)
	if err != nil {
		return api.Fail[gen.GetStorageIntegrationByRefRes](ctx, h.errs, err), nil
	}
	return &gen.GetStorageIntegrationByRefOKHeaders{XTraceID: api.TraceID(ctx), Response: out}, nil
}

// UpdateStorageIntegration replaces the integration's configuration and credentials.
func (h *Handler) UpdateStorageIntegration(ctx context.Context, req *gen.UpdateStorageIntegrationRequest, params gen.UpdateStorageIntegrationParams) (gen.UpdateStorageIntegrationRes, error) {
	t, err := tenant.Current(ctx)
	if err != nil {
		return api.Fail[gen.UpdateStorageIntegrationRes](ctx, h.errs, err), nil
	}
	row, err := h.svc.Update(ctx, t, params.IntegrationID, input(req))
	if err != nil {
		return api.Fail[gen.UpdateStorageIntegrationRes](ctx, h.errs, err), nil
	}
	out, err := h.view(ctx, row)
	if err != nil {
		return api.Fail[gen.UpdateStorageIntegrationRes](ctx, h.errs, err), nil
	}
	return &gen.GetStorageIntegrationByRefOKHeaders{XTraceID: api.TraceID(ctx), Response: out}, nil
}

// SetStorageIntegrationActive turns the integration on or off.
func (h *Handler) SetStorageIntegrationActive(ctx context.Context, req *gen.SetIntegrationActiveRequest, params gen.SetStorageIntegrationActiveParams) (gen.SetStorageIntegrationActiveRes, error) {
	t, err := tenant.Current(ctx)
	if err != nil {
		return api.Fail[gen.SetStorageIntegrationActiveRes](ctx, h.errs, err), nil
	}
	row, err := h.svc.SetActive(ctx, t, params.IntegrationID, req.IsActive)
	if err != nil {
		return api.Fail[gen.SetStorageIntegrationActiveRes](ctx, h.errs, err), nil
	}
	out, err := h.view(ctx, row)
	if err != nil {
		return api.Fail[gen.SetStorageIntegrationActiveRes](ctx, h.errs, err), nil
	}
	return &gen.GetStorageIntegrationByRefOKHeaders{XTraceID: api.TraceID(ctx), Response: out}, nil
}

// DeleteStorageIntegration removes the workspace's storage integration and its credentials.
func (h *Handler) DeleteStorageIntegration(ctx context.Context, params gen.DeleteStorageIntegrationParams) (gen.DeleteStorageIntegrationRes, error) {
	t, err := tenant.Current(ctx)
	if err != nil {
		return api.Fail[gen.DeleteStorageIntegrationRes](ctx, h.errs, err), nil
	}
	if err := h.svc.Delete(ctx, t, params.IntegrationID); err != nil {
		return api.Fail[gen.DeleteStorageIntegrationRes](ctx, h.errs, err), nil
	}
	return &gen.DeleteStorageIntegrationNoContent{XTraceID: api.TraceID(ctx)}, nil
}

// storageRequest is the configuration and credentials both creating and replacing a storage
// integration carry.
type storageRequest interface {
	GetDisplayName() string
	GetAccessKey() string
	GetSecretKey() string
	GetBucketName() string
	GetRegion() string
	GetEndpointURL() string
	GetForcePathStyle() bool
}

// input reads a create or replace request's configuration and credentials.
func input(req storageRequest) Input {
	return Input{
		DisplayName: req.GetDisplayName(), AccessKey: req.GetAccessKey(), SecretKey: req.GetSecretKey(),
		BucketName: req.GetBucketName(), Region: req.GetRegion(), EndpointURL: req.GetEndpointURL(),
		ForcePathStyle: req.GetForcePathStyle(),
	}
}

// view is the integration as the API shows it, with its configuration.
func (h *Handler) view(ctx context.Context, row db.StorageIntegration) (gen.StorageIntegration, error) {
	config, err := h.svc.Config(ctx, row)
	if err != nil {
		return gen.StorageIntegration{}, err
	}
	return toAPI(row, config), nil
}

// toAPI is the integration as the API shows it: its configuration and access key ID as the client
// wrote them, and of the secret key only whether it is set and its length.
func toAPI(row db.StorageIntegration, config Config) gen.StorageIntegration {
	return gen.StorageIntegration{
		ID: row.ID, TenantID: row.TenantID, StorageRef: row.StorageRef,
		DisplayName: row.DisplayName, IsActive: row.IsActive != nil && *row.IsActive,
		CredentialsPresent: row.SecretPresent,
		BucketName:         config.BucketName, Region: config.Region, EndpointURL: config.EndpointURL,
		ForcePathStyle: config.ForcePathStyle, AccessKey: config.AccessKey,
		SecretKey: gen.MaskedCredential{Present: row.SecretPresent, Length: config.SecretKeyLength},
	}
}
