// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

// Package telemetry initialises OpenTelemetry trace and metric providers that
// export to an OTLP endpoint (Grafana, Jaeger, etc.).
// Call Shutdown in a deferred function after the service exits.
package telemetry

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"google.golang.org/grpc/credentials"

	"go.opentelemetry.io/contrib/instrumentation/runtime"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/exporters/otlp/otlpmetric/otlpmetricgrpc"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracegrpc"
	"go.opentelemetry.io/otel/propagation"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	semconv "go.opentelemetry.io/otel/semconv/v1.26.0"
)

const (
	envOTLPEndpoint              = "OTEL_EXPORTER_OTLP_ENDPOINT"
	envOTLPTracesEndpoint        = "OTEL_EXPORTER_OTLP_TRACES_ENDPOINT"
	envOTLPMetricsEndpoint       = "OTEL_EXPORTER_OTLP_METRICS_ENDPOINT"
	envTraceSampler              = "OTEL_TRACES_SAMPLER"
	envTraceSamplerArg           = "OTEL_TRACES_SAMPLER_ARG"
	envK8sPodName                = "K8S_POD_NAME"
	envK8sPodUID                 = "K8S_POD_UID"
	envK8sNamespace              = "K8S_NAMESPACE_NAME"
	envK8sNodeName               = "K8S_NODE_NAME"
	traceSamplerAlwaysOn         = "always_on"
	traceSamplerAlwaysOff        = "always_off"
	traceSamplerTraceIDRatio     = "traceidratio"
	traceSamplerParentAlwaysOn   = "parentbased_always_on"
	traceSamplerParentAlwaysOff  = "parentbased_always_off"
	traceSamplerParentTraceRatio = "parentbased_traceidratio"
	defaultOTLPEndpoint          = "localhost:4317"
	defaultTraceSampler          = traceSamplerParentTraceRatio
	defaultTraceSamplerRatio     = 0.01
)

type traceSamplerConfig struct {
	name    string
	sampler sdktrace.Sampler
}

// Option configures Init.
type Option func(*options)

type options struct {
	serviceVersion string
	exporterTLS    *tls.Config
	headers        map[string]string
}

// WithExporterTLS sends to the endpoint Init is given over TLS with cfg, instead of the plaintext
// a collector beside the service needs. It does not apply to an endpoint from
// OTEL_EXPORTER_OTLP_*, which the SDK configures from the environment.
func WithExporterTLS(cfg *tls.Config) Option {
	return func(o *options) { o.exporterTLS = cfg }
}

// WithExporterHeaders sends headers, such as a collector's authorization, with every export to the
// endpoint Init is given.
func WithExporterHeaders(headers map[string]string) Option {
	return func(o *options) { o.headers = headers }
}

// WithServiceVersion sets the service.version resource attribute, so every signal can be split
// and compared by release.
func WithServiceVersion(version string) Option {
	return func(o *options) { o.serviceVersion = strings.TrimSpace(version) }
}

// Provider bundles the SDK providers so callers can shut them down together.
type Provider struct {
	tracer *sdktrace.TracerProvider
	meter  *sdkmetric.MeterProvider
}

