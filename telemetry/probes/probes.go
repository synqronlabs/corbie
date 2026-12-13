// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package probes

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"strings"
	"sync/atomic"
	"time"

	vaultapi "github.com/hashicorp/vault/api"
)

const (
	defaultReadinessTimeout = 2 * time.Second
	defaultShutdownTimeout  = 5 * time.Second
)

// Check is one named readiness dependency. A nil Func is skipped; otherwise a
// non-nil error marks the dependency failed.
type Check struct {
	Name string
	Func func(context.Context) error
}

// Options configures the probe server: readiness gate, dependency checks,
// and per-check timeout. Zero values serve health always-ok and readiness
// based only on the gate and checks.
type Options struct {
	Logger  *slog.Logger
	Ready   func() bool
	Checks  []Check
	Timeout time.Duration
}

// ReadyFlag is an atomic startup gate for readiness. A nil flag reports
// ready so handlers stay safe without explicit initialization.
type ReadyFlag struct {
	ready atomic.Bool
}

// SetReady atomically publishes startup readiness. A nil flag is a no-op.
func (f *ReadyFlag) SetReady(ready bool) {
	if f != nil {
		f.ready.Store(ready)
	}
}

// IsReady reports startup readiness. A nil flag reports ready.
func (f *ReadyFlag) IsReady() bool {
	if f == nil {
		return true
	}
	return f.ready.Load()
}

// Server is a running health/readiness HTTP server. It owns its listener
// goroutine; Errors reports async serve failures and Shutdown stops it.
type Server struct {
	server *http.Server
	errCh  chan error
}

// StartServer listens on addr and serves health/readiness handlers,
// returning the running server or the listen failure. The server runs until
// Shutdown or an async error reported on Errors.
func StartServer(addr string, opts Options) (*Server, error) {
	addr = strings.TrimSpace(addr)
	if addr == "" {
		return nil, fmt.Errorf("probe addr is empty")
	}

	// The probe listener has no request lifetime; it is closed by Shutdown.
	ln, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp", addr)
	if err != nil {
		return nil, fmt.Errorf("probe listen %s: %w", addr, err)
	}

	server := &http.Server{
		Addr:              addr,
		Handler:           Handler(opts),
		ReadHeaderTimeout: 2 * time.Second,
	}
	probeServer := &Server{
		server: server,
		errCh:  make(chan error, 1),
	}

	go func() {
		defer close(probeServer.errCh)
		if err := server.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			probeServer.errCh <- err
		}
	}()

	if opts.Logger != nil {
		opts.Logger.Info("starting probe server", "addr", addr)
	}
	return probeServer, nil
}

// Errors returns async serve failures. A nil server returns a closed
// channel so callers can select without a nil check.
func (s *Server) Errors() <-chan error {
	if s == nil {
		ch := make(chan error)
		close(ch)
		return ch
	}
	return s.errCh
}

// Shutdown gracefully stops the probe server. A nil server is a no-op; a
// nil context uses a bounded default timeout.
func (s *Server) Shutdown(ctx context.Context) error {
	if s == nil || s.server == nil {
		return nil
	}
	if ctx == nil {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(context.Background(), defaultShutdownTimeout)
		defer cancel()
	}
	return s.server.Shutdown(ctx)
}

// Handler returns the probe mux serving /healthz unconditionally-ok and
// /readyz gated on startup readiness plus dependency checks.
func Handler(opts Options) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", HealthHandler())
	mux.HandleFunc("GET /readyz", ReadinessHandler(opts))
	return mux
}

// HealthHandler returns a liveness handler that always reports ok. It
// never checks dependencies; use ReadinessHandler for gated readiness.
func HealthHandler() http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, probeResponse{Status: "ok"})
	}
}

