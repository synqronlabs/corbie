package forwarding

import (
	"context"
	"errors"
	"uuid"

	googleuuid "github.com/google/uuid"

	"corbie.sh/controlplane/api"
	"corbie.sh/controlplane/api/gen"
	"corbie.sh/controlplane/tenant"
	"corbie.sh/identity"
)

// Handler answers the SMTP forward destination operations. The composed server embeds it.
type Handler struct {
	svc  *Service
	errs *api.Errors
}

// NewHandler returns the Handler, answering failures with errs.
func NewHandler(svc *Service, errs *api.Errors) *Handler { return &Handler{svc: svc, errs: errs} }

// CreateSMTPForwardDestination adds a pending destination, and queues its verification mail when
// delivery is configured.
func (h *Handler) CreateSMTPForwardDestination(ctx context.Context, req *gen.CreateSMTPForwardDestinationRequest, params gen.CreateSMTPForwardDestinationParams) (gen.CreateSMTPForwardDestinationRes, error) {
	t, err := tenant.Current(ctx)
	if err != nil {
		return api.Fail[gen.CreateSMTPForwardDestinationRes](ctx, h.errs, err), nil
	}
	destination, err := h.svc.Create(ctx, t, CreateInput{
		DestinationRef: req.DestinationRef, DisplayName: req.DisplayName, EmailAddress: req.EmailAddress,
	})
	if err != nil {
		return withRetryAfter(api.Fail[gen.CreateSMTPForwardDestinationRes](ctx, h.errs, err), err), nil
	}
	return &gen.CreateSMTPForwardDestinationCreatedHeaders{
		Location: gen.NewOptString("/v1/tenants/" + string(params.Slug) + "/smtp-forward-destinations/" + destination.ID.String()),
		XTraceID: api.TraceID(ctx),
		Response: toAPI(destination),
	}, nil
}

