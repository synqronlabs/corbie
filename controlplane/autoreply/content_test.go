// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package autoreply

import (
	"context"
	"log/slog"
	"testing"
	"uuid"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"corbie.sh/controlplane/api"
	"corbie.sh/controlplane/api/gen"
	"corbie.sh/controlplane/tenant"
	db "corbie.sh/store/postgres/gen"
)

// templateOperations is the slice of the generated interface this resource answers.
type templateOperations interface {
	ListAutoReplyTemplates(context.Context, gen.ListAutoReplyTemplatesParams) (gen.ListAutoReplyTemplatesRes, error)
	CreateAutoReplyTemplate(context.Context, *gen.CreateAutoReplyTemplateRequest, gen.CreateAutoReplyTemplateParams) (gen.CreateAutoReplyTemplateRes, error)
	GetAutoReplyTemplate(context.Context, gen.GetAutoReplyTemplateParams) (gen.GetAutoReplyTemplateRes, error)
	GetAutoReplyTemplateByRef(context.Context, gen.GetAutoReplyTemplateByRefParams) (gen.GetAutoReplyTemplateByRefRes, error)
	GetAutoReplyTemplateContent(context.Context, gen.GetAutoReplyTemplateContentParams) (gen.GetAutoReplyTemplateContentRes, error)
	UpdateAutoReplyTemplate(context.Context, *gen.UpdateAutoReplyTemplateRequest, gen.UpdateAutoReplyTemplateParams) (gen.UpdateAutoReplyTemplateRes, error)
	SetAutoReplyTemplateActive(context.Context, *gen.SetAutoReplyTemplateActiveRequest, gen.SetAutoReplyTemplateActiveParams) (gen.SetAutoReplyTemplateActiveRes, error)
	DeleteAutoReplyTemplate(context.Context, gen.DeleteAutoReplyTemplateParams) (gen.DeleteAutoReplyTemplateRes, error)
}

var _ templateOperations = (*Handler)(nil)

// contentFixture is one stored template with a text body, an HTML body, and a header.
func contentFixture() db.AutoReplyTemplate {
	textBody := "Thanks for your message."
	htmlBody := `<p>Thanks for {{.message.subject}}</p>`
	return db.AutoReplyTemplate{
		ID: uuid.New(), TenantID: uuid.New(), TemplateRef: "vacation", DisplayName: "Vacation",
		FromAddress: "support@example.test", Subject: "We received {{.message.subject}}",
		TextBody: &textBody, HtmlBody: &htmlBody,
		Headers: []byte(`[{"name":"X-Acme","value":"support"}]`),
	}
}

func newTestHandler(t *testing.T, store Store) *Handler {
	t.Helper()
	problems, err := api.NewErrors(slog.New(slog.DiscardHandler), Errors)
	require.NoError(t, err)
	return NewHandler(newTestService(t, store), problems)
}

// TestSummarizeMasksStoredContent ports mxRaven's case: reads show a template's content shape, not
// its content.
func TestSummarizeMasksStoredContent(t *testing.T) {
	row := contentFixture()

	summary, err := summarize(row)

	require.NoError(t, err)
	assert.True(t, summary.Subject.Present)
	assert.Equal(t, len([]rune(row.Subject)), summary.Subject.Length)
	assert.True(t, summary.TextBody.Present)
	assert.True(t, summary.HTMLBody.Present)
	assert.Equal(t, 1, summary.HeaderCount)
}

// TestGetContentReturnsStoredContent ports mxRaven's content read: the subject, bodies, and headers
// come back exactly as stored, and the response is not cacheable.
func TestGetContentReturnsStoredContent(t *testing.T) {
	row := contentFixture()
	handler := newTestHandler(t, &fakeStore{row: row})
	ctx := tenant.WithTenant(context.Background(), tenant.Tenant{ID: row.TenantID})

	result, err := handler.GetAutoReplyTemplateContent(ctx, gen.GetAutoReplyTemplateContentParams{
		Slug: gen.TenantSlug("tenant-a"), TemplateID: row.ID,
	})

	require.NoError(t, err)
	response, ok := result.(*gen.AutoReplyTemplateContentHeaders)
	require.Truef(t, ok, "GetAutoReplyTemplateContent returned %T", result)
	assert.Equal(t, row.Subject, response.Response.Subject)
	assert.Equal(t, *row.TextBody, response.Response.TextBody.Value)
	assert.Equal(t, *row.HtmlBody, response.Response.HTMLBody.Value)
	require.Len(t, response.Response.Headers, 1)
	assert.Equal(t, "X-Acme", response.Response.Headers[0].Name)
	assert.Equal(t, "support", response.Response.Headers[0].Value)
	assert.Equal(t, "no-store", response.CacheControl.Value)
}

// TestGetContentHidesMissingTenantScopedRow ports mxRaven's isolation case: another workspace's row
// is indistinguishable from a missing one.
func TestGetContentHidesMissingTenantScopedRow(t *testing.T) {
	row := contentFixture()
	handler := newTestHandler(t, &fakeStore{rowErr: pgx.ErrNoRows})
	ctx := tenant.WithTenant(context.Background(), tenant.Tenant{ID: row.TenantID})

	result, err := handler.GetAutoReplyTemplateContent(ctx, gen.GetAutoReplyTemplateContentParams{
		Slug: gen.TenantSlug("tenant-a"), TemplateID: row.ID,
	})

	require.NoError(t, err)
	problem, ok := result.(*gen.NotFoundHeaders)
	require.Truef(t, ok, "GetAutoReplyTemplateContent returned %T", result)
	assert.Equal(t, "auto_reply_template_not_found", problem.Response.Code)
}

func TestGetByRefReturnsTheReferencedTemplate(t *testing.T) {
	row := contentFixture()
	handler := newTestHandler(t, &fakeStore{byRef: row})
	ctx := tenant.WithTenant(context.Background(), tenant.Tenant{ID: row.TenantID})

	result, err := handler.GetAutoReplyTemplateByRef(ctx, gen.GetAutoReplyTemplateByRefParams{
		Slug: gen.TenantSlug("tenant-a"), TemplateRef: row.TemplateRef,
	})

	require.NoError(t, err)
	response, ok := result.(*gen.GetAutoReplyTemplateByRefOKHeaders)
	require.Truef(t, ok, "GetAutoReplyTemplateByRef returned %T", result)
	assert.Equal(t, row.TemplateRef, response.Response.TemplateRef)
}

func TestGetByRefHidesMissingRow(t *testing.T) {
	handler := newTestHandler(t, &fakeStore{byRefErr: pgx.ErrNoRows})
	ctx := tenant.WithTenant(context.Background(), tenant.Tenant{ID: uuid.New()})

	result, err := handler.GetAutoReplyTemplateByRef(ctx, gen.GetAutoReplyTemplateByRefParams{
		Slug: gen.TenantSlug("tenant-a"), TemplateRef: "missing",
	})

	require.NoError(t, err)
	problem, ok := result.(*gen.NotFoundHeaders)
	require.Truef(t, ok, "GetAutoReplyTemplateByRef returned %T", result)
	assert.Equal(t, "auto_reply_template_not_found", problem.Response.Code)
}
