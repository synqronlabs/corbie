// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package systemmail

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// catalog returns the catalog under test, with core's kinds registered.
func catalog(t *testing.T) *Catalog {
	t.Helper()
	return NewCatalog()
}

// Fixture envelope values. The support address is the real one and the host is
// the production dashboard, so a rendered preview looks like the real message.
const (
	fixtureSupport = "Corbie@synqronlabs.com"
	fixtureHost    = "https://app.corbie.com"
	fixtureSite    = "https://corbie.com"
)

// fixtures returns one complete sample for every kind. A kind without a fixture
// fails the suite, so adding a template forces adding the data it renders.
func fixtures() map[Kind]any {
	return map[Kind]any{
		KindWorkspaceWelcome: WorkspaceWelcomeMessage{
			Base: Base{
				SupportEmail: fixtureSupport,
				SiteURL:      fixtureSite,
				DashboardURL: fixtureHost + "/workspaces/atlas",
				Status:       Status{Label: "Workspace ready", Tone: "positive"},
				Facts: []Fact{
					{Label: "Workspace", Value: "atlas"},
					{Label: "Your role", Value: "Owner"},
				},
				CTA: CTA{Label: "Open your workspace", URL: fixtureHost + "/workspaces/atlas"},
			},
			WorkspaceName: "atlas",
		},
		KindInboundStored: InboundStoredMessage{
			Base: Base{
				SupportEmail: fixtureSupport,
				SiteURL:      fixtureSite,
				DashboardURL: fixtureHost + "/workspaces/atlas",
			},
			WorkspaceName: "atlas",
			HeldSince:     "2 December 2026",
		},
		KindWorkspaceDeletionRequested: WorkspaceDeletionRequestedMessage{
			Base: Base{
				SupportEmail: fixtureSupport,
				SiteURL:      fixtureSite,
				Status:       Status{Label: "Deletion started", Tone: "critical"},
				Facts: []Fact{
					{Label: "Workspace", Value: "atlas"},
				},
			},
			WorkspaceName: "atlas",
		},
		KindWorkspaceDeleted: WorkspaceDeletedMessage{
			Base: Base{
				SupportEmail: fixtureSupport,
				SiteURL:      fixtureSite,
				Status:       Status{Label: "Workspace deleted", Tone: "neutral"},
			},
			WorkspaceName: "atlas",
			DeletedOn:     "12 August 2026 at 00:04 UTC",
		},
		KindWorkspaceSuspended: WorkspaceSuspendedMessage{
			Base: Base{
				SupportEmail: fixtureSupport,
				SiteURL:      fixtureSite,
				DashboardURL: fixtureHost + "/workspaces/atlas",
				Status:       Status{Label: "Workspace suspended", Tone: "critical"},
				Note: Callout{
					Title: "Reason recorded for this suspension",
					Body:  "Sustained hard-bounce rate of 18% over six hours.",
				},
				Facts: []Fact{
					{Label: "Workspace", Value: "atlas"},
					{Label: "Suspended on", Value: "3 August 2026 at 11:20 UTC"},
					{Label: "Suspended by", Value: "Corbie platform team"},
				},
			},
			WorkspaceName: "atlas",
			Reason:        "Sustained hard-bounce rate of 18% over six hours.",
			SuspendedOn:   "3 August 2026",
		},
		KindWorkspaceSuspensionLifted: WorkspaceSuspensionLiftedMessage{
			Base: Base{
				SupportEmail: fixtureSupport,
				SiteURL:      fixtureSite,
				DashboardURL: fixtureHost + "/workspaces/atlas",
				Status:       Status{Label: "Workspace active", Tone: "positive"},
				CTA:          CTA{Label: "Open your workspace", URL: fixtureHost + "/workspaces/atlas"},
			},
			WorkspaceName: "atlas",
		},
		KindOutboundPaused: OutboundPausedMessage{
			Base: Base{
				SupportEmail: fixtureSupport,
				SiteURL:      fixtureSite,
				DashboardURL: fixtureHost + "/workspaces/atlas/deliverability",
				Status:       Status{Label: "Sending paused", Tone: "critical"},
				Note: Callout{
					Title: "Signal that triggered the pause",
					Body:  "Hard bounce rate: 18.4% of 12,000 attempts hard-bounced in the six hours before the pause.",
				},
				Facts: []Fact{
					{Label: "Workspace", Value: "atlas"},
					{Label: "Paused on", Value: "3 August 2026 at 14:05 UTC"},
					{Label: "Inbound mail", Value: "Unaffected"},
				},
				CTA: CTA{Label: "Review deliverability", URL: fixtureHost + "/workspaces/atlas/deliverability"},
			},
			WorkspaceName: "atlas",
			PausedOn:      "3 August 2026 at 14:05 UTC",
			Cause:         "Hard bounce rate",
			Evidence:      "18.4% of 12,000 attempts hard-bounced in the six hours before the pause.",
		},
		KindOutboundPauseReleased: OutboundPauseReleasedMessage{
			Base: Base{
				SupportEmail: fixtureSupport,
				SiteURL:      fixtureSite,
				DashboardURL: fixtureHost + "/workspaces/atlas/deliverability",
				Status:       Status{Label: "Sending resumed", Tone: "positive"},
				Facts: []Fact{
					{Label: "Workspace", Value: "atlas"},
					{Label: "Released on", Value: "5 August 2026 at 08:30 UTC"},
				},
				CTA: CTA{Label: "Open your workspace", URL: fixtureHost + "/workspaces/atlas/deliverability"},
			},
			WorkspaceName: "atlas",
			ReleasedOn:    "5 August 2026",
		},
		KindDomainVerified: DomainVerifiedMessage{
			Base: Base{
				SupportEmail: fixtureSupport,
				SiteURL:      fixtureSite,
				DashboardURL: fixtureHost + "/domains",
				Status:       Status{Label: "Domain verified", Tone: "positive"},
				Facts: []Fact{
					{Label: "Domain", Value: "northwind.example"},
					{Label: "SPF", Value: "Verified"},
					{Label: "DKIM", Value: "Verified (s1, s2)"},
					{Label: "DMARC", Value: "Verified"},
				},
				CTA: CTA{Label: "Open domains", URL: fixtureHost + "/domains"},
			},
			DomainName: "northwind.example",
		},
		KindDomainSuspended: DomainSuspendedMessage{
			Base: Base{
				SupportEmail: fixtureSupport,
				SiteURL:      fixtureSite,
				DashboardURL: fixtureHost + "/domains",
				Status:       Status{Label: "Domain suspended", Tone: "critical"},
				Note: Callout{
					Title: "Check that failed",
					Body:  "The DKIM record at s1._domainkey.northwind.example no longer matches the published key.",
				},
				Facts: []Fact{
					{Label: "Domain", Value: "northwind.example"},
					{Label: "Checked on", Value: "6 August 2026 at 03:00 UTC"},
					{Label: "SPF", Value: "Verified"},
					{Label: "DKIM", Value: "Failed"},
				},
				CTA: CTA{Label: "Review DNS records", URL: fixtureHost + "/domains"},
			},
			DomainName:  "northwind.example",
			FailedCheck: "The DKIM record at s1._domainkey.northwind.example no longer matches the published key.",
			CheckedOn:   "6 August 2026",
		},
		KindDomainReverified: DomainReverifiedMessage{
			Base: Base{
				SupportEmail: fixtureSupport,
				SiteURL:      fixtureSite,
				DashboardURL: fixtureHost + "/domains",
				Status:       Status{Label: "Domain restored", Tone: "positive"},
				Facts: []Fact{
					{Label: "Domain", Value: "northwind.example"},
					{Label: "SPF, DKIM, DMARC", Value: "All verified"},
				},
				CTA: CTA{Label: "Open domains", URL: fixtureHost + "/domains"},
			},
			DomainName: "northwind.example",
		},
		KindForwardingDestinationVerification: ForwardingDestinationVerificationMessage{
			Base: Base{
				SupportEmail: fixtureSupport,
				SiteURL:      fixtureSite,
				Status:       Status{Label: "Confirmation required", Tone: "neutral"},
				CTA:          CTA{Label: "Confirm ops@partner.example", URL: forwardConfirmURL},
			},
			EmailAddress:   "ops@partner.example",
			Reference:      "fwd_7Q4X2",
			ConfirmURL:     forwardConfirmURL,
			ExpiresIn:      "24 hours",
			ReplyToSupport: fixtureSupport,
		},
		KindForwardingDestinationVerificationFailed: ForwardingDestinationVerificationFailedMessage{
			Base: Base{
				SupportEmail: fixtureSupport,
				SiteURL:      fixtureSite,
				DashboardURL: fixtureHost + "/workspaces/atlas/forwarding",
				Status:       Status{Label: "Verification failed", Tone: "warning"},
				Note: Callout{
					Title: "What this means",
					Body:  "The address stays unverified, and Corbie refuses to save a routing rule that forwards to an unverified destination. Nothing is delivering to it today, so nothing breaks when you fix it.",
				},
				Facts: []Fact{
					{Label: "Destination", Value: "ops@partner.example"},
					{Label: "Reference", Value: "fwd_7Q4X2"},
					{Label: "Attempts", Value: "10"},
					{Label: "Last attempt", Value: "7 August 2026 at 21:40 UTC"},
				},
				CTA: CTA{Label: "Open destinations", URL: fixtureHost + "/workspaces/atlas/forwarding"},
			},
			EmailAddress: "ops@partner.example",
			Reference:    "fwd_7Q4X2",
			Attempts:     "10",
		},
		KindWorkspaceInvite: WorkspaceInviteMessage{
			Base: Base{
				SupportEmail: fixtureSupport,
				SiteURL:      fixtureSite,
				DashboardURL: fixtureHost + "/invites/accept",
				Status:       Status{Label: "Invitation", Tone: "neutral"},
				Facts: []Fact{
					{Label: "Workspace", Value: "atlas"},
					{Label: "Role", Value: "operator"},
				},
				CTA: CTA{Label: "Accept the invitation", URL: fixtureHost + "/invites/accept#token=b7f1c2d4e5a6"},
			},
			WorkspaceName: "atlas",
			Role:          "operator",
			InviteURL:     fixtureHost + "/invites/accept#token=b7f1c2d4e5a6",
			ExpiresOn:     "7 December 2026",
		},
	}
}