// Init creates and registers global TracerProvider and MeterProvider instances.
//
//	serviceName  — value for the service.name OTel resource attribute
//	environment  — deployment environment used for resource data and defaults
//	otlpEndpoint — gRPC endpoint, e.g. "localhost:4317"
//
// OTLP endpoints can be configured with OTEL_EXPORTER_OTLP_ENDPOINT,
// OTEL_EXPORTER_OTLP_TRACES_ENDPOINT, and OTEL_EXPORTER_OTLP_METRICS_ENDPOINT.
// Signal-specific environment variables take precedence over the shared one.
// When no endpoint environment variables are set, otlpEndpoint is used, and an
// empty otlpEndpoint falls back to "localhost:4317".
//
// Trace sampling can be configured with OTEL_TRACES_SAMPLER and
// OTEL_TRACES_SAMPLER_ARG. Supported sampler names are always_on,
// always_off, traceidratio, parentbased_always_on,
// parentbased_always_off, and parentbased_traceidratio.
//
// When unset, production and unknown environments default to
// parentbased_traceidratio at 1%. Staging, kind, development, and test default
// to parentbased_always_on so diagnostic environments retain complete traces.
//
// Init also starts the Go runtime metrics (goroutines, heap, GC, scheduler latency) on the
// meter provider it registers.
func Init(ctx context.Context, serviceName, environment, otlpEndpoint string, opts ...Option) (*Provider, error) {
	var o options
	for _, opt := range opts {
		opt(&o)
	}
	samplerCfg, err := resolveTraceSamplerForEnvironment(environment, os.Getenv(envTraceSampler), os.Getenv(envTraceSamplerArg))
	if err != nil {
		return nil, fmt.Errorf("telemetry: sampler: %w", err)
	}

	serviceAttributes := []attribute.KeyValue{semconv.ServiceName(serviceName)}
	if o.serviceVersion != "" {
		serviceAttributes = append(serviceAttributes, semconv.ServiceVersion(o.serviceVersion))
	}
	if environment = strings.TrimSpace(environment); environment != "" {
		serviceAttributes = append(serviceAttributes, attribute.String("deployment.environment.name", environment))
	}
	resourceOptions := []resource.Option{
		resource.WithAttributes(serviceAttributes...),
		resource.WithFromEnv(),
		resource.WithProcess(),
		resource.WithHost(),
	}
	if attrs := kubernetesResourceAttributes(); len(attrs) > 0 {
		resourceOptions = append(resourceOptions, resource.WithAttributes(attrs...))
	}
	res, err := resource.New(ctx, resourceOptions...)
	if err != nil && !errors.Is(err, resource.ErrPartialResource) {
		return nil, fmt.Errorf("telemetry: resource: %w", err)
	}

	exp, err := otlptracegrpc.New(ctx, traceExporterOptions(resolveTraceExporterEndpoint(otlpEndpoint), o)...)
	if err != nil {
		return nil, fmt.Errorf("telemetry: exporter: %w", err)
	}

	metricExp, err := otlpmetricgrpc.New(ctx, metricExporterOptions(resolveMetricExporterEndpoint(otlpEndpoint), o)...)
	if err != nil {
		return nil, fmt.Errorf("telemetry: metric exporter: %w", err)
	}

	tp := sdktrace.NewTracerProvider(
		sdktrace.WithBatcher(exp),
		sdktrace.WithResource(res),
		sdktrace.WithSampler(samplerCfg.sampler),
	)
	mp := sdkmetric.NewMeterProvider(
		sdkmetric.WithResource(res),
		sdkmetric.WithReader(sdkmetric.NewPeriodicReader(metricExp)),
	)
	otel.SetTracerProvider(tp)
	otel.SetMeterProvider(mp)
	otel.SetTextMapPropagator(propagation.TraceContext{})
	if err := runtime.Start(runtime.WithMeterProvider(mp)); err != nil {
		return nil, fmt.Errorf("telemetry: runtime metrics: %w", err)
	}

	return &Provider{tracer: tp, meter: mp}, nil
}

// traceExporterOptions configures the trace exporter for endpoint; an empty endpoint leaves it to
// the OTEL_EXPORTER_OTLP_* environment.
func traceExporterOptions(endpoint string, o options) []otlptracegrpc.Option {
	opts := []otlptracegrpc.Option{otlptracegrpc.WithTimeout(5 * time.Second)}
	if endpoint == "" {
		return opts
	}
	opts = append(opts, otlptracegrpc.WithEndpoint(endpoint))
	if o.exporterTLS != nil {
		opts = append(opts, otlptracegrpc.WithTLSCredentials(credentials.NewTLS(o.exporterTLS)))
	} else {
		opts = append(opts, otlptracegrpc.WithInsecure())
	}
	if len(o.headers) > 0 {
		opts = append(opts, otlptracegrpc.WithHeaders(o.headers))
	}
	return opts
}

// metricExporterOptions configures the metric exporter as traceExporterOptions does the trace one.
func metricExporterOptions(endpoint string, o options) []otlpmetricgrpc.Option {
	opts := []otlpmetricgrpc.Option{otlpmetricgrpc.WithTimeout(5 * time.Second)}
	if endpoint == "" {
		return opts
	}
	opts = append(opts, otlpmetricgrpc.WithEndpoint(endpoint))
	if o.exporterTLS != nil {
		opts = append(opts, otlpmetricgrpc.WithTLSCredentials(credentials.NewTLS(o.exporterTLS)))
	} else {
		opts = append(opts, otlpmetricgrpc.WithInsecure())
	}
	if len(o.headers) > 0 {
		opts = append(opts, otlpmetricgrpc.WithHeaders(o.headers))
	}
	return opts
}

func resolveTraceSamplerForEnvironment(environment, name, arg string) (traceSamplerConfig, error) {
	if strings.TrimSpace(name) != "" {
		return resolveTraceSampler(name, arg)
	}
	switch strings.ToLower(strings.TrimSpace(environment)) {
	case "staging", "kind", "development", "local", "test":
		return resolveTraceSampler(traceSamplerParentAlwaysOn, "")
	default:
		return resolveTraceSampler("", arg)
	}
}

