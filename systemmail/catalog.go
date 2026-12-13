// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package systemmail

import (
	"fmt"
	"html/template"
	"io/fs"
	"maps"
	"reflect"
	"slices"
	texttemplate "text/template"
)

// A Registration is one kind's entry in a Catalog: the message struct its
// templates read and the envelope its producer has to fill.
type Registration struct {
	// Message is the struct the kind's templates read. A kind and its data type
	// are chosen in two different places: the producer builds the payload, and the
	// sender picks the struct it decodes into. Rendering the wrong struct succeeds
	// with every interpolated value empty, so Render compares the type instead and
	// turns that wiring mistake into an error.
	Message reflect.Type
	// WithoutDashboard marks a kind whose recipient has no usable dashboard to act
	// in: the address owner who has no account, or a customer whose workspace or
	// account no longer exists. Neither DashboardURL nor SiteURL is required for
	// it, because such a recipient has nothing to open and no documentation link
	// to follow.
	WithoutDashboard bool
}

// kindTemplates is one registered kind: its registration and the templates
// parsed from the fs.FS it was registered with.
type kindTemplates struct {
	kind   Kind
	data   Registration
	html   *template.Template
	header *texttemplate.Template
	text   *texttemplate.Template
}

// A Catalog renders the kinds registered with it. NewCatalog registers the kinds
// core owns, and a module that owns more templates adds them with Register, so
// every kind renders inside the same layout.
type Catalog struct {
	layout *template.Template
	kinds  []Kind
	byKind map[Kind]*kindTemplates
}

// NewCatalog returns a catalog with core's kinds registered.
//
// Core's templates are embedded in the binary, so a missing or broken one is a
// build defect rather than a runtime condition: NewCatalog panics, and the
// package's tests fail first.
func NewCatalog() *Catalog {
	root, err := fs.Sub(templatesFS, templatesDir)
	if err != nil {
		panic("systemmail: core templates: " + err.Error())
	}
	layout, err := template.ParseFS(root, layoutFile)
	if err != nil {
		panic("systemmail: core layout: " + err.Error())
	}
	if layout.Lookup(layoutTemplate) == nil {
		panic("systemmail: " + layoutFile + ` does not define "` + layoutTemplate + `"`)
	}
	catalog := &Catalog{layout: layout, byKind: map[Kind]*kindTemplates{}}
	if err := catalog.Register(root, coreKinds()); err != nil {
		panic("systemmail: core kinds: " + err.Error())
	}
	return catalog
}

// Register adds kinds whose templates are in templates, laid out as
// <kind>/body.html and <kind>/body.txt at its root. Each kind maps to the message
// struct its templates read and to the envelope rules that apply to it.
//
// Registering a kind twice, a kind with no templates, or a nil type is an error,
// and nothing is registered unless every kind in the call is sound. A call's
// kinds are ordered by name, so a catalog's kinds are core's and then each call's.
func (c *Catalog) Register(templates fs.FS, kinds map[Kind]Registration) error {
	names := slices.Sorted(maps.Keys(kinds))
	for _, kind := range names {
		if _, ok := c.byKind[kind]; ok {
			return fmt.Errorf("kind %s is registered twice", kind)
		}
	}
	parsed := make([]*kindTemplates, 0, len(names))
	for _, kind := range names {
		entry, err := c.parse(templates, kind, kinds[kind])
		if err != nil {
			return err
		}
		parsed = append(parsed, entry)
	}
	for _, entry := range parsed {
		c.byKind[entry.kind] = entry
		c.kinds = append(c.kinds, entry.kind)
	}
	return nil
}

// parse parses one kind's templates and checks that every named template the
// renderer executes is defined, so a broken kind fails where it is registered
// rather than when a message is due.
func (c *Catalog) parse(templates fs.FS, kind Kind, data Registration) (*kindTemplates, error) {
	if data.Message == nil {
		return nil, fmt.Errorf("kind %s registers no message type", kind)
	}
	for _, name := range []string{htmlBodyFile, textBodyFile} {
		if _, err := fs.Stat(templates, kindFile(kind, name)); err != nil {
			return nil, fmt.Errorf("kind %s: %w", kind, err)
		}
	}
	body := kindFile(kind, htmlBodyFile)
	htmlSet, err := c.layout.Clone()
	if err != nil {
		return nil, fmt.Errorf("clone the layout for %s: %w", kind, err)
	}
	if htmlSet, err = htmlSet.ParseFS(templates, body); err != nil {
		return nil, fmt.Errorf("parse %s html templates: %w", kind, err)
	}
	if htmlSet.Lookup(contentTemplate) == nil {
		return nil, fmt.Errorf("template %s html body does not define %q", kind, contentTemplate)
	}
	headerSet, err := texttemplate.New(htmlBodyFile).ParseFS(templates, body)
	if err != nil {
		return nil, fmt.Errorf("parse %s header templates: %w", kind, err)
	}
	for _, name := range []string{subjectTemplate, preheaderTemplate} {
		if headerSet.Lookup(name) == nil {
			return nil, fmt.Errorf("template %s html body does not define %q", kind, name)
		}
	}
	textSet, err := texttemplate.New(textBodyFile).ParseFS(templates, kindFile(kind, textBodyFile))
	if err != nil {
		return nil, fmt.Errorf("parse %s text body: %w", kind, err)
	}
	return &kindTemplates{
		kind:   kind,
		data:   data,
		html:   htmlSet,
		header: headerSet,
		text:   textSet,
	}, nil
}

// Kinds returns every registered kind: core's, then those of each Register call,
// in the order the call registered them.
func (c *Catalog) Kinds() []Kind {
	return slices.Clone(c.kinds)
}

// Render renders one kind in HTML and plain text and returns the subject and
// preheader that belong with them.
//
// data must be the message struct its registration names. Render refuses an
// unregistered kind, another kind's struct, data that does not carry an
// envelope, a subject that would inject a header, and an envelope missing the
// links its kind needs, so a misconfigured producer fails here instead of
// shipping a broken notice.
func (c *Catalog) Render(kind Kind, data any) (Message, error) {
	entry, ok := c.byKind[kind]
	if !ok {
		return Message{}, fmt.Errorf("kind %s is not registered", kind)
	}
	if err := entry.validateEnvelope(data); err != nil {
		return Message{}, err
	}
	if err := entry.validateMessageType(data); err != nil {
		return Message{}, err
	}
	htmlBody, err := entry.renderHTML(data)
	if err != nil {
		return Message{}, err
	}
	subject, preheader, err := entry.renderHeaders(data)
	if err != nil {
		return Message{}, err
	}
	textBody, err := entry.renderText(data)
	if err != nil {
		return Message{}, err
	}
	return Message{Subject: subject, Preheader: preheader, HTML: htmlBody, Text: textBody}, nil
}
