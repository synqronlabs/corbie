// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package rawmessage

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"uuid"

	"github.com/golang-jwt/jwt/v5"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"corbie.sh/config"
	rawmessage "corbie.sh/rawtoken"
	"corbie.sh/store/objectkey"
	"corbie.sh/store/spool"
	"corbie.sh/testutil/spooltest"
)

func TestServeMessageSuccess(t *testing.T) {
	service, token, body := testRawMessageService(t, rawmessage.Claims{})

	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/messages/task-1.eml", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	rec := httptest.NewRecorder()

	service.routes().ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code)
	assert.Equal(t, "message/rfc822", rec.Header().Get("Content-Type"))
	assert.Equal(t, `attachment; filename="task-1.eml"`, rec.Header().Get("Content-Disposition"))
	assert.Equal(t, "private, no-store", rec.Header().Get("Cache-Control"))
	assert.Equal(t, "nosniff", rec.Header().Get("X-Content-Type-Options"))
	assert.Equal(t, body, rec.Body.Bytes())
}

func TestServeMessageRejectsMissingBearer(t *testing.T) {
	service, _, _ := testRawMessageService(t, rawmessage.Claims{})
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/messages/task-1.eml", nil)
	rec := httptest.NewRecorder()

	service.routes().ServeHTTP(rec, req)

	assert.Equal(t, http.StatusUnauthorized, rec.Code)
	assert.NotContains(t, rec.Body.String(), testRawMessageSecret)
}

func TestServeMessageRejectsExpiredToken(t *testing.T) {
	service, token, _ := testRawMessageService(t, rawmessage.Claims{
		ExpiresAt: jwt.NewNumericDate(time.Now().Add(-time.Minute)),
		NotBefore: jwt.NewNumericDate(time.Now().Add(-2 * time.Minute)),
		IssuedAt:  jwt.NewNumericDate(time.Now().Add(-2 * time.Minute)),
	})
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/messages/task-1.eml", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	rec := httptest.NewRecorder()

	service.routes().ServeHTTP(rec, req)

	assert.Equal(t, http.StatusUnauthorized, rec.Code)
}

func TestServeMessageRejectsUnknownKID(t *testing.T) {
	service, token, _ := testRawMessageServiceWithKID(t, "unknown", rawmessage.Claims{})
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/messages/task-1.eml", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	rec := httptest.NewRecorder()

	service.routes().ServeHTTP(rec, req)

	assert.Equal(t, http.StatusUnauthorized, rec.Code)
}

func TestServeMessageRejectsTaskMismatch(t *testing.T) {
	service, token, _ := testRawMessageService(t, rawmessage.Claims{})
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/messages/other-task.eml", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	rec := httptest.NewRecorder()

	service.routes().ServeHTTP(rec, req)

	assert.Equal(t, http.StatusForbidden, rec.Code)
}

func TestServeMessageRejectsTraversalSpoolKey(t *testing.T) {
	service, token, _ := testRawMessageService(t, rawmessage.Claims{SpoolKey: "../message.eml"})
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/messages/task-1.eml", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	rec := httptest.NewRecorder()

	service.routes().ServeHTTP(rec, req)

	assert.Equal(t, http.StatusForbidden, rec.Code)
}

func TestServeMessageMissingFile(t *testing.T) {
	service, token, _ := testRawMessageService(t, rawmessage.Claims{SpoolKey: objectkey.SpoolKey(testTenantID, time.Now(), uuid.New())})
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/messages/task-1.eml", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	rec := httptest.NewRecorder()

	service.routes().ServeHTTP(rec, req)

	assert.Equal(t, http.StatusNotFound, rec.Code)
}

func TestServeMessageSizeMismatch(t *testing.T) {
	service, token, _ := testRawMessageService(t, rawmessage.Claims{SizeBytes: 1})
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/messages/task-1.eml", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	rec := httptest.NewRecorder()

	service.routes().ServeHTTP(rec, req)

	assert.Equal(t, http.StatusConflict, rec.Code)
}

func TestServeMessageHashMismatch(t *testing.T) {
	service, token, _ := testRawMessageService(t, rawmessage.Claims{SHA256Hex: strings.Repeat("0", 64)})
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/messages/task-1.eml", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	rec := httptest.NewRecorder()

	service.routes().ServeHTTP(rec, req)

	assert.Equal(t, http.StatusConflict, rec.Code)
}

func TestServeMessageRejectsAnotherWorkspacesKey(t *testing.T) {
	service, token, _ := testRawMessageService(t, rawmessage.Claims{SpoolKey: objectkey.SpoolKey(uuid.New(), time.Now(), uuid.New())})
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/messages/task-1.eml", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	rec := httptest.NewRecorder()

	service.routes().ServeHTTP(rec, req)

	assert.Equal(t, http.StatusForbidden, rec.Code, "a token reads only its own workspace's messages")
}