// ReadinessHandler returns a handler that reports ok only when the startup
// gate passes and every dependency check succeeds within the timeout. Failed
// dependency names are listed with a 503 status.
func ReadinessHandler(opts Options) http.HandlerFunc {
	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = defaultReadinessTimeout
	}
	logger := opts.Logger
	if logger == nil {
		logger = slog.Default()
	}

	return func(w http.ResponseWriter, r *http.Request) {
		failed := make([]string, 0)
		if opts.Ready != nil && !opts.Ready() {
			failed = append(failed, "startup")
		}

		for _, check := range opts.Checks {
			if check.Func == nil {
				continue
			}
			name := strings.TrimSpace(check.Name)
			if name == "" {
				name = "dependency"
			}

			ctx, cancel := context.WithTimeout(r.Context(), timeout)
			err := check.Func(ctx)
			cancel()
			if err != nil {
				logger.Warn("readiness check failed", "dependency", name, "err", err)
				failed = append(failed, name)
			}
		}

		if len(failed) > 0 {
			writeJSON(w, http.StatusServiceUnavailable, probeResponse{Status: "not_ready", Failed: failed})
			return
		}
		writeJSON(w, http.StatusOK, probeResponse{Status: "ok"})
	}
}

type probeResponse struct {
	Status string   `json:"status"`
	Failed []string `json:"failed,omitempty"`
}

func writeJSON(w http.ResponseWriter, status int, body probeResponse) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	//nolint:errchkjson // Response headers are already committed; a write failure is not recoverable here.
	_ = json.NewEncoder(w).Encode(body)
}

// Named builds a Check from a name and function. An empty name maps to a
// generic dependency label at serve time.
func Named(name string, fn func(context.Context) error) Check {
	return Check{Name: name, Func: fn}
}

// Database builds a readiness check around a ping function. A nil ping
// fails the check instead of panicking.
func Database(ping func(context.Context) error) Check {
	return Named("database", func(ctx context.Context) error {
		if ping == nil {
			return fmt.Errorf("database ping is not configured")
		}
		return ping(ctx)
	})
}

type natsConnection interface {
	IsConnected() bool
}

type natsConsumerHealth interface {
	ConsumerHealth() error
}

// NATS builds a readiness check around client connectivity, including
// consumer health when the client exposes it. A nil client fails the check.
func NATS(client natsConnection) Check {
	return Named("nats", func(context.Context) error {
		if client == nil {
			return fmt.Errorf("nats client is not configured")
		}
		if !client.IsConnected() {
			return fmt.Errorf("nats is not connected")
		}
		if health, ok := client.(natsConsumerHealth); ok {
			if err := health.ConsumerHealth(); err != nil {
				return err
			}
		}
		return nil
	})
}

// Directory builds a readiness check that the path exists and is a
// directory. An empty path fails the check.
func Directory(name, path string) Check {
	return Named(name, func(context.Context) error {
		path = strings.TrimSpace(path)
		if path == "" {
			return fmt.Errorf("path is empty")
		}
		info, err := os.Stat(path)
		if err != nil {
			return err
		}
		if !info.IsDir() {
			return fmt.Errorf("%s is not a directory", path)
		}
		return nil
	})
}

// VaultToken builds a readiness check that the Vault client token is valid
// via a self lookup. A nil client fails the check.
func VaultToken(client *vaultapi.Client) Check {
	return Named("vault", func(ctx context.Context) error {
		if client == nil {
			return fmt.Errorf("vault client is not configured")
		}
		if _, err := client.Logical().ReadWithContext(ctx, "auth/token/lookup-self"); err != nil {
			return fmt.Errorf("vault token lookup: %w", err)
		}
		return nil
	})
}

// DNSNS builds a readiness check that a zone has NS records. An empty zone
// fails the check.
func DNSNS(name, zone string) Check {
	return Named(name, func(ctx context.Context) error {
		zone = strings.TrimSpace(zone)
		if zone == "" {
			return fmt.Errorf("dns zone is empty")
		}
		if _, err := net.DefaultResolver.LookupNS(ctx, zone); err != nil {
			return err
		}
		return nil
	})
}
