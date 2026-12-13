// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package mta

import (
	"errors"

	ravenserver "github.com/synqronlabs/raven/server"

	"corbie.sh/accept"
)

// errPodBusy is the reply to a session the pod has no room for.
var errPodBusy = &ravenserver.SMTPError{
	Code:         421,
	EnhancedCode: ravenserver.EnhancedCode{4, 3, 2},
	Message:      "too busy, try again later",
}

// admitSession takes a session slot from capacity, or returns the 421 reply when the pod is full.
func admitSession(capacity *accept.Capacity) error {
	if err := capacity.Admit(); err != nil {
		if errors.Is(err, accept.ErrBusy) {
			return errPodBusy
		}
		return err
	}
	return nil
}
