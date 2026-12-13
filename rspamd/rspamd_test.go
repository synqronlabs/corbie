// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package rspamd_test

import (
	"bytes"
	"context"
	"encoding/pem"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"corbie.sh/rspamd"
)

func TestClientScanSendsHeadersAndParsesVerdict(t *testing.T) {
	rawMIME := []byte("From: sender@example.com\r\nTo: recipient@example.com\r\n\r\nhello\r\n")

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, http.MethodPost, r.Method)
		assert.Equal(t, "/checkv2", r.URL.Path)
		assert.Equal(t, "message/rfc822", r.Header.Get("Content-Type"))
		assert.Equal(t, "tenant-id:listener-id", r.Header.Get("User"))
		assert.Equal(t, "bounce@example.com", r.Header.Get("From"))
		assert.Equal(t, []string{"recipient@example.com", "second@example.com"}, r.Header.Values("Rcpt"))
		assert.Equal(t, "203.0.113.9", r.Header.Get("IP"))
		assert.Equal(t, "mx.sender.example", r.Header.Get("Helo"))
		assert.Equal(t, "mail.sender.example", r.Header.Get("Hostname"))
		assert.Equal(t, "queue-123", r.Header.Get("Queue-Id"))

		body, err := io.ReadAll(r.Body)
		require.NoError(t, err)
		assert.Equal(t, rawMIME, body)

		w.Header().Set("Content-Type", "application/json")
		_, err = w.Write([]byte(`{
			"is_skipped": false,
			"score": 12.3,
			"required_score": 15,
			"action": "add header",
			"symbols": {
				"CLAM_VIRUS": {
					"name": "CLAM_VIRUS",
					"score": 0,
					"metric_score": 0,
					"options": ["Eicar-Signature"]
				}
			},
			"message-id": "abc123",
			"time_real": 0.5,
			"scan_time": 0.6
		}`))
		require.NoError(t, err)
	}))
	t.Cleanup(server.Close)

	client, err := rspamd.New(rspamd.Config{Addr: server.URL + "/"})
	require.NoError(t, err)

	verdict, err := client.Scan(context.Background(), rawMIME, rspamd.ScanRequest{
		User:     "tenant-id:listener-id",
		From:     "bounce@example.com",
		Rcpt:     []string{"recipient@example.com", "", "second@example.com"},
		IP:       "203.0.113.9",
		Helo:     "mx.sender.example",
		Hostname: "mail.sender.example",
		QueueID:  "queue-123",
	})
	require.NoError(t, err)
	require.NotNil(t, verdict)

	assert.Equal(t, 12.3, verdict.Score)
	assert.Equal(t, "add header", verdict.Action)
	assert.Equal(t, "abc123", verdict.MessageID)
	assert.True(t, verdict.IsSpam())
	assert.True(t, verdict.HasMalware())
	assert.Equal(t, []string{"Eicar-Signature"}, verdict.MalwareNames())
}

func TestClientScanReaderStreamsRequestBody(t *testing.T) {
	rawMIME := []byte("From: sender@example.com\r\nTo: recipient@example.com\r\n\r\nhello\r\n")

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		require.NoError(t, err)
		assert.Equal(t, rawMIME, body)

		w.Header().Set("Content-Type", "application/json")
		_, err = w.Write([]byte(`{"is_skipped":false,"score":0,"required_score":15,"action":"no action","symbols":{}}`))
		require.NoError(t, err)
	}))
	t.Cleanup(server.Close)

	client, err := rspamd.New(rspamd.Config{Addr: server.URL})
	require.NoError(t, err)

	verdict, err := client.ScanReader(context.Background(), bytes.NewReader(rawMIME), rspamd.ScanRequest{User: "tenant-id:listener-id"})
	require.NoError(t, err)
	require.NotNil(t, verdict)
	assert.Equal(t, "no action", verdict.Action)
}

func TestClientScanReturnsErrorOnUnexpectedStatus(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "backend unavailable", http.StatusBadGateway)
	}))
	t.Cleanup(server.Close)

	client, err := rspamd.New(rspamd.Config{Addr: server.URL})
	require.NoError(t, err)

	verdict, err := client.Scan(context.Background(), []byte("test"), rspamd.ScanRequest{})
	require.Error(t, err)
	assert.Nil(t, verdict)
	assert.Contains(t, err.Error(), "unexpected status 502")
	assert.Contains(t, err.Error(), "backend unavailable")
}

