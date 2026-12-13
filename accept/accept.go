// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

// Package accept is the shared accept path (core/docs/design/delivery.md, "Accepting a message"):
// choose each outbound task's pool, sign each task, store the message once in the spool, publish
// every task, and wait for all of the acknowledgements. mta, submission, outcomes, and systemmail
// accept through it, so a message is accepted the same way whichever service received or made it.
//
// A caller answers 250 only after Accept returns nil. Every error Accept returns is temporary: the
// message is not accepted, and the sender retries. errors.Is tells the caller why, for its reply:
// spool.ErrFull, ErrStreamFull, or egresspool.ErrLeasedPoolsUnavailable.
//
// The spool object is the message with the headers every recipient shares; each task's header
// block, which its Signer builds, completes it. That is the spool content contract.
package accept

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"uuid"

	"google.golang.org/protobuf/proto"

	corbiev1 "corbie.sh/api/proto/gen/corbie/v1"
	"corbie.sh/bus"
	"corbie.sh/egresspool"
	"corbie.sh/ledger"
	"corbie.sh/mail/mailaddr"
	"corbie.sh/store/objectkey"
	db "corbie.sh/store/postgres/gen"
	"corbie.sh/store/spool"
)

// ErrStreamFull is returned when a task's stream has spent its byte budget and refuses the task.
var ErrStreamFull = errors.New("accept: stream full")

// Spool stores accepted messages. *spool.Spool implements it.
type Spool interface {
	PutFile(ctx context.Context, key, path string) (spool.Object, error)
}

// Signer builds a task's per-recipient header block: the bounce address carrying the feedback
// token, the one-click unsubscribe headers, and the DKIM signature covering them, or ARC and SRS for
// forwarded mail. A block the service already set on the task, such as a Message-ID for this
// recipient alone, stays below what the signer adds and is covered by the signature. It sets the
// block on the task's message, and writes any feedback or SRS reference it needs before it
// returns. It runs before the message is stored.
type Signer interface {
	Sign(ctx context.Context, msg Message, task *Task) error
}

// TaskMessage is a task's bus message. The generated egress tasks implement it.
type TaskMessage interface {
	proto.Message
	GetMetadata() *corbiev1.EgressMetadata
	GetPayload() *corbiev1.Payload
}

// Message is one accepted message.
type Message struct {
	TenantID   uuid.UUID
	MessageID  uuid.UUID
	AcceptedAt time.Time
	// Path is the scratch file holding the message with the headers every recipient shares.
	Path string
}

// Suppression is one recipient suppression the accept path found for a task.
type Suppression struct {
	Cause         corbiev1.SuppressionCause
	Scope         string
	Reason        string
	FeedbackCount uint64
}

// SuppressionReader looks up the tenant's and the global suppressions among
// canonical recipients. The result is keyed by canonical recipient. A global
// suppression takes precedence when both lists contain the same recipient.
type SuppressionReader interface {
	SuppressedRecipients(ctx context.Context, tenantID uuid.UUID, canonicalRecipients []string) (map[string]Suppression, error)
}

// Suppressed is a task the accept path did not publish because its recipient is
// suppressed. TaskID and Recipient let the caller omit the task from the
// acceptance notifications it publishes after Accept returns.
type Suppressed struct {
	TaskID        string
	Recipient     string
	Cause         corbiev1.SuppressionCause
	Scope         string
	Reason        string
	FeedbackCount uint64
}

// Result is a completed acceptance: the stored object and the tasks that were
// suppressed before they were queued.
type Result struct {
	Object     spool.Object
	Suppressed []Suppressed
}

// Task is one task to publish for a message.
type Task struct {
	// Message is the task. Accept sets its payload's spool key, size, and digest.
	Message TaskMessage
	// Channel is the delivery channel the ledger records the task under.
	Channel corbiev1.MailDeliveryChannel
	// Outbound, when set, sends the task to a pool Accept chooses. Otherwise the task goes to
	// Subject.
	Outbound *Outbound
	Subject  string
	// DedupeID is the task's deterministic JetStream message ID, so a retried acceptance stores
	// each task once.
	DedupeID string
}

// Outbound describes an outbound SMTP task for pool choice.
type Outbound struct {
	StreamType string
	Recipient  string
	// SharedPools sends the task from a shared pool even when the workspace leases pools for the
	// stream type (corbie.deliver:shared()). Otherwise leased pools come first.
	SharedPools bool
}

// Acceptor accepts messages. It is safe for concurrent use.
type Acceptor struct {
	source      string
	spool       Spool
	pub         bus.Publisher
	pools       egresspool.Pools
	signer      Signer
	suppression SuppressionReader
}