// forwardConfirmURL is the fake confirmation link used by the forwarding fixtures.
const forwardConfirmURL = fixtureHost + "/verify-forwarding-destination#token=b7f1c2d4e5a6"

// TestRenderEveryKind asserts the contract every kind shares, so a template
// change cannot quietly ship an inaccessible or non-portable message.
func TestRenderEveryKind(t *testing.T) {
	samples := fixtures()
	core := catalog(t)
	for _, kind := range core.Kinds() {
		t.Run(string(kind), func(t *testing.T) {
			data, ok := samples[kind]
			require.True(t, ok, "kind %s has no fixture", kind)
			message, err := core.Render(kind, data)
			require.NoError(t, err)

			require.NotEmpty(t, message.Subject)
			require.NotContains(t, message.Subject, "\n")
			require.NotContains(t, message.Subject, "\r")
			require.LessOrEqual(t, len(message.Subject), maxSubjectLength)

			require.Contains(t, message.HTML, "<!doctype html>")
			require.Contains(t, message.HTML, `<html lang="en">`)
			require.Contains(t, message.HTML, "<title>")
			require.Contains(t, message.HTML, `<meta name="color-scheme" content="light">`)
			require.NotContains(t, message.HTML, "<script")
			require.NotContains(t, message.HTML, "<img")
			require.NotContains(t, message.HTML, "http://")
			require.NotContains(t, message.HTML, "ZgotmplZ")

			require.NotEmpty(t, message.Text)
			require.NotContains(t, message.Text, "<html")
			require.NotContains(t, message.Text, "ZgotmplZ")
			for line := range strings.SplitSeq(message.Text, "\n") {
				if len(line) <= textWrapWidth {
					continue
				}
				require.Len(t, strings.Fields(line), 1,
					"kind %s has an unwrapped text line of %d characters: %q", kind, len(line), line)
			}

			envelope := data.(enveloper).Envelope()
			for _, href := range hrefs(t, message.HTML) {
				require.True(t,
					strings.HasPrefix(href, "https://") || strings.HasPrefix(href, "mailto:"),
					"kind %s has a non-absolute link %q", kind, href)
			}
			for _, fact := range envelope.Facts {
				require.Contains(t, message.HTML, fact.Value, "fact %q is missing from the html body", fact.Label)
				require.Contains(t, message.Text, fact.Value, "fact %q is missing from the text body", fact.Label)
			}
			if envelope.CTA.Label != "" {
				require.Contains(t, message.HTML, envelope.CTA.Label)
				require.Contains(t, message.Text, envelope.CTA.Label)
				require.Contains(t, message.Text, envelope.CTA.URL)
			}
		})
	}
}

