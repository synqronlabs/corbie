// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package smtp

import (
	"fmt"
	"time"

	events "corbie.sh/api/proto/gen/corbie/v1"
)

const maxTaskAge = 24 * time.Hour

// EffectiveDeadline returns the last instant at which an egress task may still
// be retried. DELIVERBY is relative to listener acceptance and can only shorten
// the global 24 hour limit.
func EffectiveDeadline(task *events.SmtpEgressTask) (time.Time, error) {
	if task == nil || task.GetMetadata() == nil {
		return time.Time{}, fmt.Errorf("smtp egress task metadata is required")
	}
	acceptedAt := time.Unix(task.GetMetadata().GetAcceptedAtUtc(), 0).UTC()
	if acceptedAt.IsZero() || task.GetMetadata().GetAcceptedAtUtc() <= 0 {
		return time.Time{}, fmt.Errorf("smtp egress accepted_at_utc must be positive")
	}

	deadline := acceptedAt.Add(maxTaskAge)
	if deliveryBy := task.GetPayload().GetEnvelope().GetDeliveryBy(); deliveryBy != nil {
		if deliveryBy.GetSeconds() <= 0 {
			return time.Time{}, fmt.Errorf("smtp egress DELIVERBY seconds must be positive")
		}
		deliverByDeadline := acceptedAt.Add(time.Duration(deliveryBy.GetSeconds()) * time.Second)
		if deliverByDeadline.Before(deadline) {
			deadline = deliverByDeadline
		}
	}
	return deadline, nil
}

// RemainingDeliveryBy reports the seconds left before a DELIVERY-BY deadline,
// or false when the task carries none. Expired deadlines yield an error.
func RemainingDeliveryBy(task *events.SmtpEgressTask, now time.Time) (int64, bool, error) {
	deliveryBy := task.GetPayload().GetEnvelope().GetDeliveryBy()
	if deliveryBy == nil {
		return 0, false, nil
	}
	acceptedAt := time.Unix(task.GetMetadata().GetAcceptedAtUtc(), 0).UTC()
	deadline := acceptedAt.Add(time.Duration(deliveryBy.GetSeconds()) * time.Second)
	remaining := deadline.Sub(now.UTC())
	if remaining <= 0 {
		return 0, true, nil
	}
	return int64(remaining.Round(time.Second) / time.Second), true, nil
}
