// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package connectedapp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/zitadel/oidc/v3/pkg/op"

	db "corbie.sh/store/postgres/gen"
)

// oauthStore is a Store whose client and token reads are fixed, so the OAuth handlers' error
// mapping can be tested without Postgres.
type oauthStore struct {
	Store
	client    db.AppClient
	clientErr error
	deviceErr error
	refresh   db.GetAppTokenByRefreshHashRow
}

func (s *oauthStore) GetAppClientByClientID(context.Context, string) (db.AppClient, error) {
	return s.client, s.clientErr
}

func (s *oauthStore) GetDeviceAuthorizationByDeviceCode(context.Context, []byte) (db.GetDeviceAuthorizationByDeviceCodeRow, error) {
	return db.GetDeviceAuthorizationByDeviceCodeRow{}, s.deviceErr
}

func (s *oauthStore) GetAppTokenByRefreshHash(context.Context, []byte) (db.GetAppTokenByRefreshHashRow, error) {
	return s.refresh, nil
}

func newTestOAuthHandler(t *testing.T, store *oauthStore) (*OAuthHandler, *bytes.Buffer) {
	t.Helper()
	svc, err := NewService(Options{Store: store, Tx: noTx{}, Crypto: op.NewAES256GCMCrypto([32]byte{}, "test")})
	require.NoError(t, err)
	storage, err := NewStorage(store, nil)
	require.NoError(t, err)
	provider, err := NewProvider(storage, ProviderConfig{
		Issuer: "https://api.example.test", DashboardURL: "https://app.example.test", CryptoKeyID: "test",
	})
	require.NoError(t, err)
	var logs bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	h, err := NewOAuthHandler(provider, svc, "https://api.example.test", logger)
	require.NoError(t, err)
	return h, &logs
}

func postForm(t *testing.T, handler http.Handler, body string) (*httptest.ResponseRecorder, map[string]string) {
	t.Helper()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/oauth/endpoint", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	var decoded map[string]string
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &decoded), rec.Body.String())
	return rec, decoded
}

func TestDeviceAuthorizationRefusesAnUnknownOrSuspendedClient(t *testing.T) {
	cases := map[string]*oauthStore{
		"unknown":   {clientErr: pgx.ErrNoRows},
		"suspended": {client: db.AppClient{ClientID: "app-1", Status: "suspended"}},
	}
	for name, store := range cases {
		t.Run(name, func(t *testing.T) {
			h, logs := newTestOAuthHandler(t, store)

			rec, body := postForm(t, h.DeviceAuthorization(), "client_id=app-1&scope=tenant.read")

			assert.Equal(t, http.StatusUnauthorized, rec.Code)
			assert.Equal(t, "invalid_client", body["error"])
			assert.NotContains(t, logs.String(), "level=ERROR", "a client's mistake is not a server error")
		})
	}
}

func TestDeviceAuthorizationAnswersServerErrorWhenTheClientCannotBeRead(t *testing.T) {
	h, logs := newTestOAuthHandler(t, &oauthStore{clientErr: errors.New("pgx: connection refused")})

	rec, body := postForm(t, h.DeviceAuthorization(), "client_id=app-1&scope=tenant.read")

	assert.Equal(t, http.StatusInternalServerError, rec.Code)
	assert.Equal(t, "server_error", body["error"])
	assert.NotContains(t, rec.Body.String(), "connection refused", "the cause is not shown to the app")
	assert.Contains(t, logs.String(), "level=ERROR")
	assert.Contains(t, logs.String(), "connection refused", "the cause is logged for the operator")
	assert.Contains(t, logs.String(), "client_id=app-1")
}

func TestOAuthHandlersAnswerAnUnparsableForm(t *testing.T) {
	h, logs := newTestOAuthHandler(t, &oauthStore{})
	handlers := map[string]http.Handler{
		"device authorization": h.DeviceAuthorization(),
		"token":                h.Token(),
		"revocation":           h.Revocation(),
	}
	for name, handler := range handlers {
		t.Run(name, func(t *testing.T) {
			logs.Reset()

			rec, body := postForm(t, handler, "device_code=secret-code&bad=%zz")

			assert.Equal(t, http.StatusBadRequest, rec.Code)
			assert.Equal(t, "invalid_request", body["error"])
			assert.Contains(t, logs.String(), "level=DEBUG")
			assert.Contains(t, logs.String(), "could not be parsed")
			assert.NotContains(t, logs.String(), "secret-code", "form values are never logged")
		})
	}
}

func TestTokenAnswersServerErrorWhenTheDeviceCodeCannotBeRead(t *testing.T) {
	h, logs := newTestOAuthHandler(t, &oauthStore{deviceErr: errors.New("pgx: connection refused")})
	form := url.Values{
		"grant_type":  {"urn:ietf:params:oauth:grant-type:device_code"},
		"client_id":   {"app-1"},
		"device_code": {"device-code-value"},
	}

	rec, body := postForm(t, h.Token(), form.Encode())

	assert.Equal(t, http.StatusInternalServerError, rec.Code)
	assert.Equal(t, "server_error", body["error"])
	assert.Contains(t, logs.String(), "connection refused")
	assert.NotContains(t, logs.String(), "device-code-value", "the device code is never logged")
}

func TestTokenMapsAnUnknownDeviceCodeToInvalidGrant(t *testing.T) {
	h, logs := newTestOAuthHandler(t, &oauthStore{deviceErr: pgx.ErrNoRows})
	form := url.Values{
		"grant_type":  {"urn:ietf:params:oauth:grant-type:device_code"},
		"client_id":   {"app-1"},
		"device_code": {"device-code-value"},
	}

	rec, body := postForm(t, h.Token(), form.Encode())

	assert.Equal(t, http.StatusBadRequest, rec.Code)
	assert.Equal(t, "invalid_grant", body["error"])
	assert.NotContains(t, logs.String(), "level=ERROR")
}

func TestTokenReportsAFailedRevocationAfterRefreshTokenReuse(t *testing.T) {
	store := &oauthStore{}
	store.refresh.ClientID = "app-1"
	store.refresh.AppToken.RefreshRevokedAt = pgtype.Timestamptz{Valid: true}
	h, logs := newTestOAuthHandler(t, store)
	form := url.Values{
		"grant_type":    {"refresh_token"},
		"client_id":     {"app-1"},
		"refresh_token": {"refresh-token-value"},
	}

	rec, body := postForm(t, h.Token(), form.Encode())

	assert.Equal(t, http.StatusInternalServerError, rec.Code, "the reused token is refused either way")
	assert.Equal(t, "server_error", body["error"])
	assert.Contains(t, logs.String(), "refresh token reuse")
	assert.NotContains(t, logs.String(), "refresh-token-value", "the refresh token is never logged")
}
