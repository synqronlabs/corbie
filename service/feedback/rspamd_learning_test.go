// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package feedback

import (
	"context"
	"testing"

	"uuid"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"corbie.sh/rspamd"
)

func TestRspamdLearningBridgeLearnsSpamAndHamWithTenantListenerCorpus(t *testing.T) {
	tenantID := uuid.New()
	listenerID := uuid.New()

	for _, tt := range []struct {
		name        string
		disposition LearningDisposition
		action      rspamd.LearnAction
	}{
		{name: "spam", disposition: LearningDispositionSpam, action: rspamd.LearnSpam},
		{name: "ham", disposition: LearningDispositionHam, action: rspamd.LearnHam},
	} {
		t.Run(tt.name, func(t *testing.T) {
			learner := &recordingRspamdLearner{}
			bridge := NewRspamdLearningBridge(learner)

			raw := []byte("Subject: learn\r\n\r\nbody\r\n")
			err := bridge.Learn(context.Background(), LearningInput{
				TenantID:    tenantID,
				ListenerID:  listenerID,
				Disposition: tt.disposition,
				RawMIME:     raw,
			})
			require.NoError(t, err)

			require.Len(t, learner.calls, 1)
			assert.Equal(t, raw, learner.calls[0].rawMIME)
			assert.Equal(t, tt.action, learner.calls[0].action)
			assert.Equal(t, tenantID.String()+":"+listenerID.String(), learner.calls[0].user)
		})
	}
}

func TestRspamdLearningBridgeValidatesInput(t *testing.T) {
	tenantID := uuid.New()
	listenerID := uuid.New()

	tests := []struct {
		name  string
		input LearningInput
		want  string
	}{
		{name: "missing tenant", input: LearningInput{ListenerID: listenerID, Disposition: LearningDispositionSpam, RawMIME: []byte("x")}, want: "tenant_id is required"},
		{name: "missing listener", input: LearningInput{TenantID: tenantID, Disposition: LearningDispositionSpam, RawMIME: []byte("x")}, want: "listener_id is required"},
		{name: "missing raw mime", input: LearningInput{TenantID: tenantID, ListenerID: listenerID, Disposition: LearningDispositionSpam}, want: "raw MIME must not be empty"},
		{name: "bad disposition", input: LearningInput{TenantID: tenantID, ListenerID: listenerID, Disposition: "phish", RawMIME: []byte("x")}, want: "disposition must be spam or ham"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := NewRspamdLearningBridge(&recordingRspamdLearner{}).Learn(context.Background(), tt.input)
			require.Error(t, err)
			assert.Contains(t, err.Error(), tt.want)
		})
	}
}

func TestLearningCorpusUserRequiresTenantAndListener(t *testing.T) {
	tenantID := uuid.New()
	listenerID := uuid.New()

	assert.Equal(t, tenantID.String()+":"+listenerID.String(), LearningCorpusUser(tenantID, listenerID))
	assert.Empty(t, LearningCorpusUser(uuid.Nil(), listenerID))
	assert.Empty(t, LearningCorpusUser(tenantID, uuid.Nil()))
}

type recordingRspamdLearner struct {
	calls []recordedRspamdLearnCall
	err   error
}

type recordedRspamdLearnCall struct {
	rawMIME []byte
	action  rspamd.LearnAction
	user    string
}

func (l *recordingRspamdLearner) Learn(_ context.Context, rawMIME []byte, action rspamd.LearnAction, user string) error {
	l.calls = append(l.calls, recordedRspamdLearnCall{
		rawMIME: append([]byte(nil), rawMIME...),
		action:  action,
		user:    user,
	})
	return l.err
}
