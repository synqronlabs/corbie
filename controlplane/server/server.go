// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

// Package server builds the control plane's HTTP handler: the generated API with every resource's
// handler composed by embedding, behind the middleware every core operation shares, the probes,
// and the routes cloud mounts with a chain of their own (ARCHITECTURE.md, "Control plane").
package server

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"

	"corbie.sh/controlplane/analytics"
	"corbie.sh/controlplane/api"
	"corbie.sh/controlplane/api/gen"
	"corbie.sh/controlplane/apitoken"
	"corbie.sh/controlplane/audit"
	"corbie.sh/controlplane/autoreply"
	"corbie.sh/controlplane/connectedapp"
	"corbie.sh/controlplane/credential"
	"corbie.sh/controlplane/deliverability"
	"corbie.sh/controlplane/domain"
	"corbie.sh/controlplane/forwarding"
	"corbie.sh/controlplane/inboundroute"
	"corbie.sh/controlplane/invite"
	"corbie.sh/controlplane/ippool"
	"corbie.sh/controlplane/listener"
	"corbie.sh/controlplane/me"
	"corbie.sh/controlplane/member"
	"corbie.sh/controlplane/passkey"
	"corbie.sh/controlplane/quota"
	"corbie.sh/controlplane/ratelimit"
	"corbie.sh/controlplane/recipientset"
	"corbie.sh/controlplane/relay"
	"corbie.sh/controlplane/routingscript"
	"corbie.sh/controlplane/signin"
	"corbie.sh/controlplane/storage"
	"corbie.sh/controlplane/suppression"
	"corbie.sh/controlplane/tenant"
	"corbie.sh/controlplane/webhook"
	"corbie.sh/controlplane/webhooksub"
	idsignin "corbie.sh/identity/signin"
	"corbie.sh/telemetry/probes"
)

// HoldReader reads whether a workspace is under an access hold. *db.Queries implements it.
type HoldReader interface {
	TenantAccessHeldBySlug(ctx context.Context, slug string) (bool, error)
}

// A Mount is a set of routes the core API does not serve, such as the hosted product's own API
// (ARCHITECTURE.md, extension point 1), on a ServeMux pattern of its own. Its handler brings
// its own chain: the hold middleware is not on it, so an access hold never blocks the hosted routes
// a held workspace needs in order to lift its hold.
type Mount struct {
	Pattern string
	Handler http.Handler
}

// Options are what the server is built from. Logger and Holds are required.
type Options struct {
	Logger *slog.Logger
	Holds  HoldReader
	// Tenants resolves the workspace each tenant-bound operation names and answers the workspace
	// and hold operations.
	Tenants *tenant.Service
	// Domains answers the domain and sending-domain policy operations.
	Domains *domain.Service
	// Listeners answers the listener and listener notification operations.
	Listeners *listener.Service
	// Deliverability answers the measured-reputation operations.
	Deliverability *deliverability.Service
	// AutoReply answers the auto-reply template operations.
	AutoReply *autoreply.Service
	// Credentials answers the listener credential operations.
	Credentials *credential.Service
	// WebhookSubscriptions answers the webhook subscription operations.
	WebhookSubscriptions *webhooksub.Service
	// InboundRoutes answers the inbound-route operations.
	InboundRoutes *inboundroute.Service
	// Suppressions answers the suppression operations.
	Suppressions *suppression.Service
	// RecipientSets answers the recipient-set and member operations.
	RecipientSets *recipientset.Service
	// SMTPRelays answers the SMTP relay operations.
	SMTPRelays *relay.Service
	// Webhooks answers the webhook endpoint operations.
	Webhooks *webhook.Service
	// Storage answers the storage-integration operations.
	Storage *storage.Service
	// Forwarding answers the SMTP forward destination operations.
	Forwarding *forwarding.Service
	// Audit answers the audit log, inbound routing outcome, dedicated IP pool, and resource
	// search operations.
	Audit *audit.Service
	// RateLimits answers the MTA and control-plane rate-limit override operations.
	RateLimits *ratelimit.Service
	// RateLimiter enforces the control-plane operation limits. Left nil, requests are not
	// throttled and overrides have no effect.
	RateLimiter OperationLimiter
	// ClientAddresses finds the address each request came from, for the per-address limits.
	ClientAddresses ClientAddresses
	// Quotas answers the workspace quota and limit-profile operations.
	Quotas *quota.Service
	// RoutingScripts answers the routing-script operations.
	RoutingScripts *routingscript.Service
	// IPPools answers the platform IP-pool, address, and lease operations.
	IPPools *ippool.Service
	// EdgeAgents answers the platform edge-agent enrollment, credential, and status operations.
	EdgeAgents *ippool.AgentService
	// Analytics answers the mail analytics operations.
	Analytics *analytics.Service
	// Members, APITokens, Me, and SignIn answer the identity operations.
	Members       *member.Service
	Invites       *invite.Service
	APITokens     *apitoken.Service
	Me            *me.Service
	SignIn        *idsignin.Flow
	Passkeys      *passkey.Service
	ConnectedApps *connectedapp.Service
	// ErrorTables are the resources' error-to-problem tables, joined with the server's own into the
	// one mapping (ARCHITECTURE.md, "Errors map to HTTP once").
	ErrorTables [][]api.Mapping
	// Security authenticates and authorizes each operation's bearer token: api.Authorizer. Left
	// nil, every authenticated operation is refused.
	Security gen.SecurityHandler
	// Readiness are the dependency checks /readyz reports.
	Readiness []probes.Check
	Mounts    []Mount
}

