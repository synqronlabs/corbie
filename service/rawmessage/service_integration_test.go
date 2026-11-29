//go:build integration

package rawmessage

import (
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

	"github.com/golang-jwt/jwt/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"corbie.sh/config"
	rawmessage "corbie.sh/rawtoken"
)

func TestIntegrationRawMessageServesAuthorizedEMLOverHTTP(t *testing.T) {
	spoolRoot := t.TempDir()
	body := []byte("From: sender@example.net\r\nTo: inbox@example.com\r\nSubject: raw integration\r\n\r\nhello")
	require.NoError(t, os.WriteFile(filepath.Join(spoolRoot, "message.eml"), body, 0o600))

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
		Logger:    slog.New(slog.NewTextHandler(io.Discard, nil)),
		SpoolRoot: spoolRoot,
	})
	require.NoError(t, err)

	server := httptest.NewServer(service.routes())
	t.Cleanup(server.Close)

	token := signedRawMessageToken(t, body)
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

func signedRawMessageToken(t *testing.T, body []byte) string {
	t.Helper()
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
	token := jwt.NewWithClaims(jwt.SigningMethodHS256, claims)
	token.Header["kid"] = testSigningKID
	signed, err := token.SignedString([]byte(testRawMessageSecret))
	require.NoError(t, err)
	return signed
}
