// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package recipientset

import (
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5/pgconn"

	"corbie.sh/controlplane/api"
	"corbie.sh/mail/mailaddr"
)

// The bounds mxRaven's recipient-set API enforced, unchanged.
const (
	maxDisplayNameRunes = 255
	maxDescriptionRunes = 4096
	maxBatchSize        = 1000
)

// constraintReferenced is the constraint the reference-protection trigger raises when a published
// routing script declares the set being deleted.
const constraintReferenced = "tenant_resource_referenced"

// constraintOn reports whether err is a Postgres constraint violation of the named constraint.
func constraintOn(err error, constraint string) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.ConstraintName == constraint
}

// setRef normalizes a reference a caller chose for a set.
func setRef(value string) (string, error) {
	return api.ResourceRef("set_ref", value)
}

// setRefForRead normalizes a reference a lookup names. A reference the contract would have
// rejected cannot name a set, so it is reported as not found: the read and member operations do
// not declare a validation failure, and mxRaven answered not found too.
func setRefForRead(value string) (string, error) {
	ref, err := setRef(value)
	if err != nil {
		return "", ErrNotFound
	}
	return ref, nil
}

// normalizeText trims optional text and treats blank as absent, so the column stays null.
func normalizeText(value *string, field string, maxRunes int) (*string, error) {
	if value == nil {
		return nil, nil
	}
	trimmed := strings.TrimSpace(*value)
	if trimmed == "" {
		return nil, nil
	}
	if len([]rune(trimmed)) > maxRunes {
		return nil, api.Invalidf("%s must be %d characters or fewer", field, maxRunes)
	}
	return &trimmed, nil
}

// normalizeMember returns the stored form of a member address: the envelope addr-spec lowercased.
// Provider canonicalization is applied when routing reads a set, so the stored value keeps the
// address as entered modulo case and surrounding space.
func normalizeMember(value, field string) (string, error) {
	trimmed := strings.TrimSpace(value)
	if trimmed == "" {
		return "", api.Invalidf("%s is required", field)
	}
	mailbox, err := mailaddr.ParseEnvelope(trimmed)
	if err != nil {
		return "", api.Invalidf("%s: parse address %q: %v", field, value, err)
	}
	normalized := strings.ToLower(strings.TrimSpace(mailbox.String()))
	if normalized == "" {
		return "", api.Invalidf("%s is required", field)
	}
	if len(normalized) > mailaddr.MaxStoredLength {
		return "", api.Invalidf("%s must be %d characters or fewer", field, mailaddr.MaxStoredLength)
	}
	return normalized, nil
}

// normalizeMemberBatch normalizes and dedupes a batch after normalization, and reports how many
// entries the caller sent so the result can say how many collapsed into one address.
func normalizeMemberBatch(raw []string) (addresses []string, requested int, err error) {
	requested = len(raw)
	switch {
	case requested == 0:
		const detail = "email_addresses must contain at least one address"
		return nil, 0, api.Invalid(detail, api.FieldError{Pointer: "/email_addresses", Code: "required", Detail: detail})
	case requested > maxBatchSize:
		return nil, 0, api.Invalidf("email_addresses must contain %d addresses or fewer", maxBatchSize)
	}
	addresses = make([]string, 0, requested)
	seen := make(map[string]struct{}, requested)
	for index, entry := range raw {
		address, entryErr := normalizeMember(entry, "email_addresses")
		if entryErr != nil {
			detail := fmt.Sprintf("email_addresses[%d]: %s", index, entryErr.Error())
			pointer := "/email_addresses/" + strconv.Itoa(index)
			return nil, 0, api.Invalid(detail, api.FieldError{Pointer: pointer, Code: "invalid", Detail: detail})
		}
		if _, repeated := seen[address]; repeated {
			continue
		}
		seen[address] = struct{}{}
		addresses = append(addresses, address)
	}
	return addresses, requested, nil
}
