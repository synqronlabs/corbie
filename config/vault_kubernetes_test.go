// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package config

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	vaultapi "github.com/hashicorp/vault/api"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// kubernetesLogin is one request a fake OpenBao received at auth/<mount>/login.
type kubernetesLogin struct {
	Role string `json:"role"`
	JWT  string `json:"jwt"`
}

// fakeOpenBao answers Kubernetes logins on one mount with a fresh renewable
// token each time, and refuses token renewal so the client must log in again
// when the lease runs out.
type fakeOpenBao struct {
	mount string

	mu     sync.Mutex // guards logins
	logins []kubernetesLogin
}

func (f *fakeOpenBao) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case "/v1/auth/" + f.mount + "/login":
		var login kubernetesLogin
		if err := json.NewDecoder(r.Body).Decode(&login); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		f.mu.Lock()
		f.logins = append(f.logins, login)
		n := len(f.logins)
		f.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"auth":{"client_token":"token-%d","lease_duration":60,"renewable":true}}`, n)
	case "/v1/auth/token/renew-self":
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"errors":["permission denied"]}`))
	default:
		http.NotFound(w, r)
	}
}

func (f *fakeOpenBao) received() []kubernetesLogin {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]kubernetesLogin(nil), f.logins...)
}

func newFakeOpenBaoClient(t *testing.T, fake *fakeOpenBao) *vaultapi.Client {
	t.Helper()
	srv := httptest.NewTestServer(t, fake)
	cfg := vaultapi.DefaultConfig()
	cfg.HttpClient = srv.Client() // sets srv.URL
	cfg.Address = srv.URL
	cfg.MaxRetries = 0
	client, err := vaultapi.NewClient(cfg)
	require.NoError(t, err)
	client.ClearToken()
	return client
}

func writeToken(t *testing.T, path, jwt string) {
	t.Helper()
	require.NoError(t, os.WriteFile(path, []byte(jwt+"\n"), 0o600))
}

func TestLoginKubernetesSecret_ReadsTokenFileOnEveryLogin(t *testing.T) {
	fake := &fakeOpenBao{mount: "k8s-staging"}
	client := newFakeOpenBaoClient(t, fake)
	tokenFile := filepath.Join(t.TempDir(), "token")

	writeToken(t, tokenFile, "jwt-1")
	secret, err := loginKubernetesSecret(t.Context(), client, "corbie-mta", "k8s-staging", tokenFile)
	require.NoError(t, err)
	assert.Equal(t, "token-1", secret.Auth.ClientToken)

	writeToken(t, tokenFile, "jwt-2")
	secret, err = loginKubernetesSecret(t.Context(), client, "corbie-mta", "k8s-staging", tokenFile)
	require.NoError(t, err)
	assert.Equal(t, "token-2", secret.Auth.ClientToken)

	assert.Equal(t, []kubernetesLogin{
		{Role: "corbie-mta", JWT: "jwt-1"},
		{Role: "corbie-mta", JWT: "jwt-2"},
	}, fake.received())
}

func TestLoginKubernetesSecret_DefaultMount(t *testing.T) {
	fake := &fakeOpenBao{mount: "kubernetes"}
	client := newFakeOpenBaoClient(t, fake)
	tokenFile := filepath.Join(t.TempDir(), "token")
	writeToken(t, tokenFile, "jwt-1")

	_, err := loginKubernetesSecret(t.Context(), client, "corbie-mta", "", tokenFile)
	require.NoError(t, err)
	assert.Equal(t, []kubernetesLogin{{Role: "corbie-mta", JWT: "jwt-1"}}, fake.received())
}

func TestLoginKubernetesSecret_Errors(t *testing.T) {
	dir := t.TempDir()
	empty := filepath.Join(dir, "empty")
	require.NoError(t, os.WriteFile(empty, []byte("\n"), 0o600))
	valid := filepath.Join(dir, "token")
	writeToken(t, valid, "jwt-secret-value")

	tests := []struct {
		name      string
		mount     string
		tokenFile string
		wantErr   string
	}{
		{name: "missing token file", mount: "kubernetes", tokenFile: filepath.Join(dir, "missing"), wantErr: "reading service account token"},
		{name: "empty token file", mount: "kubernetes", tokenFile: empty, wantErr: "is empty"},
		{name: "login refused", mount: "other", tokenFile: valid, wantErr: "kubernetes login"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			client := newFakeOpenBaoClient(t, &fakeOpenBao{mount: "kubernetes"})
			_, err := loginKubernetesSecret(t.Context(), client, "corbie-mta", tt.mount, tt.tokenFile)
			require.Error(t, err)
			assert.Contains(t, err.Error(), tt.wantErr)
			assert.NotContains(t, err.Error(), "jwt-secret-value")
		})
	}
}

func TestManagedVaultClient_KubernetesReloginRereadsToken(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		fake := &fakeOpenBao{mount: "k8s-staging"}
		client := newFakeOpenBaoClient(t, fake)
		tokenFile := filepath.Join(t.TempDir(), "token")
		writeToken(t, tokenFile, "jwt-1")

		managed, err := startManagedVaultClient(t.Context(), client, &Bootstrap{
			Env: "production",
			Vault: VaultBoot{
				KubernetesRole:      "corbie-mta",
				KubernetesMountPath: "k8s-staging",
				KubernetesTokenFile: tokenFile,
			},
		})
		require.NoError(t, err)
		assert.Equal(t, "token-1", managed.Client().Token())

		// The kubelet rotates the projected token before the lease runs out.
		writeToken(t, tokenFile, "jwt-2")
		time.Sleep(60 * time.Second)
		synctest.Wait()

		logins := fake.received()
		require.GreaterOrEqual(t, len(logins), 2)
		assert.Equal(t, kubernetesLogin{Role: "corbie-mta", JWT: "jwt-1"}, logins[0])
		assert.Equal(t, kubernetesLogin{Role: "corbie-mta", JWT: "jwt-2"}, logins[1])
		assert.Equal(t, fmt.Sprintf("token-%d", len(logins)), managed.Client().Token())
		require.NoError(t, managed.Close())
	})
}
