// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package submission

import (
	"context"
	"fmt"
	"io/fs"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"
	"testing/iotest"
	"time"

	"uuid"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	ravenio "github.com/synqronlabs/raven/io"
	"github.com/synqronlabs/raven/mail"
	ravenserver "github.com/synqronlabs/raven/server"
	"go.opentelemetry.io/otel"

	"corbie.sh/routing/runtime/routingtest"
	db "corbie.sh/store/postgres/gen"
	dbmocks "corbie.sh/store/postgres/gen/mocks"
)

// reportBodyFacts rejects with every body fact in the reply text, so a test
// reads what the script saw from the SMTP answer.
const reportBodyFacts = `function handle(mail, corbie)
  local m = mail.message
  return corbie.reject{ text = "size=" .. m.size_bytes .. " header=" .. m.header_bytes ..
    " body=" .. m.body_bytes .. " 8bit=" .. tostring(m.has_8bit) .. " type=" .. m.body_type }
end`

// bodyFactsSession is an authenticated submission session for example.test
// that runs source and spools into scratchDir.
func bodyFactsSession(t *testing.T, source, scratchDir string, declared ravenserver.BodyType) *session {
	t.Helper()
	tenantID, listenerID, domainID := uuid.New(), uuid.New(), uuid.New()
	queries := &dbmocks.MockQuerier{}
	queries.EXPECT().GetDomainByName(mock.Anything, db.GetDomainByNameParams{TenantID: tenantID, DomainName: "example.test"}).
		Return(db.Domain{ID: domainID, TenantID: tenantID, DomainName: "example.test", Status: new(verifiedSendingDomainStatus), SendingEnabled: true}, nil).Once()
	queries.EXPECT().ListSubmissionListenerDomainGrants(mock.Anything, listenerID).
		Return([]db.ListSubmissionListenerDomainGrantsRow{{TenantID: tenantID, ListenerID: listenerID, DomainID: domainID, DomainName: "example.test"}}, nil).Maybe()
	t.Cleanup(func() { queries.AssertExpectations(t) })
	conn, cleanupConn := newAuthenticatedSubmissionTestConn(t)
	t.Cleanup(cleanupConn)
	tracer := otel.Tracer("smtp-submission-test")
	ctx, span := tracer.Start(context.Background(), "smtp.submission.test-session")
	t.Cleanup(func() { span.End() })
	return &session{
		logger: slog.New(slog.DiscardHandler), tracer: tracer, ctx: ctx, span: span,
		sessionID: uuid.New().String(), domain: "submit.example.test", conn: conn,
		scratchDir: scratchDir, rules: queries, evaluator: routingtest.Script(t, listenerType, source, nil),
		tenantID: tenantID,
		listener: db.Listener{ID: listenerID, TenantID: tenantID, ListenerType: listenerType, StreamType: "transactional"},
		bodyType: declared, from: "sender@example.test", to: []string{"recipient@example.test"},
	}
}

func bodyFactsHeaders(t *testing.T) ravenserver.MessageHeaders {
	t.Helper()
	headers := mail.Headers{
		{Name: "Date", Value: time.Now().UTC().Format(time.RFC1123Z)},
		{Name: "From", Value: "sender@example.test"},
		{Name: "To", Value: "recipient@example.test"},
		{Name: "Subject", Value: "Launch"},
		{Name: "Content-Type", Value: "text/plain; charset=utf-8"},
	}
	require.NoError(t, headers.Validate())
	return ravenserver.MessageHeaders(headers.ToRaw())
}

// scratchFiles lists the regular files left under root.
func scratchFiles(t *testing.T, root string) []string {
	t.Helper()
	var files []string
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !entry.IsDir() {
			files = append(files, path)
		}
		return nil
	})
	require.NoError(t, err)
	return files
}

// The body is spooled before routing, so a submission script sees the size,
// the 8-bit content, and the effective body type, as an MTA script does.
func TestSubmissionScriptSeesBodyFacts(t *testing.T) {
	for name, tc := range map[string]struct {
		declared ravenserver.BodyType
		body     string
		want8Bit bool
		wantType string
	}{
		"ascii declared 8bitmime": {declared: ravenserver.Body8BitMIME, body: "plain text\r\n", want8Bit: false, wantType: "7BIT"},
		"utf-8 body":              {declared: ravenserver.Body8BitMIME, body: "café\r\n", want8Bit: true, wantType: "8BITMIME"},
		"ascii declared 7bit":     {declared: ravenserver.Body7Bit, body: "plain text\r\n", want8Bit: false, wantType: "7BIT"},
	} {
		t.Run(name, func(t *testing.T) {
			scratchDir := t.TempDir()
			session := bodyFactsSession(t, reportBodyFacts, scratchDir, tc.declared)
			headers := bodyFactsHeaders(t)

			err := session.Data(headers, strings.NewReader(tc.body))

			var smtpErr *ravenserver.SMTPError
			require.ErrorAs(t, err, &smtpErr)
			assert.Equal(t, 550, smtpErr.Code)
			want := fmt.Sprintf("size=%d header=%d body=%d 8bit=%t type=%s",
				len(headers)+len(tc.body), len(headers), len(tc.body), tc.want8Bit, tc.wantType)
			assert.Equal(t, want, smtpErr.Message)
			assert.Empty(t, scratchFiles(t, scratchDir), "a routing reject removes the spooled body")
		})
	}
}

// A body that cannot be accepted is refused before the script runs, so its
// answer wins over the script's: here 554 rather than the script's 550.
func TestSubmissionBodyRefusalPrecedesTheScript(t *testing.T) {
	scratchDir := t.TempDir()
	session := bodyFactsSession(t, `function handle(mail, corbie)
  return corbie.reject{ text = "refused by script" }
end`, scratchDir, ravenserver.Body7Bit)

	// The SMTP reader reports 8-bit data on a BODY=7BIT transaction as it streams.
	err := session.Data(bodyFactsHeaders(t), iotest.ErrReader(ravenio.Err8BitIn7BitMode))

	var smtpErr *ravenserver.SMTPError
	require.ErrorAs(t, err, &smtpErr)
	assert.Equal(t, 554, smtpErr.Code)
	assert.Equal(t, ravenserver.EnhancedCode{5, 6, 0}, smtpErr.EnhancedCode)
	assert.Empty(t, scratchFiles(t, scratchDir))
}
