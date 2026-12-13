// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package domain_test

import (
	"testing"
	"uuid"

	"github.com/stretchr/testify/require"

	"corbie.sh/controlplane/api/gen"
)

// TestDomainListenerGrantAcceptsMarketingStreamType guards the contract's stream type enum against
// a value the control plane never stores: grants reference only submission listeners, whose stream
// type is transactional or marketing. Ported from mxRaven.
func TestDomainListenerGrantAcceptsMarketingStreamType(t *testing.T) {
	for _, streamType := range []string{"transactional", "marketing"} {
		t.Run(streamType, func(t *testing.T) {
			grant := gen.DomainListenerGrant{
				ListenerID:          uuid.New(),
				ListenerDisplayName: "Support outbound",
				ListenerType:        gen.DomainListenerGrantListenerTypeSubmission,
				StreamType:          gen.DomainListenerGrantStreamType(streamType),
				DomainStatus:        gen.DomainStatusVerified,
			}
			require.NoError(t, grant.Validate())
		})
	}
}