func TestClientLearnUsesExpectedEndpoints(t *testing.T) {
	tests := []struct {
		name       string
		action     rspamd.LearnAction
		expected   string
		statusCode int
	}{
		{name: "spam", action: rspamd.LearnSpam, expected: "/learnspam", statusCode: http.StatusOK},
		{name: "ham", action: rspamd.LearnHam, expected: "/learnham", statusCode: http.StatusAlreadyReported},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rawMIME := []byte("Subject: learn me\r\n\r\nbody\r\n")

			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				assert.Equal(t, http.MethodPost, r.Method)
				assert.Equal(t, tt.expected, r.URL.Path)
				assert.Equal(t, "message/rfc822", r.Header.Get("Content-Type"))
				assert.Equal(t, "tenant-id:listener-id", r.Header.Get("User"))

				body, err := io.ReadAll(r.Body)
				require.NoError(t, err)
				assert.True(t, bytes.Equal(rawMIME, body))

				w.WriteHeader(tt.statusCode)
			}))
			t.Cleanup(server.Close)

			client, err := rspamd.New(rspamd.Config{ControllerAddr: server.URL + "/"})
			require.NoError(t, err)

			err = client.Learn(context.Background(), rawMIME, tt.action, "tenant-id:listener-id")
			require.NoError(t, err)
		})
	}
}

func TestClientLearnRejectsUnknownAction(t *testing.T) {
	client, err := rspamd.New(rspamd.Config{ControllerAddr: "http://127.0.0.1:11334"})
	require.NoError(t, err)

	err = client.Learn(context.Background(), []byte("test"), rspamd.LearnAction(99), "tenant-id:listener-id")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "unknown action")
}

func TestClientPingProxyAndController(t *testing.T) {
	var paths []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.Path)
		assert.Equal(t, http.MethodGet, r.Method)
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(server.Close)

	client, err := rspamd.New(rspamd.Config{Addr: server.URL + "/", ControllerAddr: server.URL + "/"})
	require.NoError(t, err)

	require.NoError(t, client.PingProxy(context.Background()))
	require.NoError(t, client.PingController(context.Background()))
	assert.Equal(t, []string{"/ping", "/ping"}, paths)
}

func TestClientPingReturnsUnexpectedStatus(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "nope", http.StatusServiceUnavailable)
	}))
	t.Cleanup(server.Close)

	client, err := rspamd.New(rspamd.Config{Addr: server.URL})
	require.NoError(t, err)

	err = client.PingProxy(context.Background())
	require.Error(t, err)
	assert.Contains(t, err.Error(), "unexpected status 503")
	assert.Contains(t, err.Error(), "nope")
}

func TestClientUsesVerifiedTLSAndProtectsControllerCredential(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/learnspam" {
			assert.Equal(t, "controller-test-secret", r.Header.Get("Password"))
		} else {
			assert.Empty(t, r.Header.Get("Password"))
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"symbols":{},"action":"no action"}`))
	}))
	defer server.Close()
	ca := filepath.Join(t.TempDir(), "ca.pem")
	require.NoError(t, os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw}), 0o600))
	cfg := rspamd.Config{Addr: server.URL, ControllerAddr: server.URL, TLSCAFile: ca, ControllerPassword: "controller-test-secret"}
	client, err := rspamd.New(cfg)
	require.NoError(t, err)
	_, err = client.Scan(context.Background(), []byte("message"), rspamd.ScanRequest{User: "tenant:listener"})
	require.NoError(t, err)
	require.NoError(t, client.Learn(context.Background(), []byte("message"), rspamd.LearnSpam, "tenant:listener"))

	cfg.TLSCAFile = ""
	untrusted, err := rspamd.New(cfg)
	require.NoError(t, err)
	require.Error(t, untrusted.PingProxy(context.Background()))
	cfg.ControllerAddr = "http://localhost:11334"
	_, err = rspamd.New(cfg)
	require.ErrorContains(t, err, "credentials require HTTPS")
	cfg.ControllerPassword = ""
	cfg.TLSCAFile = ca
	_, err = rspamd.New(cfg)
	require.ErrorContains(t, err, "requires HTTPS endpoints")
	cfg.ControllerAddr = server.URL
	cfg.TLSCAFile = filepath.Join(t.TempDir(), "missing.pem")
	_, err = rspamd.New(cfg)
	require.ErrorContains(t, err, "read CA file")
}

func TestClientDoesNotFollowControllerRedirect(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/learnspam" {
			http.Redirect(w, r, "/unexpected", http.StatusTemporaryRedirect)
			return
		}
		t.Error("controller redirect was followed")
	}))
	defer server.Close()
	client, err := rspamd.New(rspamd.Config{ControllerAddr: server.URL})
	require.NoError(t, err)
	require.ErrorContains(t, client.Learn(context.Background(), []byte("message"), rspamd.LearnSpam, "tenant:listener"), "unexpected status 307")
}

func TestClientTreatsAntivirusFailureAsAnError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"action":"no action","symbols":{"CLAM_VIRUS_FAIL":{"options":["internal backend error"]}}}`))
	}))
	defer server.Close()
	client, err := rspamd.New(rspamd.Config{Addr: server.URL})
	require.NoError(t, err)
	verdict, err := client.Scan(context.Background(), []byte("message"), rspamd.ScanRequest{})
	require.ErrorContains(t, err, "antivirus scan unavailable")
	assert.Nil(t, verdict)
	assert.NotContains(t, err.Error(), "internal backend error")
}
