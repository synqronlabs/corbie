// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package kube

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestUpsertCreatesThenUpdatesASecret(t *testing.T) {
	var mu sync.Mutex
	exists := false
	resourceVersion := "1"
	var methods []string
	var writes []map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		methods = append(methods, r.Method)
		assert.Equal(t, "Bearer test-token", r.Header.Get("Authorization"))
		if r.Method == http.MethodGet {
			if !exists {
				http.Error(w, `{"kind":"Status","reason":"NotFound"}`, http.StatusNotFound)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"metadata": map[string]any{"resourceVersion": resourceVersion}})
			return
		}
		var body map[string]any
		require.NoError(t, json.NewDecoder(r.Body).Decode(&body))
		writes = append(writes, body)
		exists = true
		resourceVersion = "2"
		w.WriteHeader(http.StatusCreated)
	}))
	t.Cleanup(server.Close)

	client, err := newClient(server.URL, "corbie", "test-token", server.Client())
	require.NoError(t, err)
	data := Secret{"auth.conf": []byte("authorization {}")}
	require.NoError(t, client.Upsert(context.Background(), "nats-auth-config", data))
	require.NoError(t, client.Upsert(context.Background(), "nats-auth-config", Secret{"auth.conf": []byte("updated")}))

	assert.Equal(t, []string{http.MethodGet, http.MethodPost, http.MethodGet, http.MethodPut}, methods)
	require.Len(t, writes, 2)
	assert.Equal(t, "updated", decodeData(t, writes[1]))
	assert.Equal(t, "2", writes[1]["metadata"].(map[string]any)["resourceVersion"])
}

func TestUpsertRefusesAnEmptyName(t *testing.T) {
	client, err := newClient("https://example.invalid", "corbie", "token", http.DefaultClient)
	require.NoError(t, err)
	require.Error(t, client.Upsert(context.Background(), "", nil))
}

func TestInClusterRequiresTheServiceAccount(t *testing.T) {
	t.Setenv("KUBERNETES_SERVICE_HOST", "")
	t.Setenv("KUBERNETES_SERVICE_PORT", "")
	_, err := InCluster()
	require.Error(t, err)
}

func decodeData(t *testing.T, body map[string]any) string {
	t.Helper()
	raw := body["data"].(map[string]any)["auth.conf"].(string)
	decoded, err := base64.StdEncoding.DecodeString(raw)
	require.NoError(t, err)
	return string(decoded)
}

func TestGetDecodesSecretDataAndReportsMissing(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/namespaces/corbie/secrets/nats-client-credentials" {
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]string{
			"MTA_PASSWORD": base64.StdEncoding.EncodeToString([]byte("secret")),
		}})
	}))
	t.Cleanup(server.Close)
	client, err := newClient(server.URL, "corbie", "token", server.Client())
	require.NoError(t, err)

	data, found, err := client.Get(context.Background(), "nats-client-credentials")
	require.NoError(t, err)
	require.True(t, found)
	assert.Equal(t, "secret", string(data["MTA_PASSWORD"]))

	_, found, err = client.Get(context.Background(), "missing")
	require.NoError(t, err)
	assert.False(t, found)
}
