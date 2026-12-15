// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package webhooksub

import (
	"slices"

	"corbie.sh/controlplane/api"
	"corbie.sh/notify"
)

// normalizeEventTypes checks a selection and returns it sorted without duplicates: one or more of
// notify.SelectableKinds, or exactly notify.AllKinds. The database checks the same rule.
func normalizeEventTypes(selected []string) ([]string, error) {
	if len(selected) == 0 {
		return nil, invalidEventTypes("event_types must name at least one event type, or \"*\"")
	}
	if slices.Contains(selected, notify.AllKinds) {
		for _, kind := range selected {
			if kind != notify.AllKinds {
				return nil, invalidEventTypes("\"*\" selects every event type and cannot be combined with others")
			}
		}
		return []string{notify.AllKinds}, nil
	}
	out := make([]string, 0, len(selected))
	for _, kind := range selected {
		if !slices.Contains(notify.SelectableKinds, kind) {
			return nil, invalidEventTypes("event_types may contain only accepted, attempt, fault, or \"*\"")
		}
		if !slices.Contains(out, kind) {
			out = append(out, kind)
		}
	}
	slices.Sort(out)
	return out, nil
}

func invalidEventTypes(detail string) error {
	return api.Invalid(detail, api.FieldError{Pointer: "/event_types", Code: "invalid", Detail: detail})
}
