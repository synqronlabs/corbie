// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package forwarding

import (
	"errors"
	"strings"
	"unicode/utf8"

	"github.com/jackc/pgx/v5/pgconn"

	"corbie.sh/controlplane/api"
	"corbie.sh/routing/actionvalidation"
)

// The constraints a write tells apart. The delete trigger raises the referenced constraint for a
// destination a published routing script still names.
const (
	constraintRefUnique     = "smtp_forward_destinations_tenant_id_destination_ref_key"
	constraintAddressUnique = "smtp_forward_destinations_tenant_email_address_key"
	constraintReferenced    = "smtp_forward_destination_referenced"
)

// maxVerificationReason is the longest platform override reason the schema stores.
const maxVerificationReason = 1024

// CreateInput is a forward destination to create.
type CreateInput struct {
	DestinationRef string
	DisplayName    string
	EmailAddress   string
}

// normalizeCreate checks a destination's reference, display name, and address, returning them as
// they are stored. The address keeps its display name; the domain is not rewritten.
func normalizeCreate(in CreateInput) (CreateInput, error) {
	ref, err := api.ResourceRef("destination_ref", in.DestinationRef)
	if err != nil {
		return CreateInput{}, err
	}
	name, err := api.DisplayName(in.DisplayName)
	if err != nil {
		return CreateInput{}, err
	}
	address, err := actionvalidation.ValidateMailbox(in.EmailAddress, "email_address")
	if err != nil {
		return CreateInput{}, api.Invalid(err.Error(), api.FieldError{Pointer: "/email_address", Code: "invalid", Detail: err.Error()})
	}
	return CreateInput{DestinationRef: ref, DisplayName: name, EmailAddress: address}, nil
}

// normalizeReason checks the reason a platform verification records, which the workspace can read.
func normalizeReason(reason string) (string, error) {
	reason = strings.TrimSpace(reason)
	if reason == "" || utf8.RuneCountInString(reason) > maxVerificationReason {
		detail := "reason must contain between 1 and 1024 characters"
		return "", api.Invalid(detail, api.FieldError{Pointer: "/reason", Code: "invalid", Detail: detail})
	}
	return reason, nil
}

// isConstraint reports whether err is the named constraint's violation, which is how the schema's
// checks reach this package as domain errors.
func isConstraint(err error, constraint string) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.ConstraintName == constraint
}
