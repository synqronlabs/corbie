// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package telemetry

import (
	"crypto/tls"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestResolveTraceExporterEndpointDefaultsToLocalCollector(t *testing.T) {
	t.Setenv(envOTLPEndpoint, "")
	t.Setenv(envOTLPTracesEndpoint, "")

	assert.Equal(t, defaultOTLPEndpoint, resolveTraceExporterEndpoint(""))
}

func TestResolveTraceExporterEndpointUsesExplicitDefaultWhenEnvUnset(t *testing.T) {
	t.Setenv(envOTLPEndpoint, "")
	t.Setenv(envOTLPTracesEndpoint, "")

	assert.Equal(t, "collector.internal:4317", resolveTraceExporterEndpoint("collector.internal:4317"))
}

func TestResolveTraceExporterEndpointDefersToSignalSpecificEnv(t *testing.T) {
	t.Setenv(envOTLPTracesEndpoint, "http://traces.example.test:4317")
	t.Setenv(envOTLPEndpoint, "")

	assert.Empty(t, resolveTraceExporterEndpoint("collector.internal:4317"))
}

func TestResolveMetricExporterEndpointStillUsesDefaultWhenOnlyTraceEnvConfigured(t *testing.T) {
	t.Setenv(envOTLPTracesEndpoint, "http://traces.example.test:4317")
	t.Setenv(envOTLPEndpoint, "")
	t.Setenv(envOTLPMetricsEndpoint, "")

	assert.Equal(t, "collector.internal:4317", resolveMetricExporterEndpoint("collector.internal:4317"))
}

func TestResolveMetricExporterEndpointDefersToSharedEnv(t *testing.T) {
	t.Setenv(envOTLPEndpoint, "http://collector.example.test:4317")
	t.Setenv(envOTLPMetricsEndpoint, "")

	assert.Empty(t, resolveMetricExporterEndpoint("collector.internal:4317"))
}

func TestResolveTraceSamplerDefaultsToProductionRatio(t *testing.T) {
	cfg, err := resolveTraceSampler("", "")
	require.NoError(t, err)
	assert.Equal(t, traceSamplerParentTraceRatio, cfg.name)
	assert.Contains(t, cfg.sampler.Description(), "ParentBased")
	assert.Contains(t, cfg.sampler.Description(), "TraceIDRatioBased{0.01}")
}

func TestResolveTraceSamplerSupportsParentBasedRatio(t *testing.T) {
	cfg, err := resolveTraceSampler(traceSamplerParentTraceRatio, "0.25")
	require.NoError(t, err)
	assert.Equal(t, traceSamplerParentTraceRatio, cfg.name)
	assert.Contains(t, cfg.sampler.Description(), "ParentBased")
	assert.Contains(t, cfg.sampler.Description(), "TraceIDRatioBased{0.25}")
}

func TestResolveTraceSamplerUsesDefaultRatioArg(t *testing.T) {
	cfg, err := resolveTraceSampler(traceSamplerTraceIDRatio, "")
	require.NoError(t, err)
	assert.Equal(t, traceSamplerTraceIDRatio, cfg.name)
	assert.Equal(t, "TraceIDRatioBased{0.01}", cfg.sampler.Description())
}

func TestResolveTraceSamplerRejectsUnknownSampler(t *testing.T) {
	_, err := resolveTraceSampler("banana", "")
	require.Error(t, err)
	assert.ErrorContains(t, err, `unsupported OTEL_TRACES_SAMPLER "banana"`)
}

func TestResolveTraceSamplerRejectsInvalidRatio(t *testing.T) {
	_, err := resolveTraceSampler(traceSamplerTraceIDRatio, "1.5")
	require.Error(t, err)
	require.ErrorContains(t, err, "OTEL_TRACES_SAMPLER_ARG")
	assert.ErrorContains(t, err, "between 0 and 1 inclusive")
}

func TestResolveTraceSamplerForEnvironmentKeepsProductionBounded(t *testing.T) {
	cfg, err := resolveTraceSamplerForEnvironment("production", "", "")
	require.NoError(t, err)
	assert.Equal(t, traceSamplerParentTraceRatio, cfg.name)
}

func TestResolveTraceSamplerForEnvironmentSamplesStaging(t *testing.T) {
	cfg, err := resolveTraceSamplerForEnvironment("staging", "", "")
	require.NoError(t, err)
	assert.Equal(t, traceSamplerParentAlwaysOn, cfg.name)
}

func TestResolveTraceSamplerForEnvironmentHonorsExplicitSampler(t *testing.T) {
	cfg, err := resolveTraceSamplerForEnvironment("staging", traceSamplerAlwaysOff, "")
	require.NoError(t, err)
	assert.Equal(t, traceSamplerAlwaysOff, cfg.name)
}

func TestKubernetesResourceAttributesOmitsEmptyValues(t *testing.T) {
	for _, key := range []string{envK8sNamespace, envK8sPodName, envK8sPodUID, envK8sNodeName} {
		t.Setenv(key, "")
	}
	assert.Empty(t, kubernetesResourceAttributes())
}

func TestKubernetesResourceAttributesIncludesPodIdentity(t *testing.T) {
	t.Setenv(envK8sNamespace, "corbie-staging")
	t.Setenv(envK8sPodName, "smtp-egress-123")
	t.Setenv(envK8sPodUID, "pod-uid")
	t.Setenv(envK8sNodeName, "stg-egress-1")

	attrs := kubernetesResourceAttributes()
	values := make(map[string]string, len(attrs))
	for _, attr := range attrs {
		values[string(attr.Key)] = attr.Value.AsString()
	}
	assert.Equal(t, "corbie-staging", values["k8s.namespace.name"])
	assert.Equal(t, "smtp-egress-123", values["k8s.pod.name"])
	assert.Equal(t, "pod-uid", values["service.instance.id"])
	assert.Equal(t, "stg-egress-1", values["host.name"])
}

func TestExporterOptionsUseTLSAndHeadersWhenGiven(t *testing.T) {
	plain := traceExporterOptions("collector:4317", options{})
	secure := traceExporterOptions("collector:4317", options{exporterTLS: &tls.Config{MinVersion: tls.VersionTLS12}, headers: map[string]string{"authorization": "Bearer x"}})
	// Timeout, endpoint, and transport; then headers.
	assert.Len(t, plain, 3)
	assert.Len(t, secure, 4)
	assert.Len(t, metricExporterOptions("collector:4317", options{exporterTLS: &tls.Config{MinVersion: tls.VersionTLS12}}), 3)
	assert.Len(t, traceExporterOptions("", options{exporterTLS: &tls.Config{MinVersion: tls.VersionTLS12}}), 1, "the environment configures its own endpoint")
}
