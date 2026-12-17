// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package tlspolicy

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/propagation"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
)

const testPolicy = "version: STSv1\nmode: enforce\nmx: mx.example.test\nmax_age: 86400\n"

// trusting returns the default policy client, trusting server's certificate so a test can reach it.
func trusting(t *testing.T, server *httptest.Server, allowPrivate bool) *http.Client {
	t.Helper()
	transport := newPolicyTransport(allowPrivate)
	transport.TLSClientConfig = server.Client().Transport.(*http.Transport).TLSClientConfig.Clone()
	return policyHTTPClient(transport)
}

// status fetches url and returns the response status code.
func status(t *testing.T, client *http.Client, url string) (int, error) {
	t.Helper()
	request, err := http.NewRequestWithContext(context.Background(), http.MethodGet, url, nil)
	require.NoError(t, err)
	response, err := client.Do(request)
	if err != nil {
		return 0, err
	}
	_ = response.Body.Close()
	return response.StatusCode, nil
}

func TestPolicyClientRefusesANonPublicAddress(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(testPolicy))
	}))
	defer server.Close()

	_, err := status(t, trusting(t, server, false), server.URL)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "is not public")

	code, err := status(t, trusting(t, server, true), server.URL)
	require.NoError(t, err)
	assert.Equal(t, http.StatusOK, code)
}

func TestPolicyClientDoesNotFollowARedirect(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/elsewhere" {
			_, _ = w.Write([]byte(testPolicy))
			return
		}
		http.Redirect(w, r, "/elsewhere", http.StatusFound)
	}))
	defer server.Close()

	code, err := status(t, trusting(t, server, true), server.URL+"/.well-known/mta-sts.txt")
	require.NoError(t, err)
	assert.Equal(t, http.StatusFound, code)
}

// Go never proxies a loopback destination, so a test server cannot show the proxy is unused; the
// transport's Proxy field is what decides it.
func TestPolicyClientIgnoresTheProxyEnvironment(t *testing.T) {
	assert.Nil(t, newPolicyTransport(false).Proxy)
}

// A policy fetch is traced here, but the policy host belongs to a third party, so the request must
// not carry this process's trace context.
func TestPolicyClientDoesNotSendTheTraceContext(t *testing.T) {
	var traceparent string
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		traceparent = r.Header.Get("traceparent")
		_, _ = w.Write([]byte(testPolicy))
	}))
	defer server.Close()

	previous := otel.GetTextMapPropagator()
	otel.SetTextMapPropagator(propagation.TraceContext{})
	t.Cleanup(func() { otel.SetTextMapPropagator(previous) })
	provider := sdktrace.NewTracerProvider()
	ctx, span := provider.Tracer("test").Start(context.Background(), "parent")
	defer span.End()

	request, err := http.NewRequestWithContext(ctx, http.MethodGet, server.URL, nil)
	require.NoError(t, err)
	response, err := trusting(t, server, true).Do(request)
	require.NoError(t, err)
	_ = response.Body.Close()
	assert.Empty(t, traceparent)
}