// ListSMTPForwardDestinations returns one page of the workspace's destinations in reference order.
func (h *Handler) ListSMTPForwardDestinations(ctx context.Context, params gen.ListSMTPForwardDestinationsParams) (gen.ListSMTPForwardDestinationsRes, error) {
	t, err := tenant.Current(ctx)
	if err != nil {
		return api.Fail[gen.ListSMTPForwardDestinationsRes](ctx, h.errs, err), nil
	}
	page, err := ParsePage(t, params.PageSize.Or(api.DefaultPageSize), params.PageToken.Or(""))
	if err != nil {
		return api.Fail[gen.ListSMTPForwardDestinationsRes](ctx, h.errs, err), nil
	}
	rows, err := h.svc.List(ctx, t, page)
	if err != nil {
		return api.Fail[gen.ListSMTPForwardDestinationsRes](ctx, h.errs, err), nil
	}
	rows, tokens, err := api.Paginate(rows, page, func(row Destination) []string {
		return []string{row.DestinationRef, row.ID.String()}
	})
	if err != nil {
		return api.Fail[gen.ListSMTPForwardDestinationsRes](ctx, h.errs, err), nil
	}
	out := make([]gen.SMTPForwardDestination, len(rows))
	for i, row := range rows {
		out[i] = toAPI(row)
	}
	res := &gen.ListSMTPForwardDestinationsOKHeaders{XTraceID: api.TraceID(ctx), Response: out}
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

// GetSMTPForwardDestination returns the workspace's destination.
func (h *Handler) GetSMTPForwardDestination(ctx context.Context, params gen.GetSMTPForwardDestinationParams) (gen.GetSMTPForwardDestinationRes, error) {
	t, err := tenant.Current(ctx)
	if err != nil {
		return api.Fail[gen.GetSMTPForwardDestinationRes](ctx, h.errs, err), nil
	}
	destination, err := h.svc.Get(ctx, t, googleuuid.UUID(params.DestinationID))
	if err != nil {
		return api.Fail[gen.GetSMTPForwardDestinationRes](ctx, h.errs, err), nil
	}
	return &gen.SMTPForwardDestinationHeaders{XTraceID: api.TraceID(ctx), Response: toAPI(destination)}, nil
}

// GetSMTPForwardDestinationByRef returns the workspace's destination by the reference a routing
// script names.
func (h *Handler) GetSMTPForwardDestinationByRef(ctx context.Context, params gen.GetSMTPForwardDestinationByRefParams) (gen.GetSMTPForwardDestinationByRefRes, error) {
	t, err := tenant.Current(ctx)
	if err != nil {
		return api.Fail[gen.GetSMTPForwardDestinationByRefRes](ctx, h.errs, err), nil
	}
	destination, err := h.svc.GetByRef(ctx, t, params.DestinationRef)
	if err != nil {
		return api.Fail[gen.GetSMTPForwardDestinationByRefRes](ctx, h.errs, err), nil
	}
	return &gen.SMTPForwardDestinationHeaders{XTraceID: api.TraceID(ctx), Response: toAPI(destination)}, nil
}

// DeleteSMTPForwardDestination removes the workspace's destination.
func (h *Handler) DeleteSMTPForwardDestination(ctx context.Context, params gen.DeleteSMTPForwardDestinationParams) (gen.DeleteSMTPForwardDestinationRes, error) {
	t, err := tenant.Current(ctx)
	if err != nil {
		return api.Fail[gen.DeleteSMTPForwardDestinationRes](ctx, h.errs, err), nil
	}
	if err := h.svc.Delete(ctx, t, googleuuid.UUID(params.DestinationID)); err != nil {
		return api.Fail[gen.DeleteSMTPForwardDestinationRes](ctx, h.errs, err), nil
	}
	return &gen.DeleteSMTPForwardDestinationNoContent{XTraceID: api.TraceID(ctx)}, nil
}

// SendSMTPForwardDestinationVerification queues another confirmation mail for a pending
// destination and replaces the reminder the previous request queued.
func (h *Handler) SendSMTPForwardDestinationVerification(ctx context.Context, params gen.SendSMTPForwardDestinationVerificationParams) (gen.SendSMTPForwardDestinationVerificationRes, error) {
	t, err := tenant.Current(ctx)
	if err != nil {
		return api.Fail[gen.SendSMTPForwardDestinationVerificationRes](ctx, h.errs, err), nil
	}
	destination, err := h.svc.SendVerification(ctx, t, googleuuid.UUID(params.DestinationID))
	if err != nil {
		return withRetryAfter(api.Fail[gen.SendSMTPForwardDestinationVerificationRes](ctx, h.errs, err), err), nil
	}
	return &gen.SMTPForwardDestinationHeaders{XTraceID: api.TraceID(ctx), Response: toAPI(destination)}, nil
}

// ConfirmSMTPForwardDestination spends the mailed token once and reports whether it verified a
// destination. Every unusable token answers the same way.
func (h *Handler) ConfirmSMTPForwardDestination(ctx context.Context, req *gen.ConfirmSMTPForwardDestinationRequest) (gen.ConfirmSMTPForwardDestinationRes, error) {
	verified, err := h.svc.Confirm(ctx, req.Token)
	if err != nil {
		return api.Fail[gen.ConfirmSMTPForwardDestinationRes](ctx, h.errs, err), nil
	}
	return &gen.SMTPForwardDestinationConfirmationHeaders{
		CacheControl: gen.NewOptString("no-store"), XTraceID: api.TraceID(ctx),
		Response: gen.SMTPForwardDestinationConfirmation{Verified: verified},
	}, nil
}

// PlatformVerifySMTPForwardDestination marks a pending destination verified on a platform
// administrator's authority, recording the reason they gave.
func (h *Handler) PlatformVerifySMTPForwardDestination(ctx context.Context, req *gen.PlatformVerifySMTPForwardDestinationRequest, params gen.PlatformVerifySMTPForwardDestinationParams) (gen.PlatformVerifySMTPForwardDestinationRes, error) {
	p, ok := identity.FromContext(ctx)
	if !ok {
		return api.Fail[gen.PlatformVerifySMTPForwardDestinationRes](ctx, h.errs, ErrPlatformAdminRequired), nil
	}
	destination, err := h.svc.PlatformVerify(ctx, p, string(params.Slug), googleuuid.UUID(params.DestinationID), req.Reason)
	if err != nil {
		return api.Fail[gen.PlatformVerifySMTPForwardDestinationRes](ctx, h.errs, err), nil
	}
	return &gen.SMTPForwardDestinationHeaders{XTraceID: api.TraceID(ctx), Response: toAPI(destination)}, nil
}

// withRetryAfter adds the contract's Retry-After hint to the 429 the error mapping produced.
func withRetryAfter[R any](res R, err error) R {
	seconds := retryAfter(err)
	if seconds == "" {
		return res
	}
	if tooMany, ok := any(res).(*gen.TooManyRequestsHeaders); ok {
		tooMany.RetryAfter = gen.NewOptString(seconds)
	}
	return res
}

// retryAfter is how long a rate-limited caller waits before asking again.
func retryAfter(err error) string {
	switch {
	case errors.Is(err, ErrVerificationCooldown):
		return "60"
	case errors.Is(err, ErrVerificationRateLimited):
		return "3600"
	default:
		return ""
	}
}

// toAPI is the destination as the API shows it.
func toAPI(destination Destination) gen.SMTPForwardDestination {
	method := gen.NilSMTPForwardDestinationVerificationMethod{}
	if destination.VerificationMethod == nil {
		method.SetToNull()
	} else {
		method.SetTo(gen.SMTPForwardDestinationVerificationMethod(*destination.VerificationMethod))
	}
	out := gen.SMTPForwardDestination{
		ID: uuid.UUID(destination.ID), TenantID: uuid.UUID(destination.TenantID),
		DestinationRef: destination.DestinationRef, DisplayName: destination.DisplayName,
		EmailAddress:       destination.EmailAddress,
		VerificationStatus: gen.SMTPForwardDestinationVerificationStatus(destination.VerificationStatus),
		VerificationMethod: method,
		DeliveryStatus:     gen.SMTPForwardVerificationDeliveryStatus(destination.DeliveryStatus),
		CreatedAt:          destination.CreatedAt, UpdatedAt: destination.UpdatedAt,
	}
	if destination.VerifiedAt != nil {
		out.VerifiedAt = gen.NewOptNilDateTime(*destination.VerifiedAt)
	}
	if destination.SentAt != nil {
		out.VerificationEmailSentAt = gen.NewOptNilDateTime(*destination.SentAt)
	}
	return out
}
