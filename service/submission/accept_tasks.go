// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package submission

import (
	"context"
	"errors"
	"fmt"
	"io"
	netmail "net/mail"
	"os"
	"path/filepath"
	"strings"
	"time"

	"uuid"

	"corbie.sh/accept"
	events "corbie.sh/api/proto/gen/corbie/v1"
	"corbie.sh/egresspool"
	"corbie.sh/store/spool"
)

// messageAcceptor stores a message and publishes its tasks. *accept.Acceptor implements it.
type messageAcceptor interface {
	Accept(ctx context.Context, msg accept.Message, tasks []*accept.Task) (accept.Result, error)
}

// scratchCopy is a transaction's one copy of the message in scratch: the headers every recipient
// shares, then the body (core/docs/design/delivery.md, "The spool"). A recipient's own headers, its
// Message-ID when the message has several recipients, travel in its task.
type scratchCopy struct {
	root      string
	tenantID  uuid.UUID
	messageID uuid.UUID
	path      string
	size      int64
	object    spool.Object
}

// prepareScratchCopy writes the copy of a message for tenantID.
func prepareScratchCopy(root string, tenantID, listenerID uuid.UUID, plan headerPlan, bodyPath string, acceptedAt time.Time) (*scratchCopy, error) {
	if len(plan.headerBlock) == 0 {
		return nil, errors.New("submission header block is empty")
	}
	messageID := uuid.New()
	relativePath := messageScratchRelativePath(tenantID, listenerID, plan.submissionMessageID, messageID.String(), acceptedAt)
	path, size, err := writeRenderedMessageFromFile(root, relativePath, plan.headerBlock, bodyPath)
	if err != nil {
		return nil, err
	}
	return &scratchCopy{root: root, tenantID: tenantID, messageID: messageID, path: path, size: size}, nil
}

// remove deletes the copy from scratch.
func (c *scratchCopy) remove() {
	if c != nil {
		removeScratchFiles([]string{c.path})
	}
}

// accept stores the copy with tasks and publishes them, waiting for every acknowledgement. With no
// tasks it only stores the copy, for an accepted event that links to it.
func (c *scratchCopy) accept(ctx context.Context, acceptor messageAcceptor, acceptedAt time.Time, tasks []*accept.Task) (accept.Result, error) {
	if acceptor == nil {
		return accept.Result{}, errors.New("smtp submission acceptor is nil")
	}
	result, err := acceptor.Accept(ctx, accept.Message{
		TenantID: c.tenantID, MessageID: c.messageID, AcceptedAt: acceptedAt, Path: c.path,
	}, tasks)
	if err != nil {
		return accept.Result{}, err
	}
	c.object = result.Object
	return result, nil
}

// headers reads the copy's headers, with a recipient's own headers before them.
func (c *scratchCopy) headers(recipientHeaders string) (netmail.Header, error) {
	relative, err := filepath.Rel(c.root, c.path)
	if err != nil {
		return nil, fmt.Errorf("submission copy path: %w", err)
	}
	file, err := os.OpenInRoot(c.root, relative)
	if err != nil {
		return nil, fmt.Errorf("open submission copy: %w", err)
	}
	defer func() { _ = file.Close() }()
	msg, err := netmail.ReadMessage(io.MultiReader(strings.NewReader(recipientHeaders), file))
	if err != nil {
		return nil, fmt.Errorf("parse submission copy headers: %w", err)
	}
	return msg.Header, nil
}

// payload is a task's payload naming the copy, until accept points it at the stored object.
func (c *scratchCopy) payload(envelope *events.Envelope) *events.Payload {
	return &events.Payload{SizeBytes: c.size, Envelope: envelope, SpoolKey: c.path}
}

// storedPayload points payload at the stored copy.
func (c *scratchCopy) storedPayload(payload *events.Payload) *events.Payload {
	payload.SpoolKey = c.object.Key
	payload.SizeBytes = c.object.Size
	payload.Sha256 = c.object.SHA256
	return payload
}

// acceptTasks routes the tasks as their terminal action says: a shared or leased pool that accept
// chooses per recipient for DELIVER, the dedicated pool for DELIVER_DEDICATED and a pool-bound
// relay once its lease is verified, and a relay pool accept chooses for any other relay. Every check runs before
// anything is stored, so a refusal publishes nothing.
func (e *egressTaskPublisher) acceptTasks(ctx context.Context, tasks []*events.SmtpEgressTask, delivery *smtpDelivery, streamType, sourceMessageID string) ([]*accept.Task, error) {
	if delivery == nil {
		return nil, errors.New("submission smtp delivery is nil")
	}
	subject, err := e.fixedSubject(ctx, tasks, delivery)
	if err != nil {
		return nil, err
	}
	// A relay no dedicated pool carries goes to a relay pool's agents (core/docs/design/delivery.md,
	// "Smarthost relays").
	if delivery.terminalActionType == events.TerminalActionType_TERMINAL_ACTION_TYPE_SMARTHOST_RELAY {
		streamType = egresspool.StreamTypeRelay
	}
	out := make([]*accept.Task, len(tasks))
	for i, task := range tasks {
		out[i] = &accept.Task{
			Message:  task,
			Channel:  events.MailDeliveryChannel_MAIL_DELIVERY_CHANNEL_SMTP,
			DedupeID: submissionPublishDedupeID(sourceMessageID, task),
			Subject:  subject,
		}
		if subject == "" {
			out[i].Outbound = &accept.Outbound{StreamType: streamType, Recipient: egressTaskRecipient(task), SharedPools: delivery.sharedPools}
		}
	}
	return out, nil
}

// fixedSubject returns the subject every task goes to, or "" when accept chooses a pool for each.
func (e *egressTaskPublisher) fixedSubject(ctx context.Context, tasks []*events.SmtpEgressTask, delivery *smtpDelivery) (string, error) {
	switch delivery.terminalActionType {
	case events.TerminalActionType_TERMINAL_ACTION_TYPE_DELIVER:
		return "", nil
	case events.TerminalActionType_TERMINAL_ACTION_TYPE_DELIVER_DEDICATED:
		return e.dedicatedPoolSubject(ctx, tasks, delivery.poolID)
	case events.TerminalActionType_TERMINAL_ACTION_TYPE_SMARTHOST_RELAY:
		if strings.TrimSpace(delivery.poolID) != "" {
			return e.dedicatedPoolSubject(ctx, tasks, delivery.poolID)
		}
		return "", nil
	default:
		return "", fmt.Errorf("no subject routing for terminal action type %v", delivery.terminalActionType)
	}
}
