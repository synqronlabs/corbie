// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package mta

import (
	htmltemplate "html/template"
	texttemplate "text/template"
	"time"

	"github.com/hashicorp/golang-lru/v2/expirable"

	"corbie.sh/mail/autoreplytmpl"
)

const (
	mtaAutoReplyTextTemplateCacheSize = 1024
	mtaAutoReplyHTMLTemplateCacheSize = 512
	mtaAutoReplyCompiledTemplateTTL   = 30 * time.Minute
)

var (
	autoReplyTextTemplateCache = expirable.NewLRU[string, *texttemplate.Template](mtaAutoReplyTextTemplateCacheSize, nil, mtaAutoReplyCompiledTemplateTTL)
	autoReplyHTMLTemplateCache = expirable.NewLRU[string, *htmltemplate.Template](mtaAutoReplyHTMLTemplateCacheSize, nil, mtaAutoReplyCompiledTemplateTTL)
)

func compiledAutoReplyHTMLTemplate(source string) (*htmltemplate.Template, error) {
	if cached, ok := autoReplyHTMLTemplateCache.Get(source); ok {
		return cached, nil
	}

	tmpl, err := autoreplytmpl.ParseHTMLTemplate(source, "auto_reply_html")
	if err != nil {
		return nil, err
	}

	if cached, ok := autoReplyHTMLTemplateCache.Peek(source); ok {
		return cached, nil
	}
	autoReplyHTMLTemplateCache.Add(source, tmpl)
	return tmpl, nil
}

func compiledAutoReplyTextTemplate(source string) (*texttemplate.Template, error) {
	if cached, ok := autoReplyTextTemplateCache.Get(source); ok {
		return cached, nil
	}

	tmpl, err := autoreplytmpl.ParseTextTemplate(source, "auto_reply_text")
	if err != nil {
		return nil, err
	}

	if cached, ok := autoReplyTextTemplateCache.Peek(source); ok {
		return cached, nil
	}
	autoReplyTextTemplateCache.Add(source, tmpl)
	return tmpl, nil
}