// New returns an Acceptor for the named source service, which the ledger records.
func New(source string, s Spool, pub bus.Publisher, pools egresspool.Pools, signer Signer, suppression SuppressionReader) (*Acceptor, error) {
	if strings.TrimSpace(source) == "" || s == nil || pub == nil || pools == nil || signer == nil || suppression == nil {
		return nil, errors.New("accept: source, spool, publisher, pools, signer, and suppression reader are required")
	}
	return &Acceptor{
		source: source, spool: s, pub: pub, pools: pools, signer: signer, suppression: suppression,
	}, nil
}

// Accept accepts msg with its tasks, and returns the stored object and the tasks it suppressed.
func (a *Acceptor) Accept(ctx context.Context, msg Message, tasks []*Task) (Result, error) {
	prepared, err := a.Prepare(ctx, msg, tasks)
	if err != nil {
		return Result{}, err
	}
	if err := a.Publish(ctx, prepared); err != nil {
		return Result{}, err
	}
	return Result{Object: prepared.Object, Suppressed: prepared.Suppressed()}, nil
}

// Prepared is a message accepted up to publication: every task routed and signed, and the message
// stored. A caller that must record its tasks durably before publishing them, such as an outbox,
// stores each task with its subject and publishes later; otherwise it calls Publish.
type Prepared struct {
	// Object is the stored message.
	Object     spool.Object
	tasks      []*Task
	built      []TaskMessage
	subjects   []string
	acceptedAt time.Time
	suppressed []suppressedTask
}

// suppressedTask is a task removed before publication because its recipient is suppressed.
type suppressedTask struct {
	built       TaskMessage
	channel     corbiev1.MailDeliveryChannel
	recipient   string
	suppression Suppression
}

// Subject returns the subject task i is published to.
func (p *Prepared) Subject(i int) string {
	return p.subjects[i]
}

// Suppressed returns the tasks the acceptance suppressed before they were queued.
func (p *Prepared) Suppressed() []Suppressed {
	out := make([]Suppressed, len(p.suppressed))
	for i, s := range p.suppressed {
		out[i] = Suppressed{
			TaskID: s.built.GetMetadata().GetTaskId(), Recipient: s.recipient,
			Cause: s.suppression.Cause, Scope: s.suppression.Scope,
			Reason: s.suppression.Reason, FeedbackCount: s.suppression.FeedbackCount,
		}
	}
	return out
}

// Prepare routes and signs msg's tasks and stores msg, without publishing anything.
func (a *Acceptor) Prepare(ctx context.Context, msg Message, tasks []*Task) (*Prepared, error) {
	if err := validate(msg, tasks); err != nil {
		return nil, err
	}
	kept, suppressed, err := a.splitSuppressed(ctx, msg.TenantID, tasks)
	if err != nil {
		return nil, err
	}
	subjects, err := a.subjects(ctx, msg.TenantID, kept)
	if err != nil {
		return nil, err
	}
	// The ledger records each task as its service built it: signing rewrites the reverse path to a
	// bounce or SRS address, which is not the sender the workspace sees.
	built := make([]TaskMessage, len(kept))
	for i, task := range kept {
		built[i] = proto.CloneOf(task.Message)
		if err := a.signer.Sign(ctx, msg, task); err != nil {
			return nil, fmt.Errorf("accept: sign: %w", err)
		}
	}
	suppressedBuilt := make([]TaskMessage, len(suppressed))
	for i, candidate := range suppressed {
		suppressedBuilt[i] = proto.CloneOf(candidate.task.Message)
	}
	key := objectkey.SpoolKey(msg.TenantID, msg.AcceptedAt, msg.MessageID)
	object, err := a.spool.PutFile(ctx, key, msg.Path)
	if err != nil {
		return nil, fmt.Errorf("accept: store: %w", err)
	}
	for i, task := range kept {
		for _, payload := range []*corbiev1.Payload{task.Message.GetPayload(), built[i].GetPayload()} {
			payload.SpoolKey = object.Key
			payload.SizeBytes = object.Size
			payload.Sha256 = object.SHA256
		}
	}
	for _, task := range suppressedBuilt {
		payload := task.GetPayload()
		payload.SpoolKey = object.Key
		payload.SizeBytes = object.Size
		payload.Sha256 = object.SHA256
	}
	preparedSuppressed := make([]suppressedTask, len(suppressed))
	for i, candidate := range suppressed {
		preparedSuppressed[i] = suppressedTask{
			built: suppressedBuilt[i], channel: candidate.task.Channel,
			recipient: candidate.recipient, suppression: candidate.suppression,
		}
	}
	return &Prepared{
		Object: object, tasks: kept, built: built, subjects: subjects,
		acceptedAt: msg.AcceptedAt, suppressed: preparedSuppressed,
	}, nil
}

