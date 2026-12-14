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
)

const testPolicy = "version: STSv1\nmode: enforce\nmx: mx.example.test\nmax_age: 86400\n"

// trusting returns the default policy client, trusting server's certificate so a test can reach it.
func trusting(t *testing.T, server *httptest.Server, allowPrivate bool) *http.Client {
	t.Helper()
	client := newPolicyHTTPClient(allowPrivate)
	transport, ok := client.Transport.(*http.Transport)
	require.True(t, ok)
	transport.TLSClientConfig = server.Client().Transport.(*http.Transport).TLSClientConfig.Clone()
	return client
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
	transport, ok := newPolicyHTTPClient(false).Transport.(*http.Transport)
	require.True(t, ok)
	assert.Nil(t, transport.Proxy)
}
