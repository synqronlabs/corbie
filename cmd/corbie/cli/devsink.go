// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package cli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/textproto"
	"strings"
	"sync"
	"time"
)

const devSinkService = "dev-sink"

// devSink is the local negative-delivery target. It accepts SMTP and exposes an HTTP control
// endpoint so a developer can switch a test destination between accepting, rejecting, temp-failing,
// and dropping mail without restarting the stack. It also records webhook-shaped POSTs.
type devSink struct {
	mu       sync.Mutex
	mode     string
	code     int
	enhanced string
	message  string
	messages []devSinkMessage
	webhooks []devSinkWebhook
}

type devSinkMessage struct {
	From   string    `json:"from"`
	To     []string  `json:"to"`
	Body   string    `json:"body"`
	Status string    `json:"status"`
	At     time.Time `json:"at"`
}

type devSinkWebhook struct {
	Method  string              `json:"method"`
	Path    string              `json:"path"`
	Headers map[string][]string `json:"headers"`
	Body    string              `json:"body"`
	At      time.Time           `json:"at"`
}

func devSinkCommand() Command {
	return Command{Name: devSinkService, Summary: "local SMTP and webhook sink for negative delivery tests", Run: runDevSink}
}

func runDevSink(ctx context.Context, env Env, args []string) error {
	fs := flag.NewFlagSet(devSinkService, flag.ContinueOnError)
	smtpAddr := fs.String("smtp-addr", ":2525", "SMTP listen address")
	httpAddr := fs.String("http-addr", ":8080", "HTTP control listen address")
	if err := ParseFlags(fs, args); err != nil {
		return err
	}
	sink := &devSink{mode: "accept", code: 250, enhanced: "2.0.0", message: "accepted"}

	var listenConfig net.ListenConfig
	smtpListener, err := listenConfig.Listen(ctx, "tcp", *smtpAddr)
	if err != nil {
		return fmt.Errorf("listen smtp: %w", err)
	}
	defer func() { _ = smtpListener.Close() }()
	go sink.acceptSMTP(ctx, smtpListener)

	server := &http.Server{Addr: *httpAddr, Handler: sink.httpHandler(), ReadHeaderTimeout: 5 * time.Second}
	go func() {
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		_ = server.Shutdown(shutdownCtx)
	}()
	if err := server.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return fmt.Errorf("listen http: %w", err)
	}
	return nil
}

func (s *devSink) acceptSMTP(ctx context.Context, listener net.Listener) {
	for {
		conn, err := listener.Accept()
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			continue
		}
		go s.serveSMTP(ctx, conn)
	}
}

func (s *devSink) serveSMTP(ctx context.Context, conn net.Conn) {
	defer func() { _ = conn.Close() }()
	tp := textproto.NewConn(conn)
	if err := tp.PrintfLine("220 corbie-dev-sink ESMTP"); err != nil {
		return
	}
	var from string
	var recipients []string
	for {
		if ctx.Err() != nil {
			return
		}
		line, err := tp.ReadLine()
		if err != nil {
			return
		}
		command, argument, _ := strings.Cut(line, " ")
		switch strings.ToUpper(command) {
		case "EHLO", "HELO":
			_ = tp.PrintfLine("250-corbie-dev-sink")
			_ = tp.PrintfLine("250 8BITMIME")
		case "MAIL":
			from = addressArgument(argument)
			_ = tp.PrintfLine("250 2.1.0 OK")
		case "RCPT":
			recipients = append(recipients, addressArgument(argument))
			_ = tp.PrintfLine("250 2.1.5 OK")
		case "DATA":
			_ = tp.PrintfLine("354 End data with <CR><LF>.<CR><LF>")
			body, err := tp.ReadDotBytes()
			if err != nil {
				return
			}
			status, code, enhanced, message := s.deliveryResult()
			s.record(devSinkMessage{From: from, To: recipients, Body: string(body), Status: status, At: time.Now().UTC()})
			_ = tp.PrintfLine("%d %s %s", code, enhanced, message)
			if code >= 400 {
				return
			}
			from, recipients = "", nil
		case "RSET":
			from, recipients = "", nil
			_ = tp.PrintfLine("250 2.0.0 Reset")
		case "NOOP":
			_ = tp.PrintfLine("250 2.0.0 OK")
		case "QUIT":
			_ = tp.PrintfLine("221 2.0.0 Bye")
			return
		default:
			_ = tp.PrintfLine("250 2.0.0 OK")
		}
	}
}

