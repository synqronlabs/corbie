// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package inboundroute

import (
	db "corbie.sh/store/postgres/gen"
)

// The challenge the scheduler verifies for every inbound route. The TXT name and value and the MX
// name are a workspace-visible contract (service/scheduler), so they are not renamed here.
const (
	inboundTXTNamePrefix  = "_corbie-inbound."
	inboundTXTValuePrefix = "corbie-inbound="
)

// Record is one DNS record a route needs in the workspace's own zone.
type Record struct {
	Name     string
	Type     string
	Value    string
	Verified bool
}

// Records are the two records a route needs: the tenant-bound TXT challenge and the MX record that
// points the domain at the platform's inbound host. SMTP acceptance stays off until both verify.
func (s *Service) Records(route db.InboundRoute) []Record {
	return []Record{
		{
			Name: inboundTXTNamePrefix + route.DomainName, Type: "TXT",
			Value: inboundTXTValuePrefix + route.InboundVerificationToken, Verified: route.InboundTxtVerified,
		},
		{Name: route.DomainName, Type: "MX", Value: s.dnsConfig.InboundSMTPHostname, Verified: route.InboundMxVerified},
	}
}