func resolveTraceExporterEndpoint(otlpEndpoint string) string {
	if hasConfiguredOTLPEndpoint(envOTLPTracesEndpoint, envOTLPEndpoint) {
		return ""
	}
	return normalizeOTLPEndpoint(otlpEndpoint)
}

func resolveMetricExporterEndpoint(otlpEndpoint string) string {
	if hasConfiguredOTLPEndpoint(envOTLPMetricsEndpoint, envOTLPEndpoint) {
		return ""
	}
	return normalizeOTLPEndpoint(otlpEndpoint)
}

func hasConfiguredOTLPEndpoint(keys ...string) bool {
	for _, key := range keys {
		value, ok := os.LookupEnv(key)
		if ok && strings.TrimSpace(value) != "" {
			return true
		}
	}
	return false
}

func normalizeOTLPEndpoint(otlpEndpoint string) string {
	trimmed := strings.TrimSpace(otlpEndpoint)
	if trimmed == "" {
		return defaultOTLPEndpoint
	}
	return trimmed
}

func resolveTraceSampler(name, arg string) (traceSamplerConfig, error) {
	normalizedName := strings.ToLower(strings.TrimSpace(name))
	if normalizedName == "" {
		normalizedName = defaultTraceSampler
	}

	switch normalizedName {
	case traceSamplerAlwaysOn:
		return traceSamplerConfig{name: normalizedName, sampler: sdktrace.AlwaysSample()}, nil
	case traceSamplerAlwaysOff:
		return traceSamplerConfig{name: normalizedName, sampler: sdktrace.NeverSample()}, nil
	case traceSamplerTraceIDRatio:
		sampler, err := ratioSampler(arg)
		if err != nil {
			return traceSamplerConfig{}, err
		}
		return traceSamplerConfig{name: normalizedName, sampler: sampler}, nil
	case traceSamplerParentAlwaysOn:
		return traceSamplerConfig{name: normalizedName, sampler: sdktrace.ParentBased(sdktrace.AlwaysSample())}, nil
	case traceSamplerParentAlwaysOff:
		return traceSamplerConfig{name: normalizedName, sampler: sdktrace.ParentBased(sdktrace.NeverSample())}, nil
	case traceSamplerParentTraceRatio:
		sampler, err := ratioSampler(arg)
		if err != nil {
			return traceSamplerConfig{}, err
		}
		return traceSamplerConfig{name: normalizedName, sampler: sdktrace.ParentBased(sampler)}, nil
	default:
		return traceSamplerConfig{}, fmt.Errorf("unsupported %s %q", envTraceSampler, normalizedName)
	}
}

func ratioSampler(arg string) (sdktrace.Sampler, error) {
	ratio, err := parseTraceSamplerRatio(arg)
	if err != nil {
		return nil, err
	}
	return sdktrace.TraceIDRatioBased(ratio), nil
}

func parseTraceSamplerRatio(arg string) (float64, error) {
	trimmed := strings.TrimSpace(arg)
	if trimmed == "" {
		return defaultTraceSamplerRatio, nil
	}

	ratio, err := strconv.ParseFloat(trimmed, 64)
	if err != nil {
		return 0, fmt.Errorf("parse %s %q: %w", envTraceSamplerArg, trimmed, err)
	}
	if ratio < 0 || ratio > 1 {
		return 0, fmt.Errorf("%s must be between 0 and 1 inclusive, got %q", envTraceSamplerArg, trimmed)
	}
	return ratio, nil
}

// Shutdown flushes and stops the providers. Call with a timeout context.
func (p *Provider) Shutdown(ctx context.Context) error {
	var errs []error
	if p.meter != nil {
		if err := p.meter.Shutdown(ctx); err != nil {
			errs = append(errs, fmt.Errorf("telemetry: shutdown meter: %w", err))
		}
	}
	if p.tracer != nil {
		if err := p.tracer.Shutdown(ctx); err != nil {
			errs = append(errs, fmt.Errorf("telemetry: shutdown tracer: %w", err))
		}
	}
	return errors.Join(errs...)
}

func kubernetesResourceAttributes() []attribute.KeyValue {
	attrs := make([]attribute.KeyValue, 0, 6)
	appendValue := func(key, value string) {
		if value = strings.TrimSpace(value); value != "" {
			attrs = append(attrs, attribute.String(key, value))
		}
	}
	appendValue("k8s.namespace.name", os.Getenv(envK8sNamespace))
	appendValue("k8s.pod.name", os.Getenv(envK8sPodName))
	appendValue("k8s.pod.uid", os.Getenv(envK8sPodUID))
	appendValue("k8s.node.name", os.Getenv(envK8sNodeName))
	appendValue("host.name", os.Getenv(envK8sNodeName))
	appendValue("service.instance.id", os.Getenv(envK8sPodUID))
	return attrs
}