func TestServeMessageAnswers503WhenTheSpoolIsUnavailable(t *testing.T) {
	service, token, _ := testRawMessageService(t, rawmessage.Claims{})
	logs := captureLogs(service)
	service.messages = brokenStore{statErr: errors.New("nats: no responders")}
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/messages/task-1.eml", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	rec := httptest.NewRecorder()

	service.routes().ServeHTTP(rec, req)

	assert.Equal(t, http.StatusServiceUnavailable, rec.Code)
	assert.NotContains(t, rec.Body.String(), "nats", "the client learns nothing about the cause")
	assertFailureLogged(t, logs.String(), "ERROR", "spool_unavailable", "stat: nats: no responders")
}

func TestServeMessageLogsAnIntegrityMismatch(t *testing.T) {
	service, token, body := testRawMessageService(t, rawmessage.Claims{})
	logs := captureLogs(service)
	object := storedObject(body)
	object.Size++
	service.messages = brokenStore{object: object}
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/messages/task-1.eml", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	rec := httptest.NewRecorder()

	service.routes().ServeHTTP(rec, req)

	assert.Equal(t, http.StatusConflict, rec.Code)
	assertFailureLogged(t, logs.String(), "WARN", "integrity_mismatch", "raw message file size mismatch")
}

// captureLogs sends service's logs to the returned buffer.
func captureLogs(service *Service) *bytes.Buffer {
	var logs bytes.Buffer
	service.logger = slog.New(slog.NewTextHandler(&logs, nil))
	return &logs
}

// assertFailureLogged checks that the completion log names the message, its workspace and
// listener, the outcome, and the cause, at level, and none of the message's content.
func assertFailureLogged(t *testing.T, logs, level, outcome, cause string) {
	t.Helper()
	assert.Contains(t, logs, "level="+level)
	assert.Contains(t, logs, "task_id=task-1")
	assert.Contains(t, logs, "tenant_id="+testTenantID.String())
	assert.Contains(t, logs, "listener_id=22222222-2222-2222-2222-222222222222")
	assert.Contains(t, logs, "outcome="+outcome)
	assert.Contains(t, logs, cause)
	assert.NotContains(t, logs, "Subject: raw", "message content is never logged")
}

func TestServeMessageAnswers503WhenTheReadFailsBeforeAnyByte(t *testing.T) {
	service, token, body := testRawMessageService(t, rawmessage.Claims{})
	logs := captureLogs(service)
	service.messages = brokenStore{object: storedObject(body), getErr: errors.New("nats: timeout")}
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/messages/task-1.eml", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	rec := httptest.NewRecorder()

	service.routes().ServeHTTP(rec, req)

	assert.Equal(t, http.StatusServiceUnavailable, rec.Code)
	assert.Empty(t, rec.Header().Get("Content-Disposition"))
	assert.NotContains(t, rec.Body.String(), "nats", "the client learns nothing about the cause")
	assertFailureLogged(t, logs.String(), "ERROR", "spool_unavailable", "read: nats: timeout")
}

func TestServeMessageAbortsAStreamThatTurnsOutCorrupt(t *testing.T) {
	service, token, body := testRawMessageService(t, rawmessage.Claims{})
	service.messages = brokenStore{object: storedObject(body), partial: body[:10], getErr: jetstream.ErrDigestMismatch}
	server := httptest.NewServer(service.routes())
	t.Cleanup(server.Close)
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, server.URL+"/messages/task-1.eml", nil)
	require.NoError(t, err)
	req.Header.Set("Authorization", "Bearer "+token)

	resp, err := server.Client().Do(req)
	if err == nil {
		_, err = io.ReadAll(resp.Body)
		_ = resp.Body.Close()
	}

	require.Error(t, err, "the client sees a broken response, never a clean one")
}