// Publish publishes a prepared message's tasks and waits for every acknowledgement.
func (a *Acceptor) Publish(ctx context.Context, prepared *Prepared) error {
	if err := a.publish(ctx, prepared.tasks, prepared.built, prepared.subjects); err != nil {
		return err
	}
	return a.publishSuppressed(ctx, prepared)
}

// suppressedCandidate is one task that must not be published because its recipient is suppressed.
type suppressedCandidate struct {
	task        *Task
	recipient   string
	suppression Suppression
}

// splitSuppressed looks up every eligible recipient in one batch and separates the tasks whose
// recipient is suppressed. A lookup failure is temporary: the caller answers 451 and retries.
func (a *Acceptor) splitSuppressed(ctx context.Context, tenantID uuid.UUID, tasks []*Task) ([]*Task, []suppressedCandidate, error) {
	candidates := make(map[int]struct {
		canonical string
		recipient string
	})
	canonicalSet := make(map[string]struct{})
	for i, task := range tasks {
		if !suppressionEligible(task) {
			continue
		}
		canonical, recipient, err := suppressionRecipient(task)
		if err != nil {
			return nil, nil, fmt.Errorf("accept: task %d: %w", i, err)
		}
		candidates[i] = struct {
			canonical string
			recipient string
		}{canonical: canonical, recipient: recipient}
		canonicalSet[canonical] = struct{}{}
	}
	if len(candidates) == 0 {
		return tasks, nil, nil
	}
	canonicalRecipients := make([]string, 0, len(canonicalSet))
	for canonical := range canonicalSet {
		canonicalRecipients = append(canonicalRecipients, canonical)
	}
	found, err := a.suppression.SuppressedRecipients(ctx, tenantID, canonicalRecipients)
	if err != nil {
		return nil, nil, fmt.Errorf("accept: suppression lookup: %w", err)
	}
	if len(found) == 0 {
		return tasks, nil, nil
	}
	kept := make([]*Task, 0, len(tasks))
	suppressed := make([]suppressedCandidate, 0)
	for i, task := range tasks {
		candidate, ok := candidates[i]
		if !ok {
			kept = append(kept, task)
			continue
		}
		suppression, ok := found[candidate.canonical]
		if !ok {
			kept = append(kept, task)
			continue
		}
		suppressed = append(suppressed, suppressedCandidate{
			task: task, recipient: candidate.recipient, suppression: suppression,
		})
	}
	return kept, suppressed, nil
}

// suppressionEligible reports whether a task's recipient is subject to suppression. Archive tasks
// have no recipient, and protocol-generated mail returned to a sender is never suppressed.
func suppressionEligible(task *Task) bool {
	if task.Channel != corbiev1.MailDeliveryChannel_MAIL_DELIVERY_CHANNEL_SMTP {
		return false
	}
	metadata := task.Message.GetMetadata()
	if metadata == nil {
		return false
	}
	if len(task.Message.GetPayload().GetEnvelope().GetRcptTo()) != 1 {
		return false
	}
	action := metadata.GetRoutingDecision().GetTerminalAction()
	return action != corbiev1.TerminalActionType_TERMINAL_ACTION_TYPE_SRS_RETURN &&
		action != corbiev1.TerminalActionType_TERMINAL_ACTION_TYPE_LOCAL_DSN
}

// suppressionRecipient returns a task's recipient as shown and as the canonical lookup key.
func suppressionRecipient(task *Task) (string, string, error) {
	recipients := task.Message.GetPayload().GetEnvelope().GetRcptTo()
	if len(recipients) != 1 {
		return "", "", fmt.Errorf("task has %d recipients, want 1", len(recipients))
	}
	recipient := strings.TrimSpace(recipients[0].GetAddress())
	mailbox, err := mailaddr.ParseEnvelope(recipient)
	if err != nil {
		return "", "", fmt.Errorf("parse recipient %q: %w", recipient, err)
	}
	canonical := mailaddr.CanonicalString(mailbox)
	if canonical == "" {
		return "", "", fmt.Errorf("recipient %q has no canonical form", recipient)
	}
	return canonical, recipient, nil
}

