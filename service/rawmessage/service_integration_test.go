// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

package rawmessage

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"uuid"

	"github.com/golang-jwt/jwt/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"corbie.sh/config"
	rawmessage "corbie.sh/rawtoken"
	"corbie.sh/store/objectkey"
	"corbie.sh/store/spool"
	"corbie.sh/testutil"
)

func TestIntegrationRawMessageServesAuthorizedEMLOverHTTP(t *testing.T) {
	body := []byte("From: sender@example.net\r\nTo: inbox@example.com\r\nSubject: raw integration\r\n\r\nhello")
	path := filepath.Join(t.TempDir(), "message.eml")
	require.NoError(t, os.WriteFile(path, body, 0o600))
	client := testutil.NewNATSClient(t)
	t.Cleanup(client.Close)
	ctx := context.Background()
	require.NoError(t, spool.CreateBucket(ctx, client.JetStream(), spool.BucketConfig{MaxAge: time.Hour, MaxBytes: 8 << 20, Replicas: 1}))
	stored, err := spool.Open(ctx, client.JetStream())
	require.NoError(t, err)
	object, err := stored.PutFile(ctx, objectkey.SpoolKey(testTenantID, time.Now(), uuid.New()), path)
	require.NoError(t, err)

	service, err := New(Options{
		Config: config.RawMessageHTTP{
			Addr:                   ":0",
			ReadTimeoutSeconds:     1,
			WriteTimeoutSeconds:    1,
			ShutdownTimeoutSeconds: 1,
			TokenIssuer:            testRawMessageIssuer,
			TokenAudience:          testRawMessageAudience,
			MaxPayloadBytes:        25 * 1024 * 1024,
			Signing: config.HMACKeyRing{
				ActiveKID: testSigningKID,
				Keys: []config.HMACKey{
					{KID: testSigningKID, Secret: testRawMessageSecret},
				},
			},
		},
		Logger:   slog.New(slog.NewTextHandler(io.Discard, nil)),
		Messages: stored,
	})
	require.NoError(t, err)

	server := httptest.NewServer(service.routes())
	t.Cleanup(server.Close)

	token := signedRawMessageToken(t, body, object.Key)
	req, err := http.NewRequest(http.MethodGet, server.URL+"/messages/task-1.eml", nil)
	require.NoError(t, err)
	req.Header.Set("Authorization", "Bearer "+token)

	resp, err := server.Client().Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()
	got, err := io.ReadAll(resp.Body)
	require.NoError(t, err)

	require.Equal(t, http.StatusOK, resp.StatusCode)
	assert.Equal(t, "message/rfc822", resp.Header.Get("Content-Type"))
	assert.Equal(t, body, got)
}

func signedRawMessageToken(t *testing.T, body []byte, spoolKey string) string {
	t.Helper()
	sum := sha256.Sum256(body)
	claims := rawmessage.Claims{
		TaskID:     "task-1",
		TenantID:   testTenantID.String(),
		ListenerID: "22222222-2222-2222-2222-222222222222",
		SpoolKey:   spoolKey,
		SizeBytes:  int64(len(body)),
		SHA256Hex:  hex.EncodeToString(sum[:]),
		RegisteredClaims: jwt.RegisteredClaims{
			Issuer:    testRawMessageIssuer,
			Subject:   "task-1",
			Audience:  jwt.ClaimStrings{testRawMessageAudience},
			ExpiresAt: jwt.NewNumericDate(time.Now().Add(time.Hour)),
			NotBefore: jwt.NewNumericDate(time.Now().Add(-time.Minute)),
			IssuedAt:  jwt.NewNumericDate(time.Now().Add(-time.Minute)),
			ID:        "token-1",
		},
	}
	token := jwt.NewWithClaims(jwt.SigningMethodHS256, claims)
	token.Header["kid"] = testSigningKID
	signed, err := token.SignedString([]byte(testRawMessageSecret))
	require.NoError(t, err)
	return signed
}
