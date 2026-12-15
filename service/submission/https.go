// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package submission

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"mime"
	"net"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
	"time"

	"corbie.sh/telemetry"
)

const (
	// httpsAddr is where the HTTPS submission endpoint listens. It is fixed, like the endpoint
	// itself: there is nothing to configure that SMTP submission does not already configure.
	httpsAddr = ":443"
	// messagesPath is the endpoint's one route.
	messagesPath = "/v1/messages"
	// httpsRetryAfterSeconds is the Retry-After an HTTP client is given for a temporary refusal.
	httpsRetryAfterSeconds = 60
	// httpsShutdownTimeout bounds how long in-flight submissions may finish after shutdown begins.
	httpsShutdownTimeout = 30 * time.Second
	// httpsBodyTimeout bounds reading one request's body. It matches the SMTP server's own bound on
	// DATA, so an upload the server would accept is never cut short here.
	httpsBodyTimeout = 10 * time.Minute
	// httpsRefusalDrainTimeout bounds how long a refused request's unread body is drained so the
	// connection can be reused. A client that stops sending loses only its connection.
	httpsRefusalDrainTimeout = 5 * time.Second
)

// httpsEndpoint accepts a raw RFC 5322 message over HTTPS for clients that cannot speak SMTP. Each
// request becomes one SMTP session with the submission server over an in-memory connection, so it
// is authenticated, admitted, routed, signed, and accepted exactly as on port 587, and is answered
// only after the server's final reply: 202 means the message is durably accepted.
type httpsEndpoint struct {
	logger *slog.Logger
	domain string
	pipe   *pipeListener
	// smtpTLS is the SMTP server's own configuration, whose certificate the in-memory session
	// verifies; serverTLS is the HTTPS listener's.
	smtpTLS   *tls.Config
	serverTLS *tls.Config
}

func newHTTPSEndpoint(logger *slog.Logger, domain string, serverTLS *tls.Config) *httpsEndpoint {
	tlsConfig := serverTLS.Clone()
	tlsConfig.NextProtos = []string{"h2", "http/1.1"}
	return &httpsEndpoint{
		logger:    logger.With("component", "https_submission"),
		domain:    domain,
		pipe:      newPipeListener(),
		smtpTLS:   serverTLS,
		serverTLS: tlsConfig,
	}
}

// handler routes the endpoint's one operation.
func (h *httpsEndpoint) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST "+messagesPath, h.submit)
	return mux
}

// serve answers HTTPS on listener until ctx ends, then lets in-flight submissions finish and
// returns only once they have, so the relay they use stays open until then. Connections still open
// when the drain deadline passes are closed.
func (h *httpsEndpoint) serve(ctx context.Context, listener net.Listener) error {
	server := &http.Server{
		Handler:           h.handler(),
		TLSConfig:         h.serverTLS,
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       2 * time.Minute,
		ErrorLog:          slog.NewLogLogger(h.logger.Handler(), slog.LevelWarn),
		BaseContext:       func(net.Listener) context.Context { return context.WithoutCancel(ctx) },
	}
	drained := make(chan struct{})
	stop := context.AfterFunc(ctx, func() {
		defer close(drained)
		shutdownCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), httpsShutdownTimeout)
		defer cancel()
		if err := server.Shutdown(shutdownCtx); err != nil {
			h.logger.Warn("https submission shutdown did not finish in time; closing the remaining connections", "err", err)
			_ = server.Close()
		}
	})
	err := server.ServeTLS(listener, "", "")
	if !stop() {
		// Shutdown has begun, which is also what ended ServeTLS: wait for it to drain.
		<-drained
	}
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return fmt.Errorf("serve https submission: %w", err)
}

// submit relays one message and answers with the server's decision.
func (h *httpsEndpoint) submit(w http.ResponseWriter, r *http.Request) {
	if err := h.answer(w, r); err != nil {
		// The decision is already made; the client only missed hearing it.
		telemetry.LoggerWithTrace(h.logger, r.Context()).Debug("failed to write https submission response", "err", err)
	}
}

// answer relays the request and writes the server's decision. Reading the body is bounded as the
// SMTP server bounds DATA, and a refusal bounds the drain of whatever body is left unread, so a
// client that stops sending cannot hold the connection.
func (h *httpsEndpoint) answer(w http.ResponseWriter, r *http.Request) error {
	controller := http.NewResponseController(w)
	_ = controller.SetReadDeadline(time.Now().Add(httpsBodyTimeout))
	refuse := func(problem httpProblem) error {
		_ = controller.SetReadDeadline(time.Now().Add(httpsRefusalDrainTimeout))
		return writeProblem(w, problem)
	}
	req, problem := parseSubmission(r)
	if problem != nil {
		return refuse(*problem)
	}
	reply, err := h.relay(r.Context(), req)
	if err != nil {
		if errors.Is(err, errBodyRead) || r.Context().Err() != nil {
			// The client stopped sending or went away; nothing was accepted.
			return refuse(httpProblem{status: http.StatusBadRequest, code: "incomplete_body", detail: "the request body ended before it was read in full; nothing was accepted"})
		}
		telemetry.LoggerWithTrace(h.logger, r.Context()).Error("https submission session failed; the client may retry", "err", err)
		return refuse(httpProblem{status: http.StatusServiceUnavailable, code: "submission_unavailable", detail: "the message was not accepted; retry later", retry: true})
	}
	if reply.code != 250 {
		return refuse(problemForReply(reply))
	}
	writeJSONHeaders(w, http.StatusAccepted)
	if err := json.NewEncoder(w).Encode(acceptedResponse{MessageRef: messageRefFromReply(reply.message)}); err != nil {
		return fmt.Errorf("write accepted response: %w", err)
	}
	return nil
}

