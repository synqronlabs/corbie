package systemmail

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// previewVariant is one rendered message a reviewer can open.
type previewVariant struct {
	name string
	kind Kind
	data any
}

// TestWritePreviewDirectory writes every rendered kind to the directory named by
// MXRAVEN_PLATFORMMAIL_PREVIEW_DIR, so a reviewer can open the real output in a
// browser and in a mail client. It is skipped unless that variable is set, so an
// ordinary test run writes nothing.
func TestWritePreviewDirectory(t *testing.T) {
	dir := os.Getenv("MXRAVEN_PLATFORMMAIL_PREVIEW_DIR")
	if dir == "" {
		t.Skip("set MXRAVEN_PLATFORMMAIL_PREVIEW_DIR to write rendered previews")
	}
	require.NoError(t, os.MkdirAll(dir, 0o750))

	samples := fixtures()
	kinds := Kinds()
	sort.Slice(kinds, func(i, j int) bool { return kinds[i] < kinds[j] })

	var variants []previewVariant
	for _, kind := range kinds {
		variants = append(variants, previewVariant{name: string(kind), kind: kind, data: samples[kind]})
	}
	variants = append(variants, previewVariants(samples)...)

	index := strings.Builder{}
	index.WriteString(previewIndexHeader)
	for _, variant := range variants {
		message, err := Render(variant.kind, variant.data)
		require.NoError(t, err, "render preview %s", variant.name)
		require.NoError(t, os.WriteFile(filepath.Join(dir, variant.name+".html"), []byte(message.HTML), 0o640))
		require.NoError(t, os.WriteFile(filepath.Join(dir, variant.name+".txt"), []byte(message.Text), 0o640))
		require.NoError(t, os.WriteFile(filepath.Join(dir, variant.name+".eml"), previewEML(variant.kind, message), 0o640))
		fmt.Fprintf(&index, previewIndexRow, string(variant.kind), message.Subject,
			variant.name, variant.name, variant.name)
	}
	index.WriteString(previewIndexFooter)
	require.NoError(t, os.WriteFile(filepath.Join(dir, "index.html"), []byte(index.String()), 0o640))

	t.Logf("wrote %d rendered messages to %s", len(variants), dir)
}

// previewVariants renders a second sample where one branch of a template needs
// its own review: the billable side of an allowance and a name long enough to
// break a narrow layout.
func previewVariants(samples map[Kind]any) []previewVariant {
	overage, ok := samples[KindAllowanceThreshold].(AllowanceThresholdMessage)
	if !ok {
		return nil
	}
	overage.Overage = true
	overage.Percent = "118%"
	overage.Used = "590,000"
	overage.Status = Status{Label: "Overage", Tone: "critical"}
	overage.Facts = []Fact{
		{Label: "Metric", Value: "Outbound egress tasks"},
		{Label: "Allowance", Value: "500,000"},
		{Label: "Period ends", Value: "31 August 2026"},
	}

	long, ok := samples[KindWorkspaceSuspended].(WorkspaceSuspendedMessage)
	if !ok {
		return []previewVariant{{name: "allowance_threshold_overage", kind: KindAllowanceThreshold, data: overage}}
	}
	long.WorkspaceName = "northwind-logistics-transactional-mail-production"
	long.Reason = "Sustained hard-bounce rate of 18% over six hours on a list your system imported, which also included addresses that had already complained."
	long.Facts = []Fact{
		{Label: "Workspace", Value: "northwind-logistics-transactional-mail-production"},
		{Label: "Suspended on", Value: "3 August 2026 at 11:20 UTC"},
		{Label: "Suspended by", Value: "mxRaven platform team"},
	}

	return []previewVariant{
		{name: "allowance_threshold_overage", kind: KindAllowanceThreshold, data: overage},
		{name: "workspace_suspended_long_name", kind: KindWorkspaceSuspended, data: long},
	}
}

// previewEML builds a multipart/alternative message so a reviewer can open the
// rendered output in a real mail client instead of only in a browser.
func previewEML(kind Kind, message Message) []byte {
	boundary := "mrx-preview-" + string(kind)
	lines := []string{
		"From: mxRaven <notifications@mxraven.email>",
		"To: Preview Reviewer <preview@example.test>",
		"Subject: " + message.Subject,
		"Date: " + time.Now().UTC().Format(time.RFC1123Z),
		"Message-ID: <" + string(kind) + "@preview.mxraven.email>",
		"Auto-Submitted: auto-generated",
		"X-MxRaven-Platform-Mail-Kind: " + string(kind),
		"MIME-Version: 1.0",
		"Content-Type: multipart/alternative; boundary=\"" + boundary + "\"",
		"",
		"--" + boundary,
		"Content-Type: text/plain; charset=utf-8",
		"Content-Transfer-Encoding: 8bit",
		"",
		message.Text,
		"--" + boundary,
		"Content-Type: text/html; charset=utf-8",
		"Content-Transfer-Encoding: 8bit",
		"",
		message.HTML,
		"--" + boundary + "--",
		"",
	}
	return []byte(strings.Join(lines, "\r\n"))
}

const previewIndexHeader = `<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<meta name="color-scheme" content="light">
<title>mxRaven platform mail previews</title>
<style>
	body { margin: 0; padding: 40px 20px; background: #f8f9fa; color: #25272d; font-family: 'IBM Plex Sans', ui-sans-serif, system-ui, sans-serif; }
	main { max-width: 960px; margin: 0 auto; }
	h1 { font-size: 24px; letter-spacing: -0.01em; margin: 0 0 8px; }
	p.lede { color: #4d545a; font-size: 15px; line-height: 24px; margin: 0 0 28px; }
	table { width: 100%; border-collapse: collapse; background: #ffffff; border: 1px solid #dce0e5; }
	th, td { text-align: left; padding: 12px 14px; border-top: 1px solid #dce0e5; font-size: 14px; vertical-align: top; }
	th { font-size: 12px; font-weight: 600; color: #4d545a; border-top: 0; }
	tr:first-child th { border-top: 0; }
	a { color: #1055c9; }
	code { font-size: 12px; color: #4d545a; }
</style>
</head>
<body>
<main>
<h1>mxRaven platform mail previews</h1>
<p class="lede">Every rendered kind, written by <code>TestWritePreviewDirectory</code>. Open <code>.html</code> for the browser view, <code>.eml</code> for a real mail client, <code>.txt</code> for the plain-text fallback.</p>
<table>
<tr><th>Kind</th><th>Subject</th><th>Files</th></tr>
`

const previewIndexRow = `<tr><td><code>%s</code></td><td>%s</td><td><a href="%s.html">html</a> · <a href="%s.eml">eml</a> · <a href="%s.txt">txt</a></td></tr>
`

const previewIndexFooter = `</table>
</main>
</body>
</html>
`
