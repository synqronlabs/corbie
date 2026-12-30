// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package natscallout

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
	"time"
	"uuid"

	"github.com/nats-io/jwt/v2"
	"github.com/nats-io/nkeys"

	messaging "corbie.sh/bus"
	db "corbie.sh/store/postgres/gen"
	"corbie.sh/store/spool"
)

// The hub handler admits edge agents to the bus account (docs/design/delivery.md, "Edge
// agents"). An agent proves its identity by signing the server's nonce with its own nkey; the
// public key is its edge_agents.credential_ref. Hub services keep their configured identities and
// are listed as the callout's auth users, so this handler only ever sees agents.

// ErrUnknownAgent is returned when no single active agent holds the presented key, or the nonce
// signature does not verify.
var ErrUnknownAgent = errors.New("nats auth callout: unknown edge agent")

// AgentStore reads what an agent's grant is computed from. *db.Queries implements it.
type AgentStore interface {
	ListActiveEdgeAgentsByCredential(ctx context.Context, credentialRef *string) ([]db.ListActiveEdgeAgentsByCredentialRow, error)
	ListEdgeAgentPoolIDs(ctx context.Context, agentID *uuid.UUID) ([]uuid.UUID, error)
}

// AgentGrant is a verified agent and the pools its IPs are in.
type AgentGrant struct {
	AgentID uuid.UUID
	Name    string
	Pools   []uuid.UUID
}

// verifyAgent checks the nonce signature and looks the agent up by its public key.
func verifyAgent(ctx context.Context, store AgentStore, opts jwt.ConnectOptions, nonce string) (AgentGrant, error) {
	publicKey := strings.TrimSpace(opts.Nkey)
	if !nkeys.IsValidPublicUserKey(publicKey) || nonce == "" || opts.SignedNonce == "" {
		return AgentGrant{}, ErrUnknownAgent
	}
	verifier, err := nkeys.FromPublicKey(publicKey)
	if err != nil {
		return AgentGrant{}, ErrUnknownAgent
	}
	signature, err := decodeNonceSignature(opts.SignedNonce)
	if err != nil || verifier.Verify([]byte(nonce), signature) != nil {
		return AgentGrant{}, ErrUnknownAgent
	}
	agents, err := store.ListActiveEdgeAgentsByCredential(ctx, &publicKey)
	if err != nil {
		return AgentGrant{}, fmt.Errorf("look up edge agent: %w", err)
	}
	if len(agents) != 1 {
		return AgentGrant{}, ErrUnknownAgent
	}
	agent := agents[0]
	pools, err := store.ListEdgeAgentPoolIDs(ctx, &agent.ID)
	if err != nil {
		return AgentGrant{}, fmt.Errorf("list edge agent %s pools: %w", agent.ID, err)
	}
	return AgentGrant{AgentID: agent.ID, Name: agent.Name, Pools: pools}, nil
}

// decodeNonceSignature decodes a client's nonce signature. Clients send it in URL-safe base64
// without padding; the server accepts the standard alphabet too, and so does this.
func decodeNonceSignature(signature string) ([]byte, error) {
	if decoded, err := base64.RawURLEncoding.DecodeString(signature); err == nil {
		return decoded, nil
	}
	return base64.StdEncoding.DecodeString(signature)
}

// AgentInboxPrefix is the inbox prefix an agent sets on its connection. Its replies arrive only
// under its own prefix, so one agent cannot read another's.
func AgentInboxPrefix(agentID uuid.UUID) string { return "_INBOX.corbie.edge." + agentID.String() }

// agentPermissions is the agent permission table of docs/design/delivery.md, and the whole
// grant: NATS refuses every subject not named here.
func agentPermissions(grant AgentGrant) jwt.Permissions {
	id := grant.AgentID.String()
	pub := []string{
		"$JS.API.INFO",
		messaging.OutcomeSubject(grant.AgentID),
		messaging.EdgeReportSubject(grant.AgentID),
		messaging.RelayCredentialsSubject(grant.AgentID),
	}
	for _, pool := range grant.Pools {
		stream := messaging.PoolStreamName(pool)
		pub = append(pub,
			"$JS.API.CONSUMER.MSG.NEXT."+stream+"."+messaging.PoolConsumerName,
			"$JS.API.CONSUMER.INFO."+stream+"."+messaging.PoolConsumerName,
			"$JS.ACK."+stream+"."+messaging.PoolConsumerName+".>",
		)
	}
	// An object's metadata is read first through the stream leader's message-get API, then its
	// chunks through ordered consumers. Direct get remains for agents still rolling forward.
	pub = append(pub, orderedReadGrant("OBJ_"+spool.Bucket, "$O."+spool.Bucket+".C.>")...)
	pub = append(pub,
		"$JS.API.STREAM.MSG.GET.OBJ_"+spool.Bucket,
		"$JS.API.DIRECT.GET.OBJ_"+spool.Bucket+".$O."+spool.Bucket+".M.*")
	pub = append(pub, kvWatchGrant(messaging.EdgeAgentsBucket, "agents."+id+".>")...)
	pub = append(pub, kvWatchGrant(messaging.EdgeHoldsBucket, "holds.>")...)
	pub = append(pub,
		"$JS.API.STREAM.INFO.KV_"+messaging.SuppressionBucket,
		"$JS.API.DIRECT.GET.KV_"+messaging.SuppressionBucket+".$KV."+messaging.SuppressionBucket+".suppress.>",
	)
	return jwt.Permissions{
		Pub: jwt.Permission{Allow: pub},
		Sub: jwt.Permission{Allow: []string{AgentInboxPrefix(grant.AgentID) + ".>"}},
	}
}

