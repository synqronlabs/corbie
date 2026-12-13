// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package autoreply

import (
	"context"
	"testing"

	"uuid"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	db "corbie.sh/store/postgres/gen"
)

// TestSenderReadinessRequiresExactVerifiedDKIMDomain ports mxRaven's readiness table: an address is
// ready only when its exact domain sends, is verified, and has verified DKIM.
func TestSenderReadinessRequiresExactVerifiedDKIMDomain(t *testing.T) {
	verified, pending := "verified", "pending"
	dkimTrue, dkimFalse := true, false
	tests := []struct {
		name       string
		domain     db.Domain
		err        error
		wantStatus Status
	}{
		{name: "missing exact domain", err: pgx.ErrNoRows, wantStatus: StatusDomainNotFound},
		{name: "sending not enabled", domain: db.Domain{}, wantStatus: StatusSendingNotEnabled},
		{name: "unverified domain", domain: db.Domain{SendingEnabled: true, Status: &pending}, wantStatus: StatusDomainNotVerified},
		{name: "dkim not verified", domain: db.Domain{SendingEnabled: true, Status: &verified, DkimVerified: &dkimFalse}, wantStatus: StatusDKIMNotVerified},
		{name: "ready", domain: db.Domain{SendingEnabled: true, Status: &verified, DkimVerified: &dkimTrue}, wantStatus: StatusReady},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			store := &fakeStore{domain: test.domain, domainErr: test.err}
			tenantID := uuid.New()

			readiness, err := loadReadiness(context.Background(), store, tenantID, "Support <support@mail.example.com>")

			require.NoError(t, err)
			assert.Equal(t, test.wantStatus, readiness.Status)
			assert.Equal(t, test.wantStatus == StatusReady, readiness.Ready)
			assert.Equal(t, "mail.example.com", store.domainName)
		})
	}
}

// TestSenderReadinessReportsInboundOnlyDomain ports mxRaven's snapshot case.
func TestSenderReadinessReportsInboundOnlyDomain(t *testing.T) {
	domains := map[string]db.ListDomainSendingReadinessByTenantRow{
		"receive.example.com": {DomainName: "receive.example.com", SendingEnabled: false},
	}

	readiness := readinessFromDomains("support@receive.example.com", domains)

	assert.False(t, readiness.Ready)
	assert.Equal(t, StatusSendingNotEnabled, readiness.Status)
}

func TestSenderReadinessRejectsNonMailbox(t *testing.T) {
	readiness := readinessFromDomains("not an address", nil)

	assert.False(t, readiness.Ready)
	assert.Equal(t, StatusInvalidFromAddress, readiness.Status)
}
