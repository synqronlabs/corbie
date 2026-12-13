// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package mta

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	netmail "net/mail"
	"os"
	"path/filepath"
	"time"

	"uuid"

	"corbie.sh/accept"
	"corbie.sh/routing/actionvalidation"
	"corbie.sh/store/spool"
)

// scratchCopies are the copies of one transaction's message that its recipient contexts emit,
// prepared in scratch before they are accepted. Contexts whose copies are byte-identical share one
// (core/docs/design/delivery.md, "Accepting a message"): the copy is the source message with a
// prepended header block and a routing script's header edits, so the source, the prefix, and the
// edits identify it, together with the workspace it is stored for.
type scratchCopies struct {
	root       string
	sessionID  string
	acceptedAt time.Time
	byKey      map[[sha256.Size]byte]*scratchCopy
	// capacity counts the copies' bytes against the pod's scratch volume.
	capacity *accept.Capacity
	// order is the order the copies were prepared in, which is the order they are accepted in.
	order []*scratchCopy
}

// scratchCopy is one prepared copy and, once accepted, the object it is stored as.
type scratchCopy struct {
	tenantID  uuid.UUID
	messageID uuid.UUID
	path      string
	size      int64
	object    spool.Object
	discarded bool
	// linked marks a copy an accepted event links to, which is stored even when no task carries it.
	linked bool
}

func newScratchCopies(root, sessionID string, acceptedAt time.Time) *scratchCopies {
	return &scratchCopies{
		root:       root,
		sessionID:  sessionID,
		acceptedAt: acceptedAt,
		byKey:      make(map[[sha256.Size]byte]*scratchCopy),
	}
}

// prepare returns the copy of sourcePath for tenantID with prepend written before it and ops applied
// to its headers, writing it the first time it is asked for.
func (c *scratchCopies) prepare(tenantID uuid.UUID, sourcePath, prepend string, ops []actionvalidation.ModifyHeaderOperation) (*scratchCopy, error) {
	key, err := copyKey(tenantID, sourcePath, prepend, ops)
	if err != nil {
		return nil, err
	}
	if existing, ok := c.byKey[key]; ok && !existing.discarded {
		return existing, nil
	}
	messageID := uuid.New()
	relativePath := mtaTaskSpoolRelativePath(tenantID, messageID, c.sessionID, messageID.String(), c.acceptedAt)
	path, size, err := copyEditedMessageToSpool(c.root, relativePath, sourcePath, []byte(prepend), ops)
	if err != nil {
		return nil, err
	}
	prepared := &scratchCopy{tenantID: tenantID, messageID: messageID, path: path, size: size}
	c.capacity.UseScratch(size)
	c.byKey[key] = prepared
	c.order = append(c.order, prepared)
	return prepared, nil
}

// byPath returns the prepared copy at path.
func (c *scratchCopies) byPath(path string) (*scratchCopy, bool) {
	for _, prepared := range c.order {
		if prepared.path == path && !prepared.discarded {
			return prepared, true
		}
	}
	return nil, false
}

// pending returns the copies still to accept, in the order they were prepared.
func (c *scratchCopies) pending() []*scratchCopy {
	out := make([]*scratchCopy, 0, len(c.order))
	for _, prepared := range c.order {
		if !prepared.discarded {
			out = append(out, prepared)
		}
	}
	return out
}

// discard removes the copy at path, which a dropped task alone used, so it is not accepted.
func (c *scratchCopies) discard(path string) {
	if prepared, ok := c.byPath(path); ok {
		prepared.discarded = true
		removeScratchFiles([]string{prepared.path})
	}
}

// remove deletes every copy from scratch.
func (c *scratchCopies) remove() {
	for _, prepared := range c.order {
		removeScratchFiles([]string{prepared.path})
		c.capacity.FreeScratch(prepared.size)
	}
}

// headers reads the headers of the prepared copy at path, which must lie under the scratch root.
func (c *scratchCopies) headers(path string) (netmail.Header, error) {
	relative, err := filepath.Rel(c.root, path)
	if err != nil {
		return nil, fmt.Errorf("smtp mta copy path: %w", err)
	}
	file, err := os.OpenInRoot(c.root, relative)
	if err != nil {
		return nil, fmt.Errorf("open smtp mta copy: %w", err)
	}
	defer func() { _ = file.Close() }()
	msg, err := netmail.ReadMessage(file)
	if err != nil {
		return nil, fmt.Errorf("parse smtp mta copy headers: %w", err)
	}
	return msg.Header, nil
}

func copyKey(tenantID uuid.UUID, sourcePath, prepend string, ops []actionvalidation.ModifyHeaderOperation) ([sha256.Size]byte, error) {
	encoded, err := json.Marshal(struct {
		Tenant  uuid.UUID                                `json:"tenant"`
		Source  string                                   `json:"source"`
		Prepend string                                   `json:"prepend"`
		Ops     []actionvalidation.ModifyHeaderOperation `json:"ops"`
	}{tenantID, sourcePath, prepend, ops})
	if err != nil {
		return [sha256.Size]byte{}, fmt.Errorf("smtp mta copy key: %w", err)
	}
	return sha256.Sum256(encoded), nil
}