// handler is the composed API: every core resource's Handler is embedded here, and an operation no
// resource implements yet answers 501 not_implemented.
type handler struct {
	*tenantAPI
	*domainAPI
	*listenerAPI
	*deliverabilityAPI
	*autoReplyAPI
	*credentialAPI
	*webhookSubscriptionAPI
	*inboundRouteAPI
	*suppressionAPI
	*recipientSetAPI
	*relayAPI
	*webhookAPI
	*storageAPI
	*forwardingAPI
	*auditAPI
	*rateLimitAPI
	*quotaAPI
	*routingScriptAPI
	*ippoolAPI
	*analyticsAPI
	*memberAPI
	*inviteAPI
	*apitokenAPI
	*meAPI
	*signinAPI
	*passkeyAPI
	*connectedAppsAPI
	unimplemented
}

// The resources' handlers are all named Handler; these aliases give each embedded field its own
// name.
type (
	tenantAPI              = tenant.Handler
	domainAPI              = domain.Handler
	listenerAPI            = listener.Handler
	deliverabilityAPI      = deliverability.Handler
	autoReplyAPI           = autoreply.Handler
	credentialAPI          = credential.Handler
	webhookSubscriptionAPI = webhooksub.Handler
	inboundRouteAPI        = inboundroute.Handler
	suppressionAPI         = suppression.Handler
	recipientSetAPI        = recipientset.Handler
	relayAPI               = relay.Handler
	webhookAPI             = webhook.Handler
	storageAPI             = storage.Handler
	forwardingAPI          = forwarding.Handler
	auditAPI               = audit.Handler
	rateLimitAPI           = ratelimit.Handler
	quotaAPI               = quota.Handler
	routingScriptAPI       = routingscript.Handler
	ippoolAPI              = ippool.Handler
	analyticsAPI           = analytics.Handler
	memberAPI              = member.Handler
	inviteAPI              = invite.Handler
	apitokenAPI            = apitoken.Handler
	meAPI                  = me.Handler
	signinAPI              = signin.Handler
	passkeyAPI             = passkey.Handler
	connectedAppsAPI       = connectedapp.Handler
)

// resourceErrors are the tables the server joins into the one mapping, beside the caller's.
var resourceErrors = [][]api.Mapping{
	errorTable, api.IdentityErrors, tenant.Errors, domain.Errors, listener.Errors,
	autoreply.Errors, credential.Errors, webhooksub.Errors, inboundroute.Errors,
	suppression.Errors, recipientset.Errors, relay.Errors, webhook.Errors, storage.Errors,
	forwarding.Errors, audit.Errors, ratelimit.Errors, quota.Errors, routingscript.Errors,
	ippool.Errors, analytics.Errors, member.Errors, invite.Errors, apitoken.Errors,
	me.Errors, signin.Errors, passkey.Errors, connectedapp.Errors,
}

// compose builds the handler every operation is answered by.
func compose(opts Options, problems *api.Errors) (handler, error) {
	signIn, err := signin.NewHandler(opts.SignIn, problems)
	if err != nil {
		return handler{}, fmt.Errorf("server: %w", err)
	}
	return handler{
		tenantAPI:              tenant.NewHandler(opts.Tenants, problems),
		domainAPI:              domain.NewHandler(opts.Domains, problems),
		listenerAPI:            listener.NewHandler(opts.Listeners, problems),
		deliverabilityAPI:      deliverability.NewHandler(opts.Deliverability, problems),
		autoReplyAPI:           autoreply.NewHandler(opts.AutoReply, problems),
		credentialAPI:          credential.NewHandler(opts.Credentials, problems),
		webhookSubscriptionAPI: webhooksub.NewHandler(opts.WebhookSubscriptions, problems),
		inboundRouteAPI:        inboundroute.NewHandler(opts.InboundRoutes, problems),
		suppressionAPI:         suppression.NewHandler(opts.Suppressions, problems),
		recipientSetAPI:        recipientset.NewHandler(opts.RecipientSets, problems),
		relayAPI:               relay.NewHandler(opts.SMTPRelays, problems),
		webhookAPI:             webhook.NewHandler(opts.Webhooks, problems),
		storageAPI:             storage.NewHandler(opts.Storage, problems),
		forwardingAPI:          forwarding.NewHandler(opts.Forwarding, problems),
		auditAPI:               audit.NewHandler(opts.Audit, problems),
		rateLimitAPI:           ratelimit.NewHandler(opts.RateLimits, problems),
		quotaAPI:               quota.NewHandler(opts.Quotas, problems),
		routingScriptAPI:       routingscript.NewHandler(opts.RoutingScripts, problems),
		ippoolAPI:              ippool.NewHandler(opts.IPPools, opts.EdgeAgents, problems),
		analyticsAPI:           analytics.NewHandler(opts.Analytics, problems),
		memberAPI:              member.NewHandler(opts.Members, problems),
		inviteAPI:              invite.NewHandler(opts.Invites, problems),
		apitokenAPI:            apitoken.NewHandler(opts.APITokens, problems),
		meAPI:                  me.NewHandler(opts.Me, problems),
		signinAPI:              signIn,
		passkeyAPI:             passkey.NewHandler(opts.Passkeys, problems),
		connectedAppsAPI:       connectedapp.NewHandler(opts.ConnectedApps, problems),
	}, nil
}