// TestTemplateDirectoriesMatchKinds fails when a template directory and a kind
// constant drift apart in either direction.
func TestTemplateDirectoriesMatchKinds(t *testing.T) {
	onDisk := map[Kind]bool{}
	entries, err := fs.ReadDir(templatesFS, templatesDir)
	require.NoError(t, err)
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		kind := Kind(entry.Name())
		for _, name := range []string{htmlBodyFile, textBodyFile} {
			_, statErr := fs.Stat(templatesFS, templatesDir+"/"+kindFile(kind, name))
			require.NoError(t, statErr, "kind %s is missing %s", kind, name)
		}
		onDisk[kind] = true
	}
	core := catalog(t)
	for _, kind := range core.Kinds() {
		require.True(t, onDisk[kind], "kind %s has no template directory", kind)
	}
	require.Len(t, onDisk, len(core.Kinds()))
}

// TestRenderRejectsHeaderInjection keeps a producer-controlled value from
// splitting the SMTP header.
func TestRenderRejectsHeaderInjection(t *testing.T) {
	message := WorkspaceSuspendedMessage{
		SupportEmail:  fixtureSupport,
		SiteURL:       fixtureSite,
		DashboardURL:  fixtureHost + "/workspaces/atlas",
		WorkspaceName: "atlas\r\nBcc: attacker@example.test",
		Reason:        "test",
		SuspendedOn:   "3 August 2026",
	}
	_, err := catalog(t).Render(KindWorkspaceSuspended, message)
	require.ErrorContains(t, err, "line break")
}

