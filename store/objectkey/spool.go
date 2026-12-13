// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package objectkey

import (
	"fmt"
	"strings"
	"time"

	"uuid"
)

// spoolDayLayout is the day segment of a spool key, in UTC.
const spoolDayLayout = "2006-01-02"

// SpoolKey returns the spool key of an accepted message: <tenant_id>/<yyyy-mm-dd>/<message_id>,
// with the day the message was accepted, in UTC. Both IDs are ones Corbie generates, so a key
// never carries request input (core/docs/design/delivery.md, "The spool").
func SpoolKey(tenantID uuid.UUID, acceptedAt time.Time, messageID uuid.UUID) string {
	return tenantID.String() + "/" + acceptedAt.UTC().Format(spoolDayLayout) + "/" + messageID.String()
}

// SpoolKeyTenant returns the workspace a spool key belongs to, the key's first segment.
func SpoolKeyTenant(key string) (uuid.UUID, error) {
	if err := ValidateSpoolKey(key); err != nil {
		return uuid.Nil(), err
	}
	tenant, _, _ := strings.Cut(key, "/")
	return uuid.MustParse(tenant), nil
}

// ValidateSpoolKey rejects every key SpoolKey would not return.
func ValidateSpoolKey(key string) error {
	parts := strings.Split(key, "/")
	if len(parts) != 3 {
		return fmt.Errorf("spool key %q must be <tenant_id>/<yyyy-mm-dd>/<message_id>", key)
	}
	for i, part := range []string{parts[0], parts[2]} {
		id, err := uuid.Parse(part)
		if err != nil || id.String() != part || id == uuid.Nil() {
			return fmt.Errorf("spool key %q: %s must be a lowercase, non-nil UUID", key, [2]string{"tenant_id", "message_id"}[i])
		}
	}
	day, err := time.Parse(spoolDayLayout, parts[1])
	if err != nil || day.Format(spoolDayLayout) != parts[1] {
		return fmt.Errorf("spool key %q: the day must be yyyy-mm-dd", key)
	}
	return nil
}
