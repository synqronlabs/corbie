// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package smtp

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"uuid"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	ravenmail "github.com/synqronlabs/raven/mail"

	events "corbie.sh/api/proto/gen/corbie/v1"
)

func TestRavenEnvelopeMapsExtensionsAndRecomputesDeliverBy(t *testing.T) {
	accepted := time.Date(2026, 5, 23, 12, 0, 0, 0, time.UTC)
	task := validTask(t, accepted)

	envelope, err := RavenEnvelope(task, accepted.Add(5*time.Minute), 1234)
	require.NoError(t, err)

	assert.Equal(t, ravenmail.BodyType8BitMIME, envelope.BodyType)
	assert.True(t, envelope.SMTPUTF8)
	assert.True(t, envelope.RequireTLS)
	assert.EqualValues(t, 600, envelope.DeliveryBy.Seconds)
	assert.Equal(t, ravenmail.DeliveryByModeReturn, envelope.DeliveryBy.Mode)
	assert.Equal(t, "FULL", envelope.DSNParams.RET)
	require.Len(t, envelope.To, 1)
	require.NotNil(t, envelope.To[0].DSNParams)
	assert.Equal(t, []string{"FAILURE", "DELAY"}, envelope.To[0].DSNParams.Notify)
	assert.Equal(t, "rfc822;old@example.net", envelope.To[0].DSNParams.ORcpt)
	assert.EqualValues(t, 1234, envelope.Size)
}

func TestValidateSpoolFileRejectsSizeMismatch(t *testing.T) {
	accepted := time.Now().UTC()
	task := validTask(t, accepted)
	path := filepath.Join(t.TempDir(), "message.eml")
	require.NoError(t, os.WriteFile(path, []byte("Subject: x\r\n\r\nbody\r\n"), 0o600))
	task.Payload.SpoolKey = path
	task.Payload.SizeBytes = 999

	err := ValidateSpoolFile(task)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "size mismatch")
}

func validTask(t *testing.T, accepted time.Time) *events.SmtpEgressTask {
	t.Helper()
	return &events.SmtpEgressTask{
		Metadata: &events.EgressMetadata{
			TaskId:        uuid.New().String(),
			TenantId:      uuid.New().String(),
			ListenerId:    uuid.New().String(),
			AcceptedAtUtc: accepted.Unix(),
		},
		Payload: &events.Payload{
			SizeBytes: 1,
			SpoolKey:  "/tmp/message.eml",
			Envelope: &events.Envelope{
				MailFrom:         "sender@example.com",
				RcptTo:           []*events.Recipient{{Address: "rcpt@example.net", DsnNotify: []events.DsnNotify{events.DsnNotify_DSN_NOTIFY_FAILURE, events.DsnNotify_DSN_NOTIFY_DELAY}, DsnOrcpt: "rfc822;old@example.net"}},
				BodyType:         events.BodyType_BODY_TYPE_8BITMIME,
				RequiresSmtputf8: true,
				RequireTls:       true,
				Dsn:              &events.DsnParameters{Ret: events.DsnRet_DSN_RET_FULL, Envid: "env-1"},
				DeliveryBy:       &events.DeliveryBy{Seconds: 900, Mode: events.DeliveryByMode_DELIVERY_BY_MODE_RETURN, Trace: true},
			},
		},
		DeliveryTarget: &events.SmtpDeliveryTarget{Target: &events.SmtpDeliveryTarget_DirectMx{DirectMx: &events.DirectMxDelivery{}}},
		SigningPolicy:  events.SmtpSigningPolicy_SMTP_SIGNING_POLICY_PASSTHROUGH,
	}
}
