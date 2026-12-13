// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package autoreplytmpl

import (
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// parityUpdate regenerates the dashboard parity fixture from this policy.
var parityUpdate = flag.Bool("parity-update", false, "rewrite the dashboard content-policy parity fixture")

// parityFixturePath is the fixture the dashboard reads to prove its browser-side
// mirror of this policy still matches.
var parityFixturePath = filepath.Join("testdata", "template-policy-parity.json")

type parityCase struct {
	Description string `json:"description"`
	Input       string `json:"input"`
	Sanitized   string `json:"sanitized"`
}

type parityFixture struct {
	Policy     string       `json:"policy"`
	Regenerate string       `json:"regenerate"`
	Cases      []parityCase `json:"cases"`
}

// parityCorpus covers every decision the policy makes: element allowlisting,
// unwrapping, content removal, per-element attribute rules, URL validation,
// link rewriting, inline CSS filtering, and entity re-serialisation.
func parityCorpus() []struct {
	description string
	input       string
} {
	return []struct {
		description string
		input       string
	}{
		{
			description: "every allowed element and its attributes survive",
			input: `<p><a href="https://example.com/a">a</a><abbr title="abbr">abbr</abbr><acronym>acronym</acronym><b>b</b><bdi>bdi</bdi><bdo dir="rtl">bdo</bdo><blockquote cite="/q">bq</blockquote><br><cite>cite</cite><code>code</code><del datetime="2026-01-02">del</del><details open>details</details><dfn>dfn</dfn><em>em</em><i>i</i><ins datetime="2026-01-02">ins</ins><mark>mark</mark><q cite="/q">q</q><s>s</s><samp>samp</samp><small>small</small><span>span</span><strike>strike</strike><strong>strong</strong><sub>sub</sub><sup>sup</sup><time datetime="2026-01-02">time</time><tt>tt</tt><u>u</u><var>var</var><wbr></p>` +
				`<article>article</article><aside>aside</aside><div>div</div><figcaption>figcaption</figcaption><figure>figure</figure><h1>h1</h1><h2>h2</h2><h3>h3</h3><h4>h4</h4><h5>h5</h5><h6>h6</h6><hgroup>hgroup</hgroup><hr><p>p</p><pre>pre</pre><section>section</section><summary>summary</summary>` +
				`<ol type="1"><li value="1">li</li></ol><ul><li>li</li></ul><dl><dt>dt</dt><dd>dd</dd></dl>` +
				`<table width="600"><caption>caption</caption><colgroup span="1"><col align="left" width="10"></colgroup><thead><tr><th scope="col">th</th></tr></thead><tbody><tr><td>td</td></tr></tbody><tfoot><tr><td>tfoot</td></tr></tfoot></table>` +
				`<img src="https://example.com/a.png" alt="img" width="1" height="1"><map name="m"><area shape="rect" coords="1,2,3,4" href="https://example.com/a" alt="area"></map>` +
				`<meter value="1" min="0" max="2">meter</meter><progress value="1" max="2">progress</progress><rp>rp</rp><rt>rt</rt><ruby>ruby</ruby>`,
		},
		{
			description: "every allowed inline style property survives",
			input:       `<p style="background-color:#fff;border:1px solid #000;border-collapse:collapse;border-color:#ccc;border-radius:4px;border-style:solid;border-width:1px;color:#333;font-family:Arial,sans-serif;font-size:12px;font-style:italic;font-weight:bold;height:10px;letter-spacing:1px;line-height:1.5;margin:0 auto;max-width:600px;padding:4px;text-align:center;text-decoration:none;text-transform:uppercase;vertical-align:middle;width:100%;word-break:break-word">styles</p>`,
		},
		{
			description: "attributes outside the policy are removed",
			input: `<p align="left" bgcolor="#ffffff" class="c" data-id="1" role="presentation" valign="top">attrs</p>` +
				`<table align="center" border="1" cellpadding="2" cellspacing="0" role="presentation" bgcolor="#eee" height="10" width="600"><tr><td nowrap colspan="2" rowspan="1" headers="h" abbr="a" scope="col" width="50%">cell</td></tr></table>` +
				`<img src="https://example.com/a.png" alt="a" border="0" align="left" hspace="1" vspace="1" longdesc="x"><a href="https://example.com" target="_blank" rel="noopener" name="n" download="d">link</a>`,
		},
		{
			description: "every per-element attribute rule survives",
			input: `<bdi dir="ltr">bdi</bdi><del cite="/c" datetime="2026-01-02">del</del>` +
				`<ins cite="/c" datetime="2026-01-02">ins</ins><li type="square">li</li>` +
				`<meter low="0" high="2" optimum="1" value="1" min="0" max="2">meter</meter>` +
				`<map name="m"><area rel="external" shape="rect" coords="1,2,3,4" href="/a" alt="A"></map>` +
				`<table width="600"><colgroup align="left" valign="top" height="10" width="100"><col align="left" valign="top" width="10" span="1"></colgroup>` +
				`<thead align="left" valign="top"><tr align="center" valign="middle"><th abbr="a" headers="h" height="10" width="10%" nowrap rowspan="1" valign="top" scope="col">th</th></tr></thead>` +
				`<tbody align="left" valign="top"><tr><td height="10">td</td></tr></tbody>` +
				`<tfoot align="left" valign="top"><tr><td>tfoot</td></tr></tfoot></table>`,
		},
		{
			description: "attribute values outside the pattern are removed",
			input: `<p dir="sideways" lang="e">p</p><a href="httpx://example.com">scheme</a><bdo dir="sideways">bdo</bdo>` +
				`<img src="https://example.com/a.png" width="auto" height="50%" align="banana" usemap="map">` +
				`<table><colgroup><col span="x" align="left"></colgroup><tbody><tr><td colspan="two" rowspan="1" scope="diagonal" align="centre">cell</td></tr></tbody></table>` +
				`<ol type="roman"><li value="one">li</li></ol><area shape="hex" coords="1,2,three" href="https://example.com/a" alt="ok">` +
				`<time datetime="yesterday">time</time><map name="bad name">map</map><meter value="half">meter</meter>`,
		},
		{
			description: "plain paragraph with a template action in element text",
			input:       `<p>Hello {{.mailbox.address}}</p>`,
		},
		{
			description: "headings and inline formatting are kept",
			input:       `<h1>Title</h1><h3>Sub</h3><p><strong>bold</strong> <em>italic</em> <u>u</u> <s>s</s> <strike>st</strike> <small>sm</small> <code>c</code> <mark>m</mark> <sub>2</sub><sup>3</sup></p>`,
		},
		{
			description: "block elements and language attributes are kept",
			input:       `<div dir="rtl" lang="ar" id="body-1" title="Greeting"><p>Hello</p><hr><blockquote cite="/quoted">quote</blockquote></div>`,
		},
		{
			description: "class and other unlisted attributes are removed",
			input:       `<p class="preheader" data-id="1" style="color:#333">x</p>`,
		},
		{
			description: "absolute link is kept with nofollow and without target",
			input:       `<a href="https://example.com/path?a=1&amp;b=2" target="_blank" rel="noopener">site</a>`,
		},
		{
			description: "mailto and relative links are kept",
			input:       `<a href="mailto:support@example.com">mail</a> <a href="/help">help</a> <a href="#top">top</a>`,
		},
		{
			description: "tel, javascript, and data link schemes are removed",
			input:       `<a href="tel:+15551234">phone</a> <a href="javascript:alert(1)">js</a> <a href="data:text/html;base64,PHNjcmlwdD4=">data</a>`,
		},
		{
			description: "link is unwrapped when no attribute survives",
			input:       `<a name="anchor" onclick="steal()">anchor text</a>`,
		},
		{
			description: "image keeps its allowed attributes and loses the rest",
			input:       `<img src="https://example.com/a.png" alt="Logo" width="600" height="120" border="0" align="middle" usemap="#m1" class="hero" style="width:100%;height:auto">`,
		},
		{
			description: "image without a surviving source is unwrapped",
			input:       `<img src="javascript:alert(1)" alt="x">`,
		},
		{
			description: "layout table attributes outside the policy are removed",
			input:       `<table align="center" border="1" cellpadding="4" cellspacing="0" bgcolor="#ffffff" role="presentation" width="600" summary="Layout"><thead><tr><th scope="col" colspan="2" align="left">Head</th></tr></thead><tbody><tr><td valign="top" align="center" nowrap width="300">Cell</td></tr></tbody><tfoot><tr><td align="right">Foot</td></tr></tfoot></table>`,
		},
		{
			description: "column and list elements keep their own attribute rules",
			input:       `<ol type="a" start="3"><li value="2">two</li><li>three</li></ol><ul type="square"><li>item</li></ul><dl><dt>term</dt><dd>definition</dd></dl>`,
		},
		{
			description: "image map and area elements are kept",
			input:       `<map name="m1"><area shape="rect" coords="1,2,3,4" href="https://example.com/a" alt="A"></map>`,
		},
		{
			description: "text-level data elements are kept",
			input:       `<p><time datetime="2026-01-02">today</time> <meter value="0.5" min="0" max="1">50%</meter> <progress value="1" max="4">1/4</progress> <abbr title="Application">app</abbr></p>`,
		},
		{
			description: "active content is removed with its content",
			input:       `<script>alert(1)</script><style>body{display:none}</style><noscript>fallback</noscript><title>doc</title><iframe src="https://evil.example">frame</iframe><object data="https://evil.example">object</object>`,
		},
		{
			description: "non-visible and form elements are unwrapped",
			input:       `<form action="https://evil.example"><label>Name</label><input name="p"><button>Send</button><select><option>one</option></select><textarea>notes</textarea></form>`,
		},
		{
			description: "font and center markup is dropped but text is kept",
			input:       `<center><font color="red">centered</font></center>`,
		},
		{
			description: "document wrapper markup is dropped",
			input:       "\n<html><head><meta charset=\"utf-8\"><meta name=\"viewport\" content=\"width=device-width\"></head><body><p>Body</p></body></html>\n",
		},
		{
			description: "conditional comments are removed",
			input:       `<!--[if mso]><table><tr><td>outlook</td></tr></table><![endif]--><p>after</p>`,
		},
		{
			description: "event handlers are removed and the element survives",
			input:       `<p onclick="steal()" onmouseover="steal()">Hi</p>`,
		},
		{
			description: "inline style keeps allowed properties and drops the rest",
			input:       `<p style="color:#333;font-family:Arial,Helvetica,sans-serif;font-size:14px;position:fixed;display:none;float:left;background-image:url(https://evil.example/x.png)">styled</p>`,
		},
		{
			description: "important markers and unsafe css values are removed",
			input:       `<p style="color:#333 !important;width:calc(100% - 20px);max-width:600px">sized</p>`,
		},
		{
			description: "quoted css values with semicolons stay one declaration",
			input:       `<p style='font-family:"A;B",sans-serif;color:red'>quoted</p>`,
		},
		{
			description: "color functions the policy allows are kept",
			input:       `<p style="background-color:rgba(0,0,0,0.5);color:#abcdef">colour</p>`,
		},
		{
			description: "style survives on every element, including ones with no style control",
			input: `<a style="color:red" href="/x">a</a><blockquote style="color:red">bq</blockquote><div style="color:red">div</div>` +
				`<h1 style="color:red">h1</h1><h2 style="color:red">h2</h2><h3 style="color:red">h3</h3><h4 style="color:red">h4</h4><h5 style="color:red">h5</h5><h6 style="color:red">h6</h6>` +
				`<img style="width:1px" src="https://example.com/a.png" alt="img"><ol style="color:red"><li style="color:red">li</li></ol>` +
				`<p style="color:red">p</p><span style="color:red">span</span>` +
				`<table style="width:100%"><thead style="color:red"><tr style="color:red"><th style="color:red">th</th></tr></thead><tbody style="color:red"><tr><td style="color:red">td</td></tr></tbody><tfoot style="color:red"><tr><td>tfoot</td></tr></tfoot></table>` +
				`<ul style="color:red"><li>ul</li></ul><b style="color:red">bold</b><strong style="color:red">strong</strong><code style="color:red">code</code>`,
		},
		{
			description: "an emptied style attribute is removed and the element survives",
			input:       `<b style="position:fixed;display:none">bold</b><td style="float:left">orphan cell</td>`,
		},
		{
			description: "entities are re-serialised",
			input:       `<p>a &amp; b &lt; c&nbsp;d&nbsp;</p>`,
		},
		{
			description: "misnested markup is passed through",
			input:       `<p><div>block in paragraph</div></p><table><td>orphan cell</td></table>`,
		},
		{
			description: "bidirectional isolation keeps its required attribute",
			input:       `<p><bdo dir="rtl">reversed</bdo> <bdi>isolate</bdi></p>`,
		},
		{
			description: "plain text without markup is preserved",
			input:       `Just a line of text`,
		},
	}
}

// TestHTMLPolicyParityCorpusCoverage fails when a policy list grows without a
// corpus case. Without it, a new styled element or CSS property could ship
// without pinning what the dashboard mirror does with it.
func TestHTMLPolicyParityCorpusCoverage(t *testing.T) {
	var corpus strings.Builder
	for _, testCase := range parityCorpus() {
		corpus.WriteString(testCase.input)
		corpus.WriteString("\n")
	}
	source := corpus.String()
	for _, element := range htmlBodyStyledElements {
		require.Contains(t, source, "<"+element+" ", "add a parity corpus case that styles <%s>", element)
	}
	for _, property := range htmlBodyStyledProperties {
		require.Contains(t, source, property+":", "add a parity corpus case that uses the %s property", property)
	}
}

// TestHTMLPolicyParityFixture keeps the dashboard's browser-side mirror of this
// policy honest. Run it with -parity-update after an intentional policy change,
// then review the fixture diff.
func TestHTMLPolicyParityFixture(t *testing.T) {
	fixture := parityFixture{
		Policy:     "bluemonday v1.0.27 UGCPolicy plus the inline-style extension in mail/autoreplytmpl/htmlpolicy.go",
		Regenerate: "go test ./mail/autoreplytmpl -run TestHTMLPolicyParityFixture -parity-update",
	}
	for _, testCase := range parityCorpus() {
		sanitized, err := SanitizeHTMLBody(testCase.input)
		require.NoError(t, err, testCase.description)
		fixture.Cases = append(fixture.Cases, parityCase{
			Description: testCase.description,
			Input:       testCase.input,
			Sanitized:   sanitized,
		})
	}

	encoded, err := json.MarshalIndent(fixture, "", "\t")
	require.NoError(t, err)
	encoded = append(encoded, '\n')

	if *parityUpdate {
		require.NoError(t, os.MkdirAll(filepath.Dir(parityFixturePath), 0o755))
		require.NoError(t, os.WriteFile(parityFixturePath, encoded, 0o644))
		return
	}

	existing, err := os.ReadFile(parityFixturePath)
	require.NoError(t, err, "read the dashboard parity fixture; run the regenerate command in the test comment")
	require.Equal(t, string(existing), string(encoded),
		"the dashboard parity fixture is stale; regenerate it with the command in the test comment")
}
