// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package notify

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	events "corbie.sh/api/proto/gen/corbie/v1"
)

func TestBuildFaultPayloadCarriesTheFaultAndItsEvidence(t *testing.T) {
	body, err := BuildFaultPayload(FaultInput{
		TenantID: "tenant", ListenerID: "listener", MessageRef: "ref", MailFrom: "a@example.net", Recipient: "b@example.test",
		SMTPResponse: "451 4.3.0 temporarily unable to accept this message; try again later",
		Decision: &events.RoutingDecision{
			ScriptRevisionId: new("rev-id"), ScriptRevision: 3,
			Log:       []string{"start"},
			Fault:     &events.RoutingFault{Reason: "runtime_error", Message: "boom", Line: 4},
			HttpCalls: []*events.RoutingHTTPCall{{Endpoint: "crm", Status: 200, DurationMs: 12}},
		},
		SuppressedFaults: 7,
		OccurredAt:       time.Unix(1700000000, 0),
	})
	require.NoError(t, err)

	var payload map[string]any
	require.NoError(t, json.Unmarshal(body, &payload))
	assert.Equal(t, "ref", payload["message_ref"])
	assert.Equal(t, "rev-id", payload["script_revision_id"])
	assert.EqualValues(t, 3, payload["script_revision"])
	assert.Equal(t, "b@example.test", payload["recipient"])
	assert.EqualValues(t, 7, payload["suppressed_faults"])
	assert.Equal(t, map[string]any{"reason": "runtime_error", "message": "boom", "line": float64(4)}, payload["fault"])
	assert.Equal(t, []any{"start"}, payload["log"])
	require.Len(t, payload["http_calls"], 1)
	assert.NotContains(t, payload, "event_type", "the subject names the event")
}

func TestBuildFaultPayloadRequiresAFault(t *testing.T) {
	_, err := BuildFaultPayload(FaultInput{Decision: &events.RoutingDecision{}})
	require.Error(t, err)
}
