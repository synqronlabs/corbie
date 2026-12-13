// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package scheduler

import (
	"encoding/json"
	"log/slog"
	"net"
	"testing"

	"uuid"

	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"corbie.sh/config"
	reconcile "corbie.sh/jobs"
	db "corbie.sh/store/postgres/gen"
	dbmocks "corbie.sh/store/postgres/gen/mocks"
)

func TestInboundRouteDNSVerificationDriver(t *testing.T) {
	tests := []struct {
		name       string
		initial    string
		txts       []string
		mxs        []*net.MX
		wantTXT    bool
		wantMX     bool
		wantStatus string
	}{
		{name: "matching TXT and one matching MX verify", initial: "pending", txts: []string{"unrelated", "corbie-inbound=inb-test"}, mxs: []*net.MX{{Host: "backup.example."}, {Host: "SMTP.corbie.TEST."}}, wantTXT: true, wantMX: true, wantStatus: "verified"},
		{name: "lost TXT suspends verified route", initial: "verified", mxs: []*net.MX{{Host: "smtp.corbie.test."}}, wantMX: true, wantStatus: "suspended"},
		{name: "missing records keep new route pending", initial: "pending", wantStatus: "pending"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			queries := dbmocks.NewMockQuerier(t)
			route := db.InboundRoute{
				ID: uuid.New(), TenantID: uuid.New(), DomainName: "inbound.example.com",
				InboundVerificationToken: "inb-test", InboundVerificationStatus: tt.initial,
				InboundTxtVerified: tt.initial == "verified", InboundMxVerified: tt.initial == "verified",
			}
			payload, err := json.Marshal(inboundRouteDNSJobPayload{RouteID: route.ID.String()})
			require.NoError(t, err)
			queries.EXPECT().GetInboundRoute(mock.Anything, route.ID).Return(route, nil).Once()
			queries.EXPECT().UpdateInboundRouteDNSVerification(mock.Anything, db.UpdateInboundRouteDNSVerificationParams{
				InboundTxtVerified: tt.wantTXT, InboundMxVerified: tt.wantMX, InboundVerificationStatus: tt.wantStatus,
				ID: route.ID, TenantID: route.TenantID,
			}).Return(route, nil).Once()
			changed := route.InboundTxtVerified != tt.wantTXT || route.InboundMxVerified != tt.wantMX || route.InboundVerificationStatus != tt.wantStatus
			if changed {
				queries.EXPECT().CreateAuditLog(mock.Anything, mock.Anything).Return(db.AuditLog{}, nil).Once()
			}
			driver := newInboundRouteDNSVerificationDriver(
				slog.New(slog.DiscardHandler), queries,
				config.ControlPlaneDNS{InboundSMTPHostname: "smtp.corbie.test"},
				&fakeDNSChecker{txts: map[string][]string{"_corbie-inbound.inbound.example.com": tt.txts}, mxs: map[string][]*net.MX{"inbound.example.com": tt.mxs}},
			)
			err = driver.ProcessJob(t.Context(), db.WorkflowJob{JobType: reconcile.JobTypeInboundRouteDNSVerify, Payload: payload})
			require.NoError(t, err)
		})
	}
}
