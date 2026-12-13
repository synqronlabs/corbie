// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package edge

import (
	"context"
	"errors"
	"fmt"
	"time"

	"uuid"

	"github.com/nats-io/nats.go"
	"google.golang.org/protobuf/proto"

	events "corbie.sh/api/proto/gen/corbie/v1"
	"corbie.sh/bus"
	"corbie.sh/delivery/relaygrant"
	"corbie.sh/delivery/smtp"
)

// relayFetchTimeout bounds one credential fetch. The control plane bounds its answer to less.
const relayFetchTimeout = 15 * time.Second

// Requester sends a core request and waits for its answer. *nats.Conn implements it.
type Requester interface {
	RequestWithContext(ctx context.Context, subject string, data []byte) (*nats.Msg, error)
}

// RelayCredentials resolves a relay task's smarthost by asking the control plane for it with the
// task's grant, for one delivery (core/docs/design/delivery.md, "Smarthost relays"). It keeps
// nothing it is given.
type RelayCredentials struct {
	requester Requester
	subject   string
}

// NewRelayCredentials returns the resolver of the agent agentID, which asks on its own subject.
func NewRelayCredentials(requester Requester, agentID uuid.UUID) *RelayCredentials {
	return &RelayCredentials{requester: requester, subject: bus.RelayCredentialsSubject(agentID)}
}

// Resolve fetches the task's smarthost. A relay the workspace turned off is smtp.ErrRelayInactive,
// which fails the task; any other refusal, and a fetch with no answer, is
// smtp.ErrSmarthostUnavailable, which defers it.
func (c *RelayCredentials) Resolve(ctx context.Context, task *events.SmtpEgressTask, source smtp.DeliverySource) (smtp.Smarthost, error) {
	grant := task.GetDeliveryTarget().GetSmarthostRelay().GetGrant()
	if grant == nil {
		return smtp.Smarthost{}, errors.New("edge: the relay task carries no grant")
	}
	data, err := proto.Marshal(&events.RelayCredentialRequest{Grant: grant, PoolId: source.PoolID})
	if err != nil {
		return smtp.Smarthost{}, fmt.Errorf("edge: encode relay credential request: %w", err)
	}
	ctx, cancel := context.WithTimeout(ctx, relayFetchTimeout)
	defer cancel()
	msg, err := c.requester.RequestWithContext(ctx, c.subject, data)
	if err != nil {
		return smtp.Smarthost{}, fmt.Errorf("%w: fetch relay credentials: %w", smtp.ErrSmarthostUnavailable, err)
	}
	var resp events.RelayCredentialResponse
	if err := proto.Unmarshal(msg.Data, &resp); err != nil {
		return smtp.Smarthost{}, fmt.Errorf("%w: decode relay credentials: %w", smtp.ErrSmarthostUnavailable, err)
	}
	switch resp.GetRefusal() {
	case "":
		return smtp.Smarthost{Host: resp.GetHost(), Port: int(resp.GetPort()), Username: resp.GetUsername(), Password: resp.GetPassword()}, nil
	case relaygrant.RefusalRelayInactive:
		return smtp.Smarthost{}, smtp.ErrRelayInactive
	default:
		return smtp.Smarthost{}, fmt.Errorf("%w: relay credentials refused: %s", smtp.ErrSmarthostUnavailable, resp.GetRefusal())
	}
}