// TestRenderRejectsAnotherKindsMessage covers the wiring mistake a shared
// envelope cannot catch: a renderer that decodes a payload into the wrong struct
// renders every interpolated value empty, so the recipient would get a message
// that says nothing.
func TestRenderRejectsAnotherKindsMessage(t *testing.T) {
	core := catalog(t)
	lifted := fixtures()[KindWorkspaceSuspensionLifted].(WorkspaceSuspensionLiftedMessage)
	_, err := core.Render(KindWorkspaceSuspended, lifted)
	require.ErrorContains(t, err, "data for workspace_suspended is systemmail.WorkspaceSuspensionLiftedMessage, not systemmail.WorkspaceSuspendedMessage")

	pointer := fixtures()[KindWorkspaceSuspended].(WorkspaceSuspendedMessage)
	_, err = core.Render(KindWorkspaceWelcome, &pointer)
	require.ErrorContains(t, err, "not systemmail.WorkspaceWelcomeMessage")
}

// TestRenderRejectsDataWithoutEnvelope fails closed when a producer passes the
// wrong type instead of sending a message with no recipient or support address.
func TestRenderRejectsDataWithoutEnvelope(t *testing.T) {
	_, err := catalog(t).Render(KindWorkspaceWelcome, struct{ WorkspaceName string }{WorkspaceName: "atlas"})
	require.ErrorContains(t, err, "does not carry a systemmail.Base envelope")
}

