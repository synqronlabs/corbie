// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package systemmail

import (
	"reflect"
	"slices"
	"testing"
	"testing/fstest"

	"github.com/stretchr/testify/require"
)

// inviteMessage is a kind a module other than core registers; it carries only
// what its own templates read.
type inviteMessage struct {
	Base
	Invitee string `json:"invitee"`
}

// inviteTemplates is the template tree a module outside core registers with its
// kinds, laid out as Register expects.
func inviteTemplates() fstest.MapFS {
	return fstest.MapFS{
		"invite/body.html": {Data: []byte(`{{define "subject"}}You are invited{{end}}
{{define "preheader"}}The invitation expires in 7 days.{{end}}
{{define "content"}}<p>{{.Invitee}} has been invited.</p>{{end}}
`)},
		"invite/body.txt": {Data: []byte(`{{.Invitee}} has been invited.
`)},
	}
}

// TestNewCatalogRegistersCoreKinds states what NewCatalog owes its callers: every
// kind core owns is registered exactly once, in a stable order, and a caller
// cannot change the catalog through the slice Kinds returns.
func TestNewCatalogRegistersCoreKinds(t *testing.T) {
	core := NewCatalog()
	kinds := core.Kinds()

	want := make([]Kind, 0, len(coreKinds()))
	for kind := range coreKinds() {
		want = append(want, kind)
	}
	slices.Sort(want)
	require.Equal(t, want, kinds, "NewCatalog registers core's kinds, ordered by name")
	for _, kind := range kinds {
		require.NotNil(t, core.byKind[kind])
	}

	kinds[0] = "mutated"
	require.NotContains(t, core.Kinds(), Kind("mutated"), "Kinds must return a copy")
}

// TestRegisterAddsKindsFromAnotherFS covers extension point 6: a module that owns
// templates registers them with core's catalog, and its kinds render inside
// core's layout.
func TestRegisterAddsKindsFromAnotherFS(t *testing.T) {
	core := NewCatalog()
	before := core.Kinds()
	require.NoError(t, core.Register(inviteTemplates(), map[Kind]Registration{
		"invite": {Message: reflect.TypeFor[inviteMessage]()},
	}))
	require.Equal(t, append(slices.Clone(before), Kind("invite")), core.Kinds(),
		"a registered kind joins the catalog after the kinds already registered")

	message, err := core.Render("invite", inviteMessage{
		Base: Base{
			SupportEmail: fixtureSupport,
			SiteURL:      fixtureSite,
			DashboardURL: fixtureHost + "/invite",
		},
		Invitee: "ops@partner.example",
	})
	require.NoError(t, err)
	require.Equal(t, "You are invited", message.Subject)
	require.Equal(t, "The invitation expires in 7 days.", message.Preheader)
	require.Contains(t, message.HTML, "<!doctype html>", "a registered kind renders inside core's layout")
	require.Contains(t, message.HTML, fixtureSupport)
	require.Contains(t, message.HTML, "<p>ops@partner.example has been invited.</p>")
	require.Contains(t, message.Text, "ops@partner.example has been invited.")
}

// TestRegisterRejectsUnsoundKinds fails closed: a kind that cannot render is an
// error where it is registered, and nothing from the failing call is registered.
func TestRegisterRejectsUnsoundKinds(t *testing.T) {
	for _, testCase := range []struct {
		name      string
		templates fstest.MapFS
		kinds     map[Kind]Registration
		want      string
	}{
		{
			name:      "nil message type",
			templates: inviteTemplates(),
			kinds:     map[Kind]Registration{"invite": {}},
			want:      "registers no message type",
		},
		{
			name:      "no templates",
			templates: fstest.MapFS{},
			kinds:     map[Kind]Registration{"invite": {Message: reflect.TypeFor[inviteMessage]()}},
			want:      "kind invite:",
		},
		{
			name: "no text body",
			templates: fstest.MapFS{
				"invite/body.html": inviteTemplates()["invite/body.html"],
			},
			kinds: map[Kind]Registration{"invite": {Message: reflect.TypeFor[inviteMessage]()}},
			want:  "body.txt",
		},
		{
			name: "no content template",
			templates: fstest.MapFS{
				"invite/body.html": {Data: []byte(`{{define "subject"}}s{{end}}{{define "preheader"}}p{{end}}`)},
				"invite/body.txt":  inviteTemplates()["invite/body.txt"],
			},
			kinds: map[Kind]Registration{"invite": {Message: reflect.TypeFor[inviteMessage]()}},
			want:  `does not define "content"`,
		},
		{
			name: "no subject template",
			templates: fstest.MapFS{
				"invite/body.html": {Data: []byte(`{{define "preheader"}}p{{end}}{{define "content"}}c{{end}}`)},
				"invite/body.txt":  inviteTemplates()["invite/body.txt"],
			},
			kinds: map[Kind]Registration{"invite": {Message: reflect.TypeFor[inviteMessage]()}},
			want:  `does not define "subject"`,
		},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			core := NewCatalog()
			before := core.Kinds()
			err := core.Register(testCase.templates, testCase.kinds)
			require.ErrorContains(t, err, testCase.want)
			require.Equal(t, before, core.Kinds(), "a failing Register registers nothing")
		})
	}
}

// TestRegisterRejectsAKindTwice keeps a second template tree from replacing the
// first one's, which would silently change what a registered kind renders.
func TestRegisterRejectsAKindTwice(t *testing.T) {
	core := NewCatalog()
	require.NoError(t, core.Register(inviteTemplates(), map[Kind]Registration{
		"invite": {Message: reflect.TypeFor[inviteMessage]()},
	}))
	err := core.Register(inviteTemplates(), map[Kind]Registration{
		"invite": {Message: reflect.TypeFor[inviteMessage]()},
	})
	require.ErrorContains(t, err, "kind invite is registered twice")
}

// TestRenderRejectsUnregisteredKind reports a kind nobody registered instead of
// rendering an empty message.
func TestRenderRejectsUnregisteredKind(t *testing.T) {
	_, err := NewCatalog().Render("not_a_kind", WorkspaceWelcomeMessage{})
	require.ErrorContains(t, err, "kind not_a_kind is not registered")
}