func TestServeMessageAnswersHEADWithoutTheBody(t *testing.T) {
	service, token, body := testRawMessageService(t, rawmessage.Claims{})
	req := httptest.NewRequestWithContext(t.Context(), http.MethodHead, "/messages/task-1.eml", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	rec := httptest.NewRecorder()

	service.routes().ServeHTTP(rec, req)

	assert.Equal(t, http.StatusOK, rec.Code)
	assert.Equal(t, strconv.Itoa(len(body)), rec.Header().Get("Content-Length"))
	assert.Empty(t, rec.Body.Bytes())
}

// brokenStore describes object, then writes partial and fails with getErr.
type brokenStore struct {
	object  spool.Object
	statErr error
	partial []byte
	getErr  error
}

func (b brokenStore) Stat(context.Context, string) (spool.Object, error) { return b.object, b.statErr }

func (b brokenStore) Get(_ context.Context, _ string, w io.Writer) (spool.Object, error) {
	_, _ = w.Write(b.partial)
	return spool.Object{}, b.getErr
}

func storedObject(body []byte) spool.Object {
	sum := sha256.Sum256(body)
	return spool.Object{Size: int64(len(body)), SHA256: sum[:]}
}

func TestServeMessageMethodNotAllowed(t *testing.T) {
	service, _, _ := testRawMessageService(t, rawmessage.Claims{})
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/messages/task-1.eml", nil)
	rec := httptest.NewRecorder()

	service.routes().ServeHTTP(rec, req)

	assert.Equal(t, http.StatusMethodNotAllowed, rec.Code)
}

func TestProbes(t *testing.T) {
	service, _, _ := testRawMessageService(t, rawmessage.Claims{})
	for _, path := range []string{"/healthz", "/readyz"} {
		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, path, nil)
		rec := httptest.NewRecorder()

		service.routes().ServeHTTP(rec, req)

		assert.Equal(t, http.StatusOK, rec.Code)
	}
}

// testTenantID is the workspace the tests' tokens and stored message belong to.
var testTenantID = uuid.MustParse("11111111-1111-1111-1111-111111111111")

const (
	testSigningKID         = "local-test"
	testRawMessageSecret   = "0123456789abcdef0123456789abcdef"
	testRawMessageIssuer   = "corbie.webhook-egress"
	testRawMessageAudience = "corbie.raw-message"
)

func testRawMessageService(t *testing.T, overrides rawmessage.Claims) (*Service, string, []byte) {
	t.Helper()
	return testRawMessageServiceWithKID(t, testSigningKID, overrides)
}

func testRawMessageServiceWithKID(t *testing.T, kid string, overrides rawmessage.Claims) (*Service, string, []byte) {
	t.Helper()
	body := []byte("From: sender@example.net\r\nTo: inbox@example.com\r\nSubject: raw\r\n\r\nhello")
	path := filepath.Join(t.TempDir(), "message.eml")
	require.NoError(t, os.WriteFile(path, body, 0o600))
	stored := &spooltest.Spool{}
	object, err := stored.PutFile(t.Context(), objectkey.SpoolKey(testTenantID, time.Now(), uuid.New()), path)
	require.NoError(t, err)

	sum := sha256.Sum256(body)
	claims := rawmessage.Claims{
		TaskID:     "task-1",
		TenantID:   testTenantID.String(),
		ListenerID: "22222222-2222-2222-2222-222222222222",
		SpoolKey:   object.Key,
		SizeBytes:  int64(len(body)),
		SHA256Hex:  hex.EncodeToString(sum[:]),
		Issuer:     testRawMessageIssuer,
		Subject:    "task-1",
		Audience:   jwt.ClaimStrings{testRawMessageAudience},
		ExpiresAt:  jwt.NewNumericDate(time.Now().Add(time.Hour)),
		NotBefore:  jwt.NewNumericDate(time.Now().Add(-time.Minute)),
		IssuedAt:   jwt.NewNumericDate(time.Now().Add(-time.Minute)),
		ID:         "token-1",
	}
	applyClaimOverrides(&claims, overrides)

	token := jwt.NewWithClaims(jwt.SigningMethodHS256, claims)
	token.Header["kid"] = kid
	signed, err := token.SignedString([]byte(testRawMessageSecret))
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
		Logger:   slog.New(slog.DiscardHandler),
		Messages: stored.Reader(),
	})
	require.NoError(t, err)
	return service, signed, body
}

func applyClaimOverrides(claims *rawmessage.Claims, overrides rawmessage.Claims) {
	if overrides.TaskID != "" {
		claims.TaskID = overrides.TaskID
	}
	if overrides.TenantID != "" {
		claims.TenantID = overrides.TenantID
	}
	if overrides.ListenerID != "" {
		claims.ListenerID = overrides.ListenerID
	}
	if overrides.SpoolKey != "" {
		claims.SpoolKey = overrides.SpoolKey
	}
	if overrides.SizeBytes != 0 {
		claims.SizeBytes = overrides.SizeBytes
	}
	if overrides.SHA256Hex != "" {
		claims.SHA256Hex = overrides.SHA256Hex
	}
	if overrides.Issuer != "" || overrides.Subject != "" || len(overrides.Audience) > 0 || overrides.ExpiresAt != nil || overrides.NotBefore != nil || overrides.IssuedAt != nil || overrides.ID != "" {
		claims.RegisteredClaims = overrides.RegisteredClaims
	}
}
