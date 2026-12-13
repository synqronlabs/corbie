// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package edge

import (
	"context"
	"testing"

	"uuid"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"

	events "corbie.sh/api/proto/gen/corbie/v1"
	"corbie.sh/bus"
	"corbie.sh/delivery/relaygrant"
	"corbie.sh/delivery/smtp"
)

type recordedRequester struct {
	subject string
	request events.RelayCredentialRequest
	answer  *events.RelayCredentialResponse
	err     error
}

func (r *recordedRequester) RequestWithContext(_ context.Context, subject string, data []byte) (*nats.Msg, error) {
	r.subject = subject
	if err := proto.Unmarshal(data, &r.request); err != nil {
		return nil, err
	}
	if r.err != nil {
		return nil, r.err
	}
	answer, err := proto.Marshal(r.answer)
	return &nats.Msg{Data: answer}, err
}

func relayTaskWithGrant() *events.SmtpEgressTask {
	return &events.SmtpEgressTask{DeliveryTarget: &events.SmtpDeliveryTarget{Target: &events.SmtpDeliveryTarget_SmarthostRelay{
		SmarthostRelay: &events.SmarthostRelayDelivery{RelayRef: "relay-primary", Grant: &events.SignedRelayGrant{Grant: []byte("grant"), Kid: "g1", Mac: []byte("mac")}},
	}}}
}

func TestRelayCredentialsAskWithTheGrantAndThePool(t *testing.T) {
	agentID := uuid.New()
	requester := &recordedRequester{answer: &events.RelayCredentialResponse{Host: "smtp.relay.example", Port: 587, Username: "user", Password: "pass"}}

	got, err := NewRelayCredentials(requester, agentID).Resolve(t.Context(), relayTaskWithGrant(), smtp.DeliverySource{PoolID: "pool-1"})

	require.NoError(t, err)
	assert.Equal(t, smtp.Smarthost{Host: "smtp.relay.example", Port: 587, Username: "user", Password: "pass"}, got)
	assert.Equal(t, bus.RelayCredentialsSubject(agentID), requester.subject, "an agent asks on its own subject")
	assert.Equal(t, "pool-1", requester.request.GetPoolId())
	assert.Equal(t, []byte("grant"), requester.request.GetGrant().GetGrant())
}

func TestRelayCredentialsFailOnlyAnInactiveRelay(t *testing.T) {
	for refusal, want := range map[string]error{
		relaygrant.RefusalRelayInactive: smtp.ErrRelayInactive,
		relaygrant.RefusalNotAuthorized: smtp.ErrSmarthostUnavailable,
		relaygrant.RefusalInvalidGrant:  smtp.ErrSmarthostUnavailable,
		relaygrant.RefusalUnavailable:   smtp.ErrSmarthostUnavailable,
	} {
		t.Run(refusal, func(t *testing.T) {
			requester := &recordedRequester{answer: &events.RelayCredentialResponse{Refusal: refusal}}
			_, err := NewRelayCredentials(requester, uuid.New()).Resolve(t.Context(), relayTaskWithGrant(), smtp.DeliverySource{})
			require.ErrorIs(t, err, want)
		})
	}
}

func TestRelayCredentialsDeferWhenNoOneAnswers(t *testing.T) {
	requester := &recordedRequester{err: nats.ErrNoResponders}
	_, err := NewRelayCredentials(requester, uuid.New()).Resolve(t.Context(), relayTaskWithGrant(), smtp.DeliverySource{})
	require.ErrorIs(t, err, smtp.ErrSmarthostUnavailable)
}

func TestRelayCredentialsRefuseATaskWithoutAGrant(t *testing.T) {
	task := relayTaskWithGrant()
	task.GetDeliveryTarget().GetSmarthostRelay().Grant = nil
	_, err := NewRelayCredentials(&recordedRequester{}, uuid.New()).Resolve(t.Context(), task, smtp.DeliverySource{})
	require.Error(t, err)
	assert.NotErrorIs(t, err, smtp.ErrSmarthostUnavailable, "a task without a grant never gets one")
}
