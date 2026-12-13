// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package mta

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	ravenserver "github.com/synqronlabs/raven/server"

	events "corbie.sh/api/proto/gen/corbie/v1"
	"corbie.sh/mail/feedbackreport"
	db "corbie.sh/store/postgres/gen"
)

func TestInboundFailureContextHonorsNotify(t *testing.T) {
	tests := []struct {
		name    string
		notify  []ravenserver.DSNNotify
		allowed bool
	}{
		{name: "default includes failure", allowed: true},
		{name: "failure requested", notify: []ravenserver.DSNNotify{ravenserver.DSNNotifyFailure}, allowed: true},
		{name: "success only", notify: []ravenserver.DSNNotify{ravenserver.DSNNotifySuccess}},
		{name: "never", notify: []ravenserver.DSNNotify{ravenserver.DSNNotifyNever}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := inboundFailureContext(mtaTaskInput{
				mailFrom: "sender@example.net",
				recipient: acceptedRecipient{
					options: ravenserver.RcptOptions{Notify: tt.notify},
					route:   db.InboundRoute{},
				},
				dsnAuthorization: inboundDSNAuthorization{
					Allowed: true,
					Method:  events.InboundDsnAuthorization_INBOUND_DSN_AUTHORIZATION_SPF_MAILFROM,
				},
			}, events.TerminalActionType_TERMINAL_ACTION_TYPE_SMTP_FORWARD)
			require.NotNil(t, ctx)
			assert.Equal(t, tt.allowed, ctx.GetExternalDsnAllowed())
		})
	}
}

func TestMatchingDSNRecipientRequiresSingleMatchingRecipient(t *testing.T) {
	expected := "owner@example.org"
	tests := []struct {
		name       string
		recipients []feedbackreport.DSNRecipient
		matches    bool
	}{
		{name: "final recipient", recipients: []feedbackreport.DSNRecipient{{FinalRecipient: "rfc822; owner@example.org"}}, matches: true},
		{name: "original recipient", recipients: []feedbackreport.DSNRecipient{{OriginalRecipient: "rfc822; OWNER@example.org"}}, matches: true},
		{name: "unrelated recipient", recipients: []feedbackreport.DSNRecipient{{FinalRecipient: "rfc822; other@example.org"}}},
		{name: "additional recipient", recipients: []feedbackreport.DSNRecipient{{FinalRecipient: "rfc822; owner@example.org"}, {FinalRecipient: "rfc822; other@example.org"}}},
		{name: "duplicate recipient blocks", recipients: []feedbackreport.DSNRecipient{{FinalRecipient: "rfc822; owner@example.org"}, {FinalRecipient: "rfc822; owner@example.org"}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.matches, matchingDSNRecipient(tt.recipients, expected) != nil)
		})
	}
}
