// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package natscallout

import (
	"fmt"
	"time"

	"github.com/nats-io/jwt/v2"
	"github.com/nats-io/nkeys"

	messaging "corbie.sh/bus"
)

const (
	// notificationStreamName is the stream owning every notification subject.
	notificationStreamName = messaging.ClientNotifyStreamName

	// Every granted JetStream API subject is the tier's own $JS.API prefix, with no
	// domain in it. A client connects directly to the server that holds its consumer,
	// and a server serves that prefix for local clients; a subject naming a domain is
	// only mapped when it crosses a leafnode or a gateway. A domain-qualified grant
	// would therefore be permitted by the allow list and then answered by nobody,
	// which is worse than a refusal because the request simply times out.

	// infoSubjectFormat is the read-only JetStream discovery request. Clients
	// perform it when they build a JetStream context, and it reveals no message
	// data.
	infoSubjectFormat = "$JS.API.INFO"

	// consumerNextSubjectFormat is the pull request subject; the durable name is
	// part of the subject, which is what scopes one client to one listener.
	consumerNextSubjectFormat = "$JS.API.CONSUMER.MSG.NEXT." + notificationStreamName + ".%s"

	// consumerInfoSubjectFormat is the consumer-info subject for the same durable.
	consumerInfoSubjectFormat = "$JS.API.CONSUMER.INFO." + notificationStreamName + ".%s"

	// ackSubjectFormat carries acknowledgements. The server sets these without a
	// domain, so the grant names none either, for the same reason the API subjects
	// carry none: a domain-qualified form would refuse every acknowledgement and the
	// events would be redelivered until they aged out.
	ackSubjectFormat = "$JS.ACK." + notificationStreamName + ".%s.>"

	// inboxPrefixFormat is the per-listener request-reply prefix. A shared
	// inbox prefix would let one client subscribe to another client's pull
	// replies, so the prefix is derived from the listener.
	inboxPrefixFormat = "_INBOX.%s"
)

// Grant is a verified client identity: exactly one listener belonging to one tenant.
type Grant struct {
	TenantID   string
	ListenerID string
}

// permissionsFor returns the complete permission set granted to a listener's client
// connection. The allow list is exhaustive by construction: NATS denies every subject
// not named here, so a permission added later has to be added deliberately.
func permissionsFor(grant Grant) jwt.Permissions {
	durable := messaging.ClientNotifyDurableName(grant.ListenerID)
	return jwt.Permissions{
		Pub: jwt.Permission{Allow: []string{
			infoSubjectFormat,
			fmt.Sprintf(consumerNextSubjectFormat, durable),
			fmt.Sprintf(consumerInfoSubjectFormat, durable),
			fmt.Sprintf(ackSubjectFormat, durable),
		}},
		Sub: jwt.Permission{Allow: []string{fmt.Sprintf(inboxPrefixFormat, grant.ListenerID) + ".>"}},
	}
}

// userJWT mints the bounded-expiry user JWT that binds one connection to one
// listener's consumer. The account name is the audience: that is what places the
// connection in the client account. No issuer account is set, because a
// configuration-mode server rejects a user JWT that claims a signing-key issuer.
func userJWT(issuer nkeys.KeyPair, subject string, grant Grant, account string, ttl time.Duration, now time.Time) (string, error) {
	if issuer == nil {
		return "", fmt.Errorf("nats auth callout: issuer key is nil")
	}
	if subject == "" {
		return "", fmt.Errorf("nats auth callout: connection subject is empty")
	}
	if account == "" {
		return "", fmt.Errorf("nats auth callout: client account name is empty")
	}
	if ttl <= 0 {
		return "", fmt.Errorf("nats auth callout: jwt lifetime must be positive")
	}

	claims := jwt.NewUserClaims(subject)
	claims.Audience = account
	claims.Name = "corbie-notify-" + grant.ListenerID
	claims.IssuedAt = now.Unix()
	claims.Expires = now.Add(ttl).Unix()
	claims.Permissions = permissionsFor(grant)
	claims.AllowedConnectionTypes = jwt.StringList{"WEBSOCKET"}

	token, err := claims.Encode(issuer)
	if err != nil {
		return "", fmt.Errorf("nats auth callout: encode user jwt for listener %s: %w", grant.ListenerID, err)
	}
	return token, nil
}

// authorizationResponse mints the signed response envelope for one connection.
// The outer audience is the server that asked, so a response cannot be replayed
// against another server, and the subject is the connection's one-time user nkey.
func authorizationResponse(issuer nkeys.KeyPair, request *jwt.AuthorizationRequestClaims, subject, token string, now time.Time) ([]byte, error) {
	if issuer == nil {
		return nil, fmt.Errorf("nats auth callout: issuer key is nil")
	}
	claims := jwt.NewAuthorizationResponseClaims(subject)
	claims.Audience = request.Server.ID
	claims.IssuedAt = now.Unix()
	claims.Jwt = token

	encoded, err := claims.Encode(issuer)
	if err != nil {
		return nil, fmt.Errorf("nats auth callout: encode authorization response: %w", err)
	}
	return []byte(encoded), nil
}

// errorResponse mints a signed refusal. The server logs the message and rejects
// the client, so the text stays generic: it must not report whether the prefix,
// the secret, or the listener setting was the reason.
func errorResponse(issuer nkeys.KeyPair, request *jwt.AuthorizationRequestClaims, subject, reason string, now time.Time) ([]byte, error) {
	claims := jwt.NewAuthorizationResponseClaims(subject)
	claims.Audience = request.Server.ID
	claims.IssuedAt = now.Unix()
	claims.Error = reason

	encoded, err := claims.Encode(issuer)
	if err != nil {
		return nil, fmt.Errorf("nats auth callout: encode error response: %w", err)
	}
	return []byte(encoded), nil
}
