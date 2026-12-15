// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package submission

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"net/smtp"
	"net/textproto"
	"strings"
)

// smtpReply is the SMTP server's answer that decided an HTTPS submission: the final reply to DATA
// when the message was accepted, or the first refusal.
type smtpReply struct {
	code     int
	enhanced string
	message  string
}

// relayRequest is one HTTPS submission as the SMTP transaction it becomes.
type relayRequest struct {
	remote   *net.TCPAddr
	username string
	password string
	from     string
	to       []string
	body     io.Reader
}

// errBodyRead reports that the request body could not be read to its end. The transaction is
// abandoned before the end-of-data marker, so nothing is accepted.
var errBodyRead = errors.New("read request body")

// relay runs req as one SMTP session over an in-memory connection to the submission server. A
// refusal from the server is returned as a reply, not an error; an error means the session broke
// before the server answered, and the message was not accepted.
func (h *httpsEndpoint) relay(ctx context.Context, req relayRequest) (smtpReply, error) {
	conn, err := h.pipe.dial(ctx, req.remote)
	if err != nil {
		return smtpReply{}, fmt.Errorf("dial submission session: %w", err)
	}
	// Closing the connection is how a cancelled request, or a body that fails partway, abandons
	// the transaction: the server sees the session end inside DATA and accepts nothing.
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	defer func() { _ = conn.Close() }()

	client, err := smtp.NewClient(conn, h.domain)
	if err != nil {
		return replyOrError(err)
	}
	if err := h.openSession(client, req); err != nil {
		return replyOrError(err)
	}
	if err := client.Mail(req.from); err != nil {
		return replyOrError(err)
	}
	for _, recipient := range req.to {
		if err := client.Rcpt(recipient); err != nil {
			return replyOrError(err)
		}
	}
	reply, err := sendData(client.Text, req.body)
	if err != nil {
		return replyOrError(err)
	}
	_ = client.Quit()
	return reply, nil
}

// openSession greets the server, starts TLS, and authenticates with the request's credentials.
func (h *httpsEndpoint) openSession(client *smtp.Client, req relayRequest) error {
	if err := client.Hello(addressLiteral(req.remote)); err != nil {
		return err
	}
	clientTLS, err := pipeClientTLS(h.smtpTLS, h.domain)
	if err != nil {
		return err
	}
	if err := client.StartTLS(clientTLS); err != nil {
		return err
	}
	return client.Auth(smtp.PlainAuth("", req.username, req.password, h.domain))
}

// sendData transfers body with DATA and returns the server's final reply. net/smtp's own Data
// writer discards that reply, which carries the message reference.
func sendData(text *textproto.Conn, body io.Reader) (smtpReply, error) {
	id, err := text.Cmd("DATA")
	if err != nil {
		return smtpReply{}, err
	}
	text.StartResponse(id)
	_, _, err = text.ReadResponse(354)
	text.EndResponse(id)
	if err != nil {
		return smtpReply{}, err
	}
	writer := text.DotWriter()
	if _, err := io.Copy(writer, readErrorMarker{body}); err != nil {
		// Never close the dot writer here: that would end DATA and submit a truncated message.
		return smtpReply{}, err
	}
	if err := writer.Close(); err != nil {
		return smtpReply{}, err
	}
	code, message, err := text.ReadResponse(250)
	if err != nil {
		return smtpReply{}, err
	}
	return newSMTPReply(code, message), nil
}

// readErrorMarker marks a failure to read the request body, so it is told apart from a failure
// to write to the server.
type readErrorMarker struct{ r io.Reader }

func (m readErrorMarker) Read(p []byte) (int, error) {
	n, err := m.r.Read(p)
	if err != nil && !errors.Is(err, io.EOF) {
		err = fmt.Errorf("%w: %w", errBodyRead, err)
	}
	return n, err
}

// replyOrError turns a server refusal into its reply and returns any other failure as an error.
func replyOrError(err error) (smtpReply, error) {
	var protocolErr *textproto.Error
	if errors.As(err, &protocolErr) {
		return newSMTPReply(protocolErr.Code, protocolErr.Msg), nil
	}
	return smtpReply{}, err
}

// newSMTPReply splits the enhanced status code (RFC 3463) off the reply text. A multiline reply
// keeps only its first line.
func newSMTPReply(code int, message string) smtpReply {
	message, _, _ = strings.Cut(message, "\n")
	reply := smtpReply{code: code, message: strings.TrimSpace(message)}
	if first, rest, ok := strings.Cut(reply.message, " "); ok && isEnhancedCode(first) {
		reply.enhanced, reply.message = first, strings.TrimSpace(rest)
	}
	return reply
}

func isEnhancedCode(value string) bool {
	parts := strings.Split(value, ".")
	if len(parts) != 3 || (parts[0] != "2" && parts[0] != "4" && parts[0] != "5") {
		return false
	}
	for _, part := range parts[1:] {
		if part == "" || len(part) > 3 || strings.Trim(part, "0123456789") != "" {
			return false
		}
	}
	return true
}

// addressLiteral is the address literal (RFC 5321 section 4.1.3) the session greets with, so the
// Received header names the HTTP client.
func addressLiteral(remote *net.TCPAddr) string {
	if remote == nil || remote.IP == nil {
		return "[127.0.0.1]"
	}
	if ip4 := remote.IP.To4(); ip4 != nil {
		return "[" + ip4.String() + "]"
	}
	return "[IPv6:" + remote.IP.String() + "]"
}

// pipeClientTLS is the TLS configuration of the HTTPS endpoint's side of the in-memory session.
// The peer is this process's own SMTP server at the other end of a net.Pipe, so the session trusts
// exactly the certificate that server presents now and nothing else, and verifies the handshake
// against it as any client would. It is read on every session because the certificate rotates.
func pipeClientTLS(server *tls.Config, domain string) (*tls.Config, error) {
	leaf, err := currentLeaf(server, domain)
	if err != nil {
		return nil, err
	}
	roots := x509.NewCertPool()
	roots.AddCert(leaf)
	name := domain
	if leaf.VerifyHostname(domain) != nil {
		if len(leaf.DNSNames) == 0 {
			return nil, errors.New("submission certificate names no host")
		}
		name = leaf.DNSNames[0]
	}
	return &tls.Config{RootCAs: roots, ServerName: name, MinVersion: tls.VersionTLS12}, nil
}

// currentLeaf returns the certificate the SMTP server presents for domain.
func currentLeaf(server *tls.Config, domain string) (*x509.Certificate, error) {
	var certificate *tls.Certificate
	switch {
	case server == nil:
		return nil, errors.New("submission tls is not configured")
	case server.GetCertificate != nil:
		current, err := server.GetCertificate(&tls.ClientHelloInfo{ServerName: domain})
		if err != nil {
			return nil, fmt.Errorf("read the submission certificate: %w", err)
		}
		certificate = current
	case len(server.Certificates) > 0:
		certificate = &server.Certificates[0]
	}
	if certificate == nil || len(certificate.Certificate) == 0 {
		return nil, errors.New("submission tls has no certificate")
	}
	if certificate.Leaf != nil {
		return certificate.Leaf, nil
	}
	leaf, err := x509.ParseCertificate(certificate.Certificate[0])
	if err != nil {
		return nil, fmt.Errorf("parse the submission certificate: %w", err)
	}
	return leaf, nil
}
