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

	"github.com/google/uuid"
	"google.golang.org/protobuf/proto"

	corbiev1 "corbie.sh/api/proto/gen/corbie/v1"
	"corbie.sh/bus"
	"corbie.sh/egresspool"
	"corbie.sh/ledger"
	"corbie.sh/store/objectkey"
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
}

// Acceptor accepts messages. It is safe for concurrent use.
type Acceptor struct {
	source string
	spool  Spool
	pub    bus.Publisher
	pools  egresspool.Pools
	signer Signer
}

// New returns an Acceptor for the named source service, which the ledger records.
func New(source string, s Spool, pub bus.Publisher, pools egresspool.Pools, signer Signer) (*Acceptor, error) {
	if strings.TrimSpace(source) == "" || s == nil || pub == nil || pools == nil || signer == nil {
		return nil, errors.New("accept: source, spool, publisher, pools, and signer are required")
	}
	return &Acceptor{source: source, spool: s, pub: pub, pools: pools, signer: signer}, nil
}

// Accept accepts msg with its tasks, and returns the stored object.
func (a *Acceptor) Accept(ctx context.Context, msg Message, tasks []*Task) (spool.Object, error) {
	prepared, err := a.Prepare(ctx, msg, tasks)
	if err != nil {
		return spool.Object{}, err
	}
	if err := a.Publish(ctx, prepared); err != nil {
		return spool.Object{}, err
	}
	return prepared.Object, nil
}

// Prepared is a message accepted up to publication: every task routed and signed, and the message
// stored. A caller that must record its tasks durably before publishing them, such as an outbox,
// stores each task with its subject and publishes later; otherwise it calls Publish.
type Prepared struct {
	// Object is the stored message.
	Object   spool.Object
	tasks    []*Task
	built    []TaskMessage
	subjects []string
}

// Subject returns the subject task i is published to.
func (p *Prepared) Subject(i int) string {
	return p.subjects[i]
}

// Prepare routes and signs msg's tasks and stores msg, without publishing anything.
func (a *Acceptor) Prepare(ctx context.Context, msg Message, tasks []*Task) (*Prepared, error) {
	if err := validate(msg, tasks); err != nil {
		return nil, err
	}
	subjects, err := a.subjects(ctx, msg.TenantID, tasks)
	if err != nil {
		return nil, err
	}
	// The ledger records each task as its service built it: signing rewrites the reverse path to a
	// bounce or SRS address, which is not the sender the workspace sees.
	built := make([]TaskMessage, len(tasks))
	for i, task := range tasks {
		built[i] = proto.CloneOf(task.Message)
		if err := a.signer.Sign(ctx, msg, task); err != nil {
			return nil, fmt.Errorf("accept: sign: %w", err)
		}
	}
	key := objectkey.SpoolKey(msg.TenantID, msg.AcceptedAt, msg.MessageID)
	object, err := a.spool.PutFile(ctx, key, msg.Path)
	if err != nil {
		return nil, fmt.Errorf("accept: store: %w", err)
	}
	for i, task := range tasks {
		for _, payload := range []*corbiev1.Payload{task.Message.GetPayload(), built[i].GetPayload()} {
			payload.SpoolKey = object.Key
			payload.SizeBytes = object.Size
			payload.Sha256 = object.SHA256
		}
	}
	return &Prepared{Object: object, tasks: tasks, built: built, subjects: subjects}, nil
}

// Publish publishes a prepared message's tasks and waits for every acknowledgement.
func (a *Acceptor) Publish(ctx context.Context, prepared *Prepared) error {
	return a.publish(ctx, prepared.tasks, prepared.built, prepared.subjects)
}

func validate(msg Message, tasks []*Task) error {
	switch {
	case msg.TenantID == uuid.Nil || msg.MessageID == uuid.Nil || msg.AcceptedAt.IsZero():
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
		pool, err := egresspool.Choose(ctx, a.pools, tenantID, task.Outbound.StreamType, task.Outbound.Recipient)
		if err != nil {
			return nil, fmt.Errorf("accept: choose pool: %w", err)
		}
		subjects[i] = bus.SMTPEgressSubjectPrefix + pool.ID.String()
	}
	return subjects, nil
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
