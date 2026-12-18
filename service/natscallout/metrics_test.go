// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package natscallout

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
)

// The instruments are package globals on the global meter provider, which forwards to the first
// provider set; no other test in this package sets one.
func TestHandlerCountsDecisionsByOutcomeAndReason(t *testing.T) {
	reader := sdkmetric.NewManualReader()
	otel.SetMeterProvider(sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)))

	identity := newTestIdentity(t)
	store := &fakeStore{candidates: []CredentialCandidate{
		candidate(t, "correct-secret", "tenant-1", "listener-1", ListenerTypeMTA, true),
	}}
	handler := identity.handler(t, store, nil)
	_, err := handler.Handle(context.Background(), identity.request(t, "correct-secret"), "")
	require.NoError(t, err)
	_, err = handler.Handle(context.Background(), identity.request(t, "wrong-secret"), "")
	require.NoError(t, err)
	_, err = handler.Handle(context.Background(), []byte("not a request"), "")
	require.Error(t, err)

	var rm metricdata.ResourceMetrics
	require.NoError(t, reader.Collect(context.Background(), &rm))
	counts := map[string]int64{}
	for _, scope := range rm.ScopeMetrics {
		for _, m := range scope.Metrics {
			if m.Name != "corbie.natscallout.decisions" {
				continue
			}
			for _, p := range m.Data.(metricdata.Sum[int64]).DataPoints {
				tier, _ := p.Attributes.Value(attribute.Key("tier"))
				outcome, _ := p.Attributes.Value(attribute.Key("outcome"))
				reason, _ := p.Attributes.Value(attribute.Key("reason"))
				counts[tier.AsString()+"/"+outcome.AsString()+"/"+reason.AsString()] += p.Value
			}
		}
	}
	assert.Equal(t, map[string]int64{
		"client/admitted/":                   1,
		"client/refused/invalid_credentials": 1,
		"client/failed/":                     1,
	}, counts)
}
