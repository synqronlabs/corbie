// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package natscallout

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/nats-io/jwt/v2"
	"github.com/nats-io/nkeys"
)

// DefaultClientAccount is the account name a client connection is bound to on
// the client-facing tier.
const DefaultClientAccount = "CLIENT"

// refusalReason maps a verification refusal to the text sent back to the
// server. The text is logged by the server and never returned to the client, so
// it stays generic rather than reporting which check failed.
const refusalReason = "authentication failed"

// HandlerConfig holds the authorization policy the handler applies.
type HandlerConfig struct {
	// Account is the client-facing account the user JWT targets. Empty uses
	// DefaultClientAccount.
	Account string
	// JWTLifetime bounds how long an admitted connection may live before the
	// server ends it. It is the upper bound on revocation latency for an
	// already-established connection.
	JWTLifetime time.Duration
}

// Handler answers the server's authorization callout requests.
type Handler struct {
	verifier *Verifier
	issuer   nkeys.KeyPair
	envelope envelope
	config   HandlerConfig
	now      func() time.Time
}

// NewHandler returns a handler that signs responses with the issuer account key.
// The optional xkey keypair enables payload sealing; without it credentials
// cross the hand-off subject in the clear, which is acceptable only in a
// development topology.
func NewHandler(verifier *Verifier, issuer nkeys.KeyPair, xkey nkeys.KeyPair, config HandlerConfig) (*Handler, error) {
	if verifier == nil {
		return nil, fmt.Errorf("nats auth callout: verifier is required")
	}
	if issuer == nil {
		return nil, fmt.Errorf("nats auth callout: issuer key is required")
	}
	if config.JWTLifetime <= 0 {
		return nil, fmt.Errorf("nats auth callout: jwt lifetime must be positive")
	}
	if config.Account == "" {
		config.Account = DefaultClientAccount
	}
	return &Handler{
		verifier: verifier,
		issuer:   issuer,
		envelope: envelope{xkey: xkey},
		config:   config,
		now:      time.Now,
	}, nil
}

// Handle processes one authorization request and returns the response payload to
// publish on the reply subject.
//
// The two failure modes are deliberately different. A credential-level refusal
// returns a signed error response and a nil error: refusing is the correct
// answer, and the server logs the reason. An infrastructure or protocol failure
// returns an error and no response, which fails closed because the server then
// rejects the connection when the callout times out.
func (h *Handler) Handle(ctx context.Context, requestPayload []byte, serverXKey string) (_ []byte, err error) {
	if h == nil || h.verifier == nil || h.issuer == nil {
		return nil, fmt.Errorf("nats auth callout: handler is not configured")
	}
	result := admitted
	ctx, done := startDecision(ctx, "client")
	defer func() { done(&result, err) }()
	request, subject, err := h.envelope.decode(requestPayload, serverXKey)
	if err != nil {
		return nil, err
	}

	grant, err := h.verifier.Verify(ctx, Credential{
		Prefix: request.ConnectOptions.Username,
		Secret: request.ConnectOptions.Password,
	})
	switch {
	case err == nil:
		// Admitted.
	case errors.Is(err, ErrInvalidCredentials), errors.Is(err, ErrAmbiguousCredentials),
		errors.Is(err, ErrNotificationsDisabled), errors.Is(err, ErrCredentialLocked):
		result = refusedFor(err)
		response, encodeErr := errorResponse(h.issuer, request, subject, refusalReason, h.now())
		if encodeErr != nil {
			return nil, encodeErr
		}
		return h.envelope.seal(response, request)
	default:
		return nil, fmt.Errorf("nats auth callout: verify credential: %w", err)
	}

	token, err := userJWT(h.issuer, subject, grant, h.config.Account, h.config.JWTLifetime, h.now())
	if err != nil {
		return nil, err
	}
	response, err := authorizationResponse(h.issuer, request, subject, token, h.now())
	if err != nil {
		return nil, err
	}
	return h.envelope.seal(response, request)
}

// envelope opens authorization requests and seals responses, for both handlers.
type envelope struct {
	xkey nkeys.KeyPair
}

// decode opens and decodes a request, and returns it with the connection identity the reply must
// name.
func (e envelope) decode(payload []byte, serverXKey string) (*jwt.AuthorizationRequestClaims, string, error) {
	if len(payload) == 0 {
		return nil, "", fmt.Errorf("nats auth callout: authorization request is empty")
	}
	plain, err := e.open(payload, serverXKey)
	if err != nil {
		return nil, "", err
	}
	request, err := jwt.DecodeAuthorizationRequestClaims(string(plain))
	if err != nil {
		return nil, "", fmt.Errorf("nats auth callout: decode authorization request: %w", err)
	}
	// The connection identity is the request's subject: the server mints a fresh
	// user nkey per attempt and uses it as the subject. UserNkey carries the same
	// value on requests the server generates, but the subject is what the reply
	// must name, so it is the value to trust and to echo back.
	subject := strings.TrimSpace(request.UserNkey)
	if subject == "" {
		subject = request.Subject
	}
	if subject == "" || request.Server.ID == "" {
		return nil, "", fmt.Errorf("nats auth callout: authorization request is missing its connection identity")
	}
	return request, subject, nil
}

// open decrypts a sealed request when sealing is configured. A sealed server
// requires a sealed answer, so a request that arrives unsealed is a protocol
// error rather than a case to tolerate.
func (e envelope) open(payload []byte, serverXKey string) ([]byte, error) {
	if e.xkey == nil {
		return payload, nil
	}
	serverXKey = strings.TrimSpace(serverXKey)
	if serverXKey == "" {
		return nil, fmt.Errorf("nats auth callout: sealed callout is configured but the request carries no server xkey")
	}
	plain, err := e.xkey.Open(payload, serverXKey)
	if err != nil {
		return nil, fmt.Errorf("nats auth callout: open sealed authorization request: %w", err)
	}
	return plain, nil
}

// seal encrypts the response to the connection's one-time server xkey. A
// sealing failure is returned, never downgraded to sending the response in the
// clear: the server is expecting a sealed payload and silently answering
// unsealed would both break the protocol and disclose the verdict channel.
func (e envelope) seal(response []byte, request *jwt.AuthorizationRequestClaims) ([]byte, error) {
	if request.Server.XKey == "" {
		return response, nil
	}
	if e.xkey == nil {
		return nil, fmt.Errorf("nats auth callout: server requested a sealed response but no xkey is configured")
	}
	sealed, err := e.xkey.Seal(response, request.Server.XKey)
	if err != nil {
		return nil, fmt.Errorf("nats auth callout: seal authorization response: %w", err)
	}
	return sealed, nil
}
