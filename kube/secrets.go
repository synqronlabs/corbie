// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

// Package kube is the small slice of the Kubernetes API the in-cluster setup
// command needs: reading and writing named Secrets. It is deliberately not a
// general client.
package kube

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const (
	serviceAccountDir = "/var/run/secrets/kubernetes.io/serviceaccount"
	tokenFile         = "token"
	caFile            = "ca.crt"
	namespaceFile     = "namespace"
)

// Secret is a named Kubernetes Secret's data.
type Secret map[string][]byte

// Client writes Secrets through the in-cluster service account.
type Client struct {
	baseURL   string
	namespace string
	token     string
	http      *http.Client
}

// InCluster returns a Client for the pod's own namespace and service account.
func InCluster() (*Client, error) {
	host := strings.TrimSpace(os.Getenv("KUBERNETES_SERVICE_HOST"))
	port := strings.TrimSpace(os.Getenv("KUBERNETES_SERVICE_PORT"))
	if host == "" || port == "" {
		return nil, fmt.Errorf("kube: not running in a cluster")
	}
	token, err := os.ReadFile(filepath.Join(serviceAccountDir, tokenFile))
	if err != nil {
		return nil, fmt.Errorf("kube: read service account token: %w", err)
	}
	ca, err := os.ReadFile(filepath.Join(serviceAccountDir, caFile))
	if err != nil {
		return nil, fmt.Errorf("kube: read service account CA: %w", err)
	}
	namespace, err := os.ReadFile(filepath.Join(serviceAccountDir, namespaceFile))
	if err != nil {
		return nil, fmt.Errorf("kube: read namespace: %w", err)
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(ca) {
		return nil, fmt.Errorf("kube: service account CA is not valid PEM")
	}
	return newClient("https://"+host+":"+port, strings.TrimSpace(string(namespace)), strings.TrimSpace(string(token)), &http.Client{
		Timeout:   20 * time.Second,
		Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}},
	})
}

func newClient(baseURL, namespace, token string, httpClient *http.Client) (*Client, error) {
	if strings.TrimSpace(baseURL) == "" || strings.TrimSpace(namespace) == "" || strings.TrimSpace(token) == "" {
		return nil, fmt.Errorf("kube: base URL, namespace, and token are required")
	}
	if httpClient == nil {
		return nil, fmt.Errorf("kube: HTTP client is required")
	}
	return &Client{baseURL: strings.TrimRight(baseURL, "/"), namespace: namespace, token: token, http: httpClient}, nil
}

// Get reads a Secret's data. A missing Secret is reported as found=false.
func (c *Client) Get(ctx context.Context, name string) (Secret, bool, error) {
	var out struct {
		Data map[string]string `json:"data"`
	}
	err := c.do(ctx, http.MethodGet, "/api/v1/namespaces/"+c.namespace+"/secrets/"+name, nil, &out)
	if err != nil {
		if isNotFound(err) {
			return nil, false, nil
		}
		return nil, false, err
	}
	secret := make(Secret, len(out.Data))
	for key, value := range out.Data {
		decoded, err := base64.StdEncoding.DecodeString(value)
		if err != nil {
			return nil, false, fmt.Errorf("kube: decode secret %s key %s: %w", name, key, err)
		}
		secret[key] = decoded
	}
	return secret, true, nil
}

// Upsert creates the Secret, or replaces its data when it exists.
func (c *Client) Upsert(ctx context.Context, name string, data Secret) error {
	if strings.TrimSpace(name) == "" {
		return fmt.Errorf("kube: secret name is required")
	}
	resourceVersion, exists, err := c.get(ctx, name)
	if err != nil {
		return err
	}
	body := map[string]any{
		"apiVersion": "v1",
		"kind":       "Secret",
		"metadata":   map[string]any{"name": name},
		"type":       "Opaque",
		"data":       base64Data(data),
	}
	if exists {
		body["metadata"] = map[string]any{"name": name, "resourceVersion": resourceVersion}
	}
	payload, err := json.Marshal(body)
	if err != nil {
		return fmt.Errorf("kube: encode secret %s: %w", name, err)
	}
	method := http.MethodPost
	path := "/api/v1/namespaces/" + c.namespace + "/secrets"
	if exists {
		method = http.MethodPut
		path += "/" + name
	}
	if err := c.do(ctx, method, path, payload, nil); err != nil {
		return fmt.Errorf("kube: write secret %s: %w", name, err)
	}
	return nil
}

func (c *Client) get(ctx context.Context, name string) (resourceVersion string, exists bool, err error) {
	var out struct {
		Metadata struct {
			ResourceVersion string `json:"resourceVersion"`
		} `json:"metadata"`
	}
	err = c.do(ctx, http.MethodGet, "/api/v1/namespaces/"+c.namespace+"/secrets/"+name, nil, &out)
	if err == nil {
		return out.Metadata.ResourceVersion, true, nil
	}
	if isNotFound(err) {
		return "", false, nil
	}
	return "", false, err
}

func (c *Client) do(ctx context.Context, method, path string, body []byte, into any) error {
	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return &statusError{code: resp.StatusCode, body: strings.TrimSpace(string(data))}
	}
	if into != nil && len(data) > 0 {
		if err := json.Unmarshal(data, into); err != nil {
			return fmt.Errorf("decode response: %w", err)
		}
	}
	return nil
}

type statusError struct {
	code int
	body string
}

func (e *statusError) Error() string {
	return fmt.Sprintf("kubernetes API returned %d: %s", e.code, e.body)
}

func isNotFound(err error) bool {
	var status *statusError
	if !errors.As(err, &status) {
		return false
	}
	return status.code == http.StatusNotFound
}

func base64Data(data Secret) map[string]string {
	out := make(map[string]string, len(data))
	for key, value := range data {
		out[key] = base64.StdEncoding.EncodeToString(value)
	}
	return out
}
