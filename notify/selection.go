// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package notify

import "slices"

// AllKinds is the webhook subscription selection that delivers every event kind, including kinds
// added later. Receivers must ignore kinds they do not recognise.
const AllKinds = "*"

// SelectableKinds are the event kinds a webhook subscription can name one by one.
var SelectableKinds = []string{KindAccepted, KindAttempt, KindFault}

// Selects reports whether a webhook subscription's selection includes kind.
func Selects(selection []string, kind string) bool {
	return slices.Contains(selection, AllKinds) || slices.Contains(selection, kind)
}
