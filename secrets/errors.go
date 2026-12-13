// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package secrets

import (
	"errors"
	"fmt"
	"net/http"

	vaultapi "github.com/hashicorp/vault/api"
)

var (
	// ErrNotFound means the requested secret path has no current value.
	ErrNotFound = errors.New("secret not found")
	// ErrInvalid means a secret exists but does not satisfy its required schema.
	ErrInvalid = errors.New("secret invalid")
)

// WrapReadError classifies a typed Vault 404 without hiding other failures.
func WrapReadError(path string, err error) error {
	if err == nil {
		return nil
	}
	var responseErr *vaultapi.ResponseError
	if errors.As(err, &responseErr) && responseErr.StatusCode == http.StatusNotFound {
		return fmt.Errorf("read secret %q: %w", path, ErrNotFound)
	}
	return fmt.Errorf("read secret %q: %w", path, err)
}

// WrapDeleteError treats deletion of an absent Vault path as idempotent.
func WrapDeleteError(path string, err error) error {
	if err == nil {
		return nil
	}
	var responseErr *vaultapi.ResponseError
	if errors.As(err, &responseErr) && responseErr.StatusCode == http.StatusNotFound {
		return nil
	}
	return fmt.Errorf("delete secret %q: %w", path, err)
}