// parseSubmission reads the credentials, envelope, and client address of a submission. The body
// is left unread: it streams to the server.
func parseSubmission(r *http.Request) (relayRequest, *httpProblem) {
	username, password, ok := r.BasicAuth()
	if !ok || username == "" {
		return relayRequest{}, &httpProblem{status: http.StatusUnauthorized, code: "authentication_required", detail: "authenticate with the listener credential as HTTP Basic"}
	}
	mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mediaType != "message/rfc822" {
		return relayRequest{}, &httpProblem{status: http.StatusUnsupportedMediaType, code: "unsupported_media_type", detail: "send the message as Content-Type: message/rfc822"}
	}
	query := r.URL.Query()
	if !query.Has("from") {
		return relayRequest{}, &httpProblem{status: http.StatusBadRequest, code: "invalid_envelope", detail: "the from query parameter is required; leave it empty for a null sender"}
	}
	to := query["to"]
	if len(to) == 0 {
		return relayRequest{}, &httpProblem{status: http.StatusBadRequest, code: "invalid_envelope", detail: "at least one to query parameter is required"}
	}
	from := query.Get("from")
	for _, address := range append([]string{from}, to...) {
		if strings.ContainsAny(address, "\r\n<>") {
			return relayRequest{}, &httpProblem{status: http.StatusBadRequest, code: "invalid_envelope", detail: "envelope addresses must be bare addresses without angle brackets or line breaks"}
		}
	}
	return relayRequest{
		remote: remoteTCPAddr(r.RemoteAddr), username: username, password: password,
		from: from, to: to, body: r.Body,
	}, nil
}

// remoteTCPAddr parses the HTTP client's address, which source admission and the Received header
// read from the SMTP session.
func remoteTCPAddr(remoteAddr string) *net.TCPAddr {
	addrPort, err := netip.ParseAddrPort(remoteAddr)
	if err != nil {
		return nil
	}
	return net.TCPAddrFromAddrPort(addrPort)
}

// messageRefFromReply extracts the message reference the server adds to its success reply.
func messageRefFromReply(message string) string {
	for field := range strings.FieldsSeq(message) {
		if ref, ok := strings.CutPrefix(field, "message_ref="); ok {
			return ref
		}
	}
	return ""
}

// acceptedResponse is the body of a 202.
type acceptedResponse struct {
	MessageRef string `json:"message_ref"`
}

// httpProblem is a refusal: an HTTP status, a stable code, and the detail a person reads.
type httpProblem struct {
	status int
	code   string
	detail string
	retry  bool
	reply  *smtpReply
}

// problemBody is the JSON body of a refusal. smtp is the server's own reply when it made the
// decision.
type problemBody struct {
	Code   string        `json:"code"`
	Detail string        `json:"detail"`
	SMTP   *smtpReplyDoc `json:"smtp,omitempty"`
}

type smtpReplyDoc struct {
	Code         int    `json:"code"`
	EnhancedCode string `json:"enhanced_code,omitempty"`
	Message      string `json:"message"`
}

// problemForReply maps an SMTP refusal to an HTTP status. A temporary refusal is retryable with
// the same request; a permanent one is not.
func problemForReply(reply smtpReply) httpProblem {
	problem := httpProblem{detail: reply.message, reply: &reply}
	switch {
	case reply.code == 535 || reply.code == 530:
		problem.status, problem.code = http.StatusUnauthorized, "authentication_failed"
	case reply.code/100 == 4 && reply.enhanced == "4.7.0":
		problem.status, problem.code, problem.retry = http.StatusTooManyRequests, "rate_limited", true
	case reply.code/100 == 4:
		problem.status, problem.code, problem.retry = http.StatusServiceUnavailable, "temporarily_refused", true
	case reply.enhanced == "5.3.4":
		problem.status, problem.code = http.StatusRequestEntityTooLarge, "message_too_large"
	case strings.HasPrefix(reply.enhanced, "5.7."):
		problem.status, problem.code = http.StatusForbidden, "not_permitted"
	default:
		problem.status, problem.code = http.StatusUnprocessableEntity, "rejected"
	}
	return problem
}

func writeProblem(w http.ResponseWriter, problem httpProblem) error {
	if problem.status == http.StatusUnauthorized {
		w.Header().Set("WWW-Authenticate", `Basic realm="corbie-submission", charset="UTF-8"`)
	}
	if problem.retry {
		w.Header().Set("Retry-After", strconv.Itoa(httpsRetryAfterSeconds))
	}
	body := problemBody{Code: problem.code, Detail: problem.detail}
	if problem.reply != nil {
		body.SMTP = &smtpReplyDoc{Code: problem.reply.code, EnhancedCode: problem.reply.enhanced, Message: problem.reply.message}
	}
	writeJSONHeaders(w, problem.status)
	if err := json.NewEncoder(w).Encode(body); err != nil {
		return fmt.Errorf("write %d response: %w", problem.status, err)
	}
	return nil
}

func writeJSONHeaders(w http.ResponseWriter, status int) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
}
