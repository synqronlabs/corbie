// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

// Package relaycreds answers edge agents' requests for a smarthost's credentials
// (core/docs/design/delivery.md, "Smarthost relays"). An agent asks on its own subject with the
// grant accept signed into a relay task and the pool it fetched the task from. The broker answers
// only for a grant that verifies and has not expired, an agent that holds an IP in that pool, and a
// pool the workspace's relay may leave from; it reads the relay and its credentials from Postgres
// and OpenBao for each request and keeps nothing.
package relaycreds

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"
	"uuid"

	"github.com/nats-io/nats.go"
	"google.golang.org/protobuf/proto"

	events "corbie.sh/api/proto/gen/corbie/v1"
	"corbie.sh/bus"
	"corbie.sh/delivery/relaygrant"
	"corbie.sh/delivery/smtp"
	db "corbie.sh/store/postgres/gen"
)

// answerTimeout bounds the reads behind one answer. The agent waits a little longer.
const answerTimeout = 10 * time.Second

// Store authorizes a fetch. *db.Queries implements it.
type Store interface {
	AuthorizeRelayCredentialFetch(ctx context.Context, arg db.AuthorizeRelayCredentialFetchParams) (db.AuthorizeRelayCredentialFetchRow, error)
}

// Smarthosts reads a workspace's relay and its credentials. smtp.StoredSmarthosts implements it.
type Smarthosts interface {
	Lookup(ctx context.Context, tenantID uuid.UUID, relayRef string) (smtp.Smarthost, error)
}

// Options configures a Broker. Logger and Clock are optional.
type Options struct {
	Grants     *relaygrant.Signer
	Store      Store
	Smarthosts Smarthosts
	Logger     *slog.Logger
	Clock      func() time.Time
}

// Broker answers credential requests.
type Broker struct {
	grants     *relaygrant.Signer
	store      Store
	smarthosts Smarthosts
	logger     *slog.Logger
	now        func() time.Time
}

// New returns a Broker.
func New(opts Options) (*Broker, error) {
	if opts.Grants == nil || opts.Store == nil || opts.Smarthosts == nil {
		return nil, errors.New("relaycreds: grants, store, and smarthosts are required")
	}
	b := &Broker{grants: opts.Grants, store: opts.Store, smarthosts: opts.Smarthosts, logger: opts.Logger, now: opts.Clock}
	if b.logger == nil {
		b.logger = slog.Default()
	}
	if b.now == nil {
		b.now = time.Now
	}
	return b, nil
}

// Answer answers agentID's request.
func (b *Broker) Answer(ctx context.Context, agentID uuid.UUID, req *events.RelayCredentialRequest) *events.RelayCredentialResponse {
	grant, err := b.grants.Verify(req.GetGrant(), b.now())
	if err != nil {
		b.logger.WarnContext(ctx, "relay credential request with an invalid grant", "agent_id", agentID, "error", err)
		return refuse(relaygrant.RefusalInvalidGrant)
	}
	log := b.logger.With("agent_id", agentID, "tenant_id", grant.TenantID, "relay_ref", grant.RelayRef, "task_id", grant.TaskID, "pool_id", req.GetPoolId())
	poolID, err := uuid.Parse(req.GetPoolId())
	if err != nil {
		log.WarnContext(ctx, "relay credential request names no pool")
		return refuse(relaygrant.RefusalNotAuthorized)
	}
	auth, err := b.store.AuthorizeRelayCredentialFetch(ctx, db.AuthorizeRelayCredentialFetchParams{
		AgentID: agentID, PoolID: &poolID, TenantID: grant.TenantID,
	})
	if err != nil {
		log.ErrorContext(ctx, "authorize relay credential request", "error", err)
		return refuse(relaygrant.RefusalUnavailable)
	}
	if !auth.AgentHoldsPool || !auth.PoolServesWorkspace {
		log.WarnContext(ctx, "relay credential request refused", "agent_holds_pool", auth.AgentHoldsPool, "pool_serves_workspace", auth.PoolServesWorkspace)
		return refuse(relaygrant.RefusalNotAuthorized)
	}
	host, err := b.smarthosts.Lookup(ctx, grant.TenantID, grant.RelayRef)
	if errors.Is(err, smtp.ErrRelayInactive) {
		return refuse(relaygrant.RefusalRelayInactive)
	}
	if err != nil {
		log.ErrorContext(ctx, "read relay credentials", "error", err)
		return refuse(relaygrant.RefusalUnavailable)
	}
	if host.Port <= 0 || host.Port > 65535 {
		log.ErrorContext(ctx, "relay credentials name no usable port", "port", host.Port)
		return refuse(relaygrant.RefusalUnavailable)
	}
	return &events.RelayCredentialResponse{Host: host.Host, Port: uint32(host.Port), Username: host.Username, Password: host.Password}
}

// Serve answers requests on nc in the broker's queue group until ctx is done, then drains.
// Each replica answers one request at a time; replicas in the queue group share the load.
func (b *Broker) Serve(ctx context.Context, nc *nats.Conn) error {
	sub, err := nc.QueueSubscribe(bus.RelayCredentialsSubjectWildcard, bus.RelayCredentialsQueue, func(msg *nats.Msg) {
		b.handle(ctx, msg)
	})
	if err != nil {
		return fmt.Errorf("relaycreds: subscribe: %w", err)
	}
	<-ctx.Done()
	if err := sub.Drain(); err != nil {
		return fmt.Errorf("relaycreds: drain: %w", err)
	}
	return nil
}

func (b *Broker) handle(ctx context.Context, msg *nats.Msg) {
	if msg.Reply == "" {
		return
	}
	resp := refuse(relaygrant.RefusalNotAuthorized)
	agentID, err := bus.RelayCredentialsAgent(msg.Subject)
	var req events.RelayCredentialRequest
	if err == nil {
		err = proto.Unmarshal(msg.Data, &req)
	}
	if err == nil {
		answerCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), answerTimeout)
		resp = b.Answer(answerCtx, agentID, &req)
		cancel()
	} else {
		b.logger.WarnContext(ctx, "malformed relay credential request", "subject", msg.Subject, "error", err)
	}
	data, err := proto.Marshal(resp)
	if err != nil {
		b.logger.ErrorContext(ctx, "encode relay credential answer", "error", err)
		return
	}
	if err := msg.Respond(data); err != nil {
		b.logger.WarnContext(ctx, "answer relay credential request", "agent_id", agentID, "error", err)
	}
}

func refuse(reason string) *events.RelayCredentialResponse {
	return &events.RelayCredentialResponse{Refusal: reason}
}
