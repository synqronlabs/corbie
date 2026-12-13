// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package feedback

import (
	"context"
	"fmt"

	"uuid"

	"corbie.sh/rspamd"
)

// LearningDisposition identifies how a tenant-submitted message should be
// taught to Rspamd.
type LearningDisposition string

// Learning dispositions taught to the per-listener Rspamd corpus.
const (
	LearningDispositionSpam LearningDisposition = "spam"
	LearningDispositionHam  LearningDisposition = "ham"
)

// LearningInput is the minimum verified context needed to train a per-listener
// Rspamd corpus.
type LearningInput struct {
	TenantID    uuid.UUID
	ListenerID  uuid.UUID
	Disposition LearningDisposition
	RawMIME     []byte
}

type rspamdLearner interface {
	Learn(context.Context, []byte, rspamd.LearnAction, string) error
}

// RspamdLearningBridge converts Corbie feedback-service learning requests
// into Rspamd controller calls.
type RspamdLearningBridge struct {
	client rspamdLearner
}

// NewRspamdLearningBridge wraps an Rspamd learner for feedback-service use.
// A nil client yields nil so callers can disable learning.
func NewRspamdLearningBridge(client rspamdLearner) *RspamdLearningBridge {
	if client == nil {
		return nil
	}
	return &RspamdLearningBridge{client: client}
}

// Learn trains the tenant listener corpus with a verified message,
// validating identity and content before delegating to Rspamd.
func (b *RspamdLearningBridge) Learn(ctx context.Context, input LearningInput) error {
	if b == nil || b.client == nil {
		return fmt.Errorf("rspamd learning bridge is not configured")
	}
	if input.TenantID == uuid.Nil() {
		return fmt.Errorf("learning tenant_id is required")
	}
	if input.ListenerID == uuid.Nil() {
		return fmt.Errorf("learning listener_id is required")
	}
	if len(input.RawMIME) == 0 {
		return fmt.Errorf("learning raw MIME must not be empty")
	}
	action, err := learningAction(input.Disposition)
	if err != nil {
		return err
	}
	return b.client.Learn(ctx, input.RawMIME, action, LearningCorpusUser(input.TenantID, input.ListenerID))
}

// LearningCorpusUser derives the per-listener Rspamd corpus name from tenant
// and listener IDs. Missing IDs yield empty for upstream rejection.
func LearningCorpusUser(tenantID, listenerID uuid.UUID) string {
	if tenantID == uuid.Nil() || listenerID == uuid.Nil() {
		return ""
	}
	return tenantID.String() + ":" + listenerID.String()
}

func learningAction(disposition LearningDisposition) (rspamd.LearnAction, error) {
	switch disposition {
	case LearningDispositionSpam:
		return rspamd.LearnSpam, nil
	case LearningDispositionHam:
		return rspamd.LearnHam, nil
	default:
		return 0, fmt.Errorf("learning disposition must be spam or ham")
	}
}