// publishSuppressed records a suppressed task as created and then suppressed. The created fact
// carries no usage units, so the task never counts as outbound usage.
func (a *Acceptor) publishSuppressed(ctx context.Context, prepared *Prepared) error {
	for _, task := range prepared.suppressed {
		messageRef := task.built.GetMetadata().GetMessageRef()
		if err := ledger.PublishSuppressedTaskCreated(ctx, a.pub, task.channel, a.source, task.built, messageRef); err != nil {
			return fmt.Errorf("accept: publish suppressed task-created event: %w", err)
		}
		event, err := ledger.ExecutionEvent(ledger.ExecutionInput{
			Channel:                  task.channel,
			EventType:                corbiev1.MailEventType_MAIL_EVENT_TYPE_EGRESS_DELIVERY_SUPPRESSED,
			SourceService:            a.source,
			Task:                     task.built,
			Attempt:                  1,
			SuppressionScope:         task.suppression.Scope,
			SuppressionReason:        task.suppression.Reason,
			SuppressionFeedbackCount: task.suppression.FeedbackCount,
			OccurredAt:               prepared.acceptedAt,
		})
		if err != nil {
			return fmt.Errorf("accept: build suppressed event: %w", err)
		}
		if err := ledger.PublishEvent(ctx, a.pub, event); err != nil {
			return fmt.Errorf("accept: publish suppressed event: %w", err)
		}
	}
	return nil
}

func validate(msg Message, tasks []*Task) error {
	switch {
	case msg.TenantID == uuid.Nil() || msg.MessageID == uuid.Nil() || msg.AcceptedAt.IsZero():
		return errors.New("accept: a message needs its tenant, message ID, and acceptance time")
	case msg.Path == "":
		return errors.New("accept: a message needs its scratch file")
	}
	for i, task := range tasks {
		switch {
		case task == nil || task.Message == nil || task.Message.GetPayload() == nil:
			return fmt.Errorf("accept: task %d has no message or payload", i)
		case task.DedupeID == "":
			return fmt.Errorf("accept: task %d has no dedupe ID", i)
		case (task.Outbound == nil) == (task.Subject == ""):
			return fmt.Errorf("accept: task %d needs exactly one of an outbound target and a subject", i)
		case task.Message.GetMetadata().GetTenantId() != msg.TenantID.String():
			return fmt.Errorf("accept: task %d belongs to another tenant", i)
		}
	}
	return nil
}

// subjects resolves every task's subject before anything is stored or published, so a message
// that cannot go anywhere stores and publishes nothing.
func (a *Acceptor) subjects(ctx context.Context, tenantID uuid.UUID, tasks []*Task) ([]string, error) {
	subjects := make([]string, len(tasks))
	for i, task := range tasks {
		if task.Outbound == nil {
			subjects[i] = task.Subject
			continue
		}
		pool, err := a.choosePool(ctx, tenantID, task.Outbound)
		if err != nil {
			return nil, fmt.Errorf("accept: choose pool: %w", err)
		}
		subjects[i] = bus.SMTPEgressSubjectPrefix + pool.ID.String()
	}
	return subjects, nil
}

func (a *Acceptor) choosePool(ctx context.Context, tenantID uuid.UUID, outbound *Outbound) (db.IpPool, error) {
	if outbound.SharedPools {
		return egresspool.ChooseShared(ctx, a.pools, outbound.StreamType, outbound.Recipient)
	}
	return egresspool.Choose(ctx, a.pools, tenantID, outbound.StreamType, outbound.Recipient)
}

// publish publishes every task, each followed by its task-created ledger fact recorded from the
// task as built, and waits for all of them.
func (a *Acceptor) publish(ctx context.Context, tasks []*Task, built []TaskMessage, subjects []string) error {
	return bus.PublishConcurrently(ctx, len(tasks), func(ctx context.Context, i int) error {
		task := tasks[i]
		// A dedupe conflict is a peer storing the identical task, so the task is queued either way.
		err := a.pub.Publish(ctx, subjects[i], task.Message, bus.WithMessageID(task.DedupeID))
		if err != nil && !bus.IsDuplicateMessageConflict(err) {
			if isStreamFull(err) {
				return fmt.Errorf("%w: publish to %s: %w", ErrStreamFull, subjects[i], err)
			}
			return fmt.Errorf("accept: publish to %s: %w", subjects[i], err)
		}
		messageRef := built[i].GetMetadata().GetMessageRef()
		if err := ledger.PublishTaskCreated(ctx, a.pub, task.Channel, a.source, built[i], messageRef); err != nil {
			return fmt.Errorf("accept: publish task-created event: %w", err)
		}
		return nil
	})
}

// isStreamFull reports whether a publish failed because a DiscardNew stream reached its byte or
// message budget. JetStream reports it only in the error text.
func isStreamFull(err error) bool {
	text := err.Error()
	return strings.Contains(text, "maximum bytes exceeded") || strings.Contains(text, "maximum messages exceeded")
}