// required reports whether every dependency is set.
func (opts Options) required() bool {
	return opts.coreRequired() && opts.configurationRequired() && opts.deliveryRequired() && opts.identityRequired()
}

// coreRequired reports whether the workspace, configuration, and delivery resources are set.
func (opts Options) coreRequired() bool {
	return opts.Logger != nil && opts.Holds != nil && opts.Tenants != nil && opts.Domains != nil &&
		opts.Listeners != nil && opts.Deliverability != nil && opts.AutoReply != nil &&
		opts.Credentials != nil && opts.InboundRoutes != nil
}

// configurationRequired reports whether the remaining configuration resources are set.
func (opts Options) configurationRequired() bool {
	return opts.Suppressions != nil && opts.RecipientSets != nil && opts.SMTPRelays != nil &&
		opts.Webhooks != nil && opts.WebhookSubscriptions != nil && opts.Storage != nil && opts.Forwarding != nil
}

// deliveryRequired reports whether the routing, platform, and analytics resources are set.
func (opts Options) deliveryRequired() bool {
	return opts.Audit != nil && opts.RateLimits != nil && opts.Quotas != nil &&
		opts.RoutingScripts != nil && opts.IPPools != nil && opts.EdgeAgents != nil && opts.Analytics != nil
}

// identityRequired reports whether the identity resources and security handler are set.
func (opts Options) identityRequired() bool {
	return opts.Members != nil && opts.Invites != nil && opts.APITokens != nil &&
		opts.Me != nil && opts.SignIn != nil && opts.ConnectedApps != nil
}

// unimplemented answers 501 for the operations no resource serves yet. It is embedded one level
// deeper than the resources' handlers, so a resource's method always wins.
type unimplemented struct {
	gen.UnimplementedHandler
}

// New builds the control plane's handler. A missing dependency fails here, not on a request.
func New(opts Options) (http.Handler, error) {
	if !opts.required() {
		return nil, errors.New("server: logger, holds, and every resource are required")
	}
	problems, err := api.NewErrors(opts.Logger, append(slices.Clone(resourceErrors), opts.ErrorTables...)...)
	if err != nil {
		return nil, fmt.Errorf("server: %w", err)
	}
	security := opts.Security
	if security == nil {
		security = refuseAll{}
	}
	composed, err := compose(opts, problems)
	if err != nil {
		return nil, err
	}
	apiServer, err := gen.NewServer(composed, security, append(problems.ServerOptions(),
		gen.WithMiddleware(opts.Tenants.Resolver(), holdWrites(opts.Holds, opts.Logger),
			limitOperations(opts.RateLimiter, opts.RateLimits, opts.Logger)))...)
	if err != nil {
		return nil, fmt.Errorf("server: build the generated API: %w", err)
	}
	mux := http.NewServeMux()
	mux.Handle("GET /healthz", probes.HealthHandler())
	mux.Handle("GET /readyz", probes.ReadinessHandler(probes.Options{Logger: opts.Logger, Checks: opts.Readiness}))
	mux.Handle("/v1/", api.Classify(apiServer, instrument(opts.Logger, problems, routeName,
		limitWrites(gatePolicy(problems, apiServer)))))
	for _, m := range opts.Mounts {
		if m.Pattern == "" || m.Handler == nil {
			return nil, errors.New("server: a mount needs a pattern and a handler")
		}
		mux.Handle(m.Pattern, instrument(opts.Logger, problems, func(*http.Request) string { return m.Pattern }, m.Handler))
	}
	return opts.ClientAddresses.Handler(mux), nil
}

// routeName is a core request's route for logs, spans, and metrics: the contract's path pattern,
// never the path itself, which can carry addresses.
func routeName(r *http.Request) string {
	if route, ok := api.RouteFromContext(r.Context()); ok {
		return route.Pattern
	}
	return "/v1"
}

// refuseAll is the security handler until identity exists: no bearer token is valid, so every
// authenticated operation answers 401 and nothing is reachable without authorization.
type refuseAll struct{}

func (refuseAll) HandleBearerAuth(context.Context, gen.OperationName, gen.BearerAuth) (context.Context, error) {
	return nil, errors.New("server: no authentication is configured")
}