// orderedReadGrant lets an agent read a stream through ordered ephemeral consumers filtered to
// filter: create one, pull from it, look it up, and delete it, plus the stream's info. The stream
// holds no durable, so the consumer names it may pull from are only ever ephemeral readers.
func orderedReadGrant(stream, filter string) []string {
	return []string{
		"$JS.API.STREAM.INFO." + stream,
		"$JS.API.CONSUMER.CREATE." + stream + ".*." + filter,
		"$JS.API.CONSUMER.INFO." + stream + ".*",
		"$JS.API.CONSUMER.MSG.NEXT." + stream + ".*",
		"$JS.API.CONSUMER.DELETE." + stream + ".*",
	}
}

// kvWatchGrant lets an agent watch the keys of a bucket under filter, and read them directly.
func kvWatchGrant(bucket, filter string) []string {
	stream := "KV_" + bucket
	return append(orderedReadGrant(stream, "$KV."+bucket+"."+filter),
		"$JS.API.DIRECT.GET."+stream+".$KV."+bucket+"."+filter)
}

// agentUserJWT mints the user JWT that places an agent's connection in the bus account.
func agentUserJWT(issuer nkeys.KeyPair, subject string, grant AgentGrant, account string, ttl time.Duration, now time.Time) (string, error) {
	if issuer == nil || subject == "" || account == "" || ttl <= 0 {
		return "", fmt.Errorf("nats auth callout: agent jwt needs an issuer, a subject, an account, and a lifetime")
	}
	claims := jwt.NewUserClaims(subject)
	claims.Audience = account
	claims.Name = "corbie-edge-" + grant.Name
	claims.IssuedAt = now.Unix()
	claims.Expires = now.Add(ttl).Unix()
	claims.Permissions = agentPermissions(grant)
	claims.AllowedConnectionTypes = jwt.StringList{jwt.ConnectionTypeStandard}
	token, err := claims.Encode(issuer)
	if err != nil {
		return "", fmt.Errorf("nats auth callout: encode user jwt for edge agent %s: %w", grant.AgentID, err)
	}
	return token, nil
}

// AgentHandlerConfig is the hub handler's policy.
type AgentHandlerConfig struct {
	// Account is the bus account agents join.
	Account string
	// JWTLifetime bounds how long an admitted agent connection lives before it must authenticate
	// again, and so how long a revoked agent can keep a connection it already has.
	JWTLifetime time.Duration
}

// AgentHandler answers the hub's authorization callout requests for edge agents.
type AgentHandler struct {
	store    AgentStore
	issuer   nkeys.KeyPair
	envelope envelope
	config   AgentHandlerConfig
	now      func() time.Time
}

// NewAgentHandler returns a hub handler that signs with issuer. xkey, when set, seals requests and
// responses as the client-tier handler does.
func NewAgentHandler(store AgentStore, issuer, xkey nkeys.KeyPair, config AgentHandlerConfig) (*AgentHandler, error) {
	if store == nil || issuer == nil {
		return nil, fmt.Errorf("nats auth callout: agent store and issuer key are required")
	}
	if strings.TrimSpace(config.Account) == "" || config.JWTLifetime <= 0 {
		return nil, fmt.Errorf("nats auth callout: agent account and jwt lifetime are required")
	}
	return &AgentHandler{store: store, issuer: issuer, envelope: envelope{xkey: xkey}, config: config, now: time.Now}, nil
}

// Handle processes one authorization request, with the client-tier handler's two failure modes: a
// refused agent gets a signed error response and a nil error, and an infrastructure failure an
// error and no response, which the server treats as a refusal when the callout times out.
func (h *AgentHandler) Handle(ctx context.Context, requestPayload []byte, serverXKey string) (_ []byte, err error) {
	result := admitted
	ctx, done := startDecision(ctx, "hub")
	defer func() { done(&result, err) }()
	request, subject, err := h.envelope.decode(requestPayload, serverXKey)
	if err != nil {
		return nil, err
	}
	grant, err := verifyAgent(ctx, h.store, request.ConnectOptions, request.ClientInformation.Nonce)
	if errors.Is(err, ErrUnknownAgent) {
		result = refusedFor(err)
		response, encodeErr := errorResponse(h.issuer, request, subject, refusalReason, h.now())
		if encodeErr != nil {
			return nil, encodeErr
		}
		return h.envelope.seal(response, request)
	}
	if err != nil {
		return nil, fmt.Errorf("nats auth callout: %w", err)
	}
	token, err := agentUserJWT(h.issuer, subject, grant, h.config.Account, h.config.JWTLifetime, h.now())
	if err != nil {
		return nil, err
	}
	response, err := authorizationResponse(h.issuer, request, subject, token, h.now())
	if err != nil {
		return nil, err
	}
	return h.envelope.seal(response, request)
}