// TestRenderRequiresSiteLink keeps a documentation link from pointing at a host
// the producer never configured.
func TestRenderRequiresSiteLink(t *testing.T) {
	message := DomainVerifiedMessage{
		SupportEmail: fixtureSupport, DashboardURL: fixtureHost + "/domains",
		DomainName: "northwind.example",
	}
	_, err := catalog(t).Render(KindDomainVerified, message)
	require.ErrorContains(t, err, "site link")
}

// TestRenderRequiresDashboardLink covers the kinds a recipient must be able to
// act in.
func TestRenderRequiresDashboardLink(t *testing.T) {
	message := DomainVerifiedMessage{
		SupportEmail: fixtureSupport, SiteURL: fixtureSite,
		DomainName: "northwind.example",
	}
	_, err := catalog(t).Render(KindDomainVerified, message)
	require.ErrorContains(t, err, "dashboard link")
}

// TestRenderAllowsExternalKindWithoutDashboard covers the one kind whose
// recipient has no account, and asserts it stays free of internal identifiers.
func TestRenderAllowsExternalKindWithoutDashboard(t *testing.T) {
	message := ForwardingDestinationVerificationMessage{
		SupportEmail: fixtureSupport, SiteURL: fixtureSite,
		EmailAddress:   "ops@partner.example",
		Reference:      "fwd_7Q4X2",
		ConfirmURL:     forwardConfirmURL,
		ExpiresIn:      "24 hours",
		ReplyToSupport: fixtureSupport,
	}
	rendered, err := catalog(t).Render(KindForwardingDestinationVerification, message)
	require.NoError(t, err)
	require.NotContains(t, rendered.HTML, "atlas")
	require.NotContains(t, rendered.Text, "atlas")
}

// TestDocLinksResolve keeps the notices' documentation links honest. Every
// /docs/ path a rendered message links to must be a published page of
// core/docs, the source the site renders, so renaming a page cannot ship a dead
// link to a new customer.
func TestDocLinksResolve(t *testing.T) {
	links := 0
	for kind, data := range fixtures() {
		message, err := catalog(t).Render(kind, data)
		require.NoError(t, err)
		for _, href := range hrefs(t, message.HTML) {
			path, isDoc := strings.CutPrefix(href, fixtureSite+"/docs/")
			if !isDoc {
				continue
			}
			links++
			require.Contains(t, message.Text, href, "%s: the text part must carry the same link", kind)
			require.True(t, publishedDocPage(path), "%s links to %q, which is not a published page in core/docs", kind, href)
		}
	}
	require.Positive(t, links, "the notices must link to the documentation")
}

// publishedDocPage reports whether a site path under /docs/ names a page the
// site publishes from core/docs: a file in one of the three served sections,
// or a folder's README, and not an underscore draft.
func publishedDocPage(sitePath string) bool {
	sitePath = strings.TrimSuffix(sitePath, "/")
	section, _, _ := strings.Cut(sitePath, "/")
	if section != "concepts" && section != "guides" && section != "reference" {
		return false
	}
	if strings.HasPrefix(filepath.Base(sitePath), "_") {
		return false
	}
	page := filepath.Join("..", "docs", filepath.FromSlash(sitePath))
	for _, candidate := range []string{page + ".md", filepath.Join(page, "README.md")} {
		if _, err := os.Stat(candidate); err == nil {
			return true
		}
	}
	return false
}

// hrefs returns every href target in an HTML body.
func hrefs(t *testing.T, html string) []string {
	t.Helper()
	var found []string
	parts := strings.Split(html, `href="`)
	for _, part := range parts[1:] {
		before, _, ok := strings.Cut(part, `"`)
		if !ok {
			continue
		}
		found = append(found, before)
	}
	return found
}
