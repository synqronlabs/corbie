package rawmessage

import (
	"crypto/sha256"
	"encoding/hex"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"corbie.sh/config"
	rawmessage "corbie.sh/rawtoken"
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
		RegisteredClaims: jwt.RegisteredClaims{
			ExpiresAt: jwt.NewNumericDate(time.Now().Add(-time.Minute)),
			NotBefore: jwt.NewNumericDate(time.Now().Add(-2 * time.Minute)),
			IssuedAt:  jwt.NewNumericDate(time.Now().Add(-2 * time.Minute)),
		},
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
	service, token, _ := testRawMessageService(t, rawmessage.Claims{SpoolKey: "missing.eml"})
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

func TestServeMessageRejectsDirectory(t *testing.T) {
	service, token, _ := testRawMessageService(t, rawmessage.Claims{SpoolKey: "nested"})
	require.NoError(t, os.Mkdir(filepath.Join(service.spoolRoot, "nested"), 0o700))
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/messages/task-1.eml", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	rec := httptest.NewRecorder()

	service.routes().ServeHTTP(rec, req)

	assert.Equal(t, http.StatusConflict, rec.Code)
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

const (
	testSigningKID         = "local-test"
	testRawMessageSecret   = "0123456789abcdef0123456789abcdef"
	testRawMessageIssuer   = "mxraven.webhook-egress"
	testRawMessageAudience = "mxraven.raw-message"
)

func testRawMessageService(t *testing.T, overrides rawmessage.Claims) (*Service, string, []byte) {
	t.Helper()
	return testRawMessageServiceWithKID(t, testSigningKID, overrides)
}

func testRawMessageServiceWithKID(t *testing.T, kid string, overrides rawmessage.Claims) (*Service, string, []byte) {
	t.Helper()
	spoolRoot := t.TempDir()
	body := []byte("From: sender@example.net\r\nTo: inbox@example.com\r\nSubject: raw\r\n\r\nhello")
	require.NoError(t, os.WriteFile(filepath.Join(spoolRoot, "message.eml"), body, 0o600))

	sum := sha256.Sum256(body)
	claims := rawmessage.Claims{
		TaskID:     "task-1",
		TenantID:   "11111111-1111-1111-1111-111111111111",
		ListenerID: "22222222-2222-2222-2222-222222222222",
		SpoolKey:   "message.eml",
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
		Logger:    slog.New(slog.DiscardHandler),
		SpoolRoot: spoolRoot,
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
