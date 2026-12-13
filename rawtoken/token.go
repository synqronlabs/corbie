// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

// Package rawtoken contains the shared JWT contract for raw .eml access.
package rawtoken

import (
	"fmt"
	"strings"

	"github.com/golang-jwt/jwt/v5"

	"corbie.sh/config"
)

// Claims is the short-lived JWT payload minted by the accepted-event producers
// (smtp-mta and smtp-submission) and verified by raw-message. SpoolKey is
// always relative to the configured spool root.
type Claims struct {
	TaskID     string `json:"task_id"`
	TenantID   string `json:"tenant_id"`
	ListenerID string `json:"listener_id"`
	SpoolKey   string `json:"spool_key"`
	SizeBytes  int64  `json:"size_bytes"`
	SHA256Hex  string `json:"sha256_hex"`
	jwt.RegisteredClaims
}

// SigningKeyByKID returns the secret for a JWT key id.
func SigningKeyByKID(ring config.HMACKeyRing, kid string) ([]byte, error) {
	kid = strings.TrimSpace(kid)
	if kid == "" {
		return nil, fmt.Errorf("raw message token missing kid")
	}
	for _, key := range ring.Keys {
		if key.KID == kid {
			return []byte(key.Secret), nil
		}
	}
	return nil, fmt.Errorf("raw message token kid %q is unknown", kid)
}