func addressArgument(argument string) string {
	_, value, ok := strings.Cut(argument, ":")
	if !ok {
		return strings.TrimSpace(argument)
	}
	return strings.Trim(strings.TrimSpace(value), "<>")
}

func (s *devSink) deliveryResult() (status string, code int, enhanced, message string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch s.mode {
	case "reject":
		return "rejected", 550, "5.7.1", "rejected by the Corbie development sink"
	case "tempfail":
		return "deferred", 451, "4.7.1", "temporary failure from the Corbie development sink"
	case "drop":
		return "dropped", 250, "2.0.0", "accepted and discarded by the Corbie development sink"
	default:
		return "accepted", 250, "2.0.0", "accepted by the Corbie development sink"
	}
}

func (s *devSink) record(message devSinkMessage) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.messages) >= 100 {
		s.messages = s.messages[1:]
	}
	s.messages = append(s.messages, message)
}

func (s *devSink) httpHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "ok\n") })
	mux.HandleFunc("/control", s.control)
	mux.HandleFunc("/messages", s.listMessages)
	mux.HandleFunc("/webhooks", s.webhook)
	return mux
}

type devSinkControl struct {
	Mode     string `json:"mode"`
	Code     int    `json:"code,omitempty"`
	Enhanced string `json:"enhanced,omitempty"`
	Message  string `json:"message,omitempty"`
}

func (s *devSink) control(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet {
		s.mu.Lock()
		state := devSinkControl{Mode: s.mode, Code: s.code, Enhanced: s.enhanced, Message: s.message}
		s.mu.Unlock()
		writeJSON(w, state)
		return
	}
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var request devSinkControl
	if err := json.NewDecoder(io.LimitReader(r.Body, 64<<10)).Decode(&request); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	request.Mode = strings.ToLower(strings.TrimSpace(request.Mode))
	switch request.Mode {
	case "accept", "reject", "tempfail", "drop":
	default:
		http.Error(w, "mode must be accept, reject, tempfail, or drop", http.StatusBadRequest)
		return
	}
	s.mu.Lock()
	s.mode = request.Mode
	s.code, s.enhanced, s.message = request.Code, request.Enhanced, request.Message
	s.mu.Unlock()
	writeJSON(w, request)
}

func (s *devSink) listMessages(w http.ResponseWriter, _ *http.Request) {
	s.mu.Lock()
	messages := append([]devSinkMessage(nil), s.messages...)
	s.mu.Unlock()
	writeJSON(w, messages)
}

func (s *devSink) webhook(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet {
		s.mu.Lock()
		webhooks := append([]devSinkWebhook(nil), s.webhooks...)
		s.mu.Unlock()
		writeJSON(w, webhooks)
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	hook := devSinkWebhook{Method: r.Method, Path: r.URL.Path, Headers: r.Header, Body: string(body), At: time.Now().UTC()}
	s.mu.Lock()
	if len(s.webhooks) >= 100 {
		s.webhooks = s.webhooks[1:]
	}
	s.webhooks = append(s.webhooks, hook)
	s.mu.Unlock()
	w.WriteHeader(http.StatusNoContent)
}

func writeJSON(w http.ResponseWriter, value any) {
	w.Header().Set("Content-Type", "application/json")
	payload, err := json.Marshal(value)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	payload = append(payload, '\n')
	if _, err := w.Write(payload); err != nil {
		return
	}
}
