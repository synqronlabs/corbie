<p align="center">
  <a href="https://corbie.sh/">
    <picture>
      <source media="(prefers-color-scheme: dark)" srcset=".github/readme/hero-dark.webp" />
      <source media="(prefers-color-scheme: light)" srcset=".github/readme/hero-light.webp" />
      <img src=".github/readme/hero-light.webp" alt="Corbie is an open source alternative to Amazon SES." width="100%" />
    </picture>
  </a>
</p>

<p align="center">
  <strong>Send and receive email over SMTP. Route each message with Lua.</strong><br />
  Your app can pull incoming mail and delivery events even behind CGNAT or a firewall.
</p>

<p align="center">
  <a href="docs/concepts/start-here/quickstart.md">
    <picture>
      <source media="(prefers-color-scheme: dark)" srcset=".github/readme/button-quickstart-dark.webp" />
      <source media="(prefers-color-scheme: light)" srcset=".github/readme/button-quickstart-light.webp" />
      <img src=".github/readme/button-quickstart-light.webp" alt="Send your first email" width="218" />
    </picture>
  </a>
  <a href="https://corbie.sh/docs/">
    <picture>
      <source media="(prefers-color-scheme: dark)" srcset=".github/readme/button-docs-dark.webp" />
      <source media="(prefers-color-scheme: light)" srcset=".github/readme/button-docs-light.webp" />
      <img src=".github/readme/button-docs-light.webp" alt="Read the docs" width="174" />
    </picture>
  </a>
</p>

<p align="center">
  <sub>Inbound &amp; submission SMTP · Sandboxed Lua 5.4 · WebSocket event stream · TypeScript, Python, Go &amp; Java SDKs · Pre-release</sub>
</p>

<p align="center">
  <a href="https://github.com/synqronlabs/corbie/releases/latest"><img alt="Latest release" src="https://img.shields.io/github/v/release/synqronlabs/corbie?style=flat-square&labelColor=25272d&color=1055c9&label=release" /></a>
  <a href="https://github.com/synqronlabs/corbie/actions/workflows/ci.yml"><img alt="CI" src="https://img.shields.io/github/actions/workflow/status/synqronlabs/corbie/ci.yml?branch=main&style=flat-square&labelColor=25272d&color=1055c9&label=CI" /></a>
  <a href="go.mod"><img alt="Go version" src="https://img.shields.io/github/go-mod/go-version/synqronlabs/corbie?style=flat-square&labelColor=25272d&color=1055c9&logo=go&logoColor=white" /></a>
  <a href="LICENSE"><img alt="License: AGPL-3.0" src="https://img.shields.io/badge/license-AGPL--3.0-1055c9?style=flat-square&labelColor=25272d" /></a>
  <a href="https://corbie.sh/docs/"><img alt="Docs" src="https://img.shields.io/badge/docs-corbie.sh-1055c9?style=flat-square&labelColor=25272d" /></a>
  <a href="https://github.com/synqronlabs/corbie"><img alt="GitHub stars" src="https://img.shields.io/github/stars/synqronlabs/corbie?style=flat-square&labelColor=25272d&color=1055c9&logo=github" /></a>
</p>

<p align="center">
  <sub><a href="#why-corbie">Why Corbie</a> · <a href="#lua-routing">Lua routing</a> · <a href="#event-stream">Event stream</a> · <a href="#modern-smtp">Modern SMTP</a> · <a href="#deliverability">Deliverability &amp; analytics</a> · <a href="#sdks">SDKs</a> · <a href="#get-started">Get started</a></sub>
</p>

<br />

<a name="why-corbie"></a>

<p align="center">
  <a href="#why-corbie">
    <picture>
      <source media="(prefers-color-scheme: dark)" srcset=".github/readme/heading-why-dark.webp" />
      <source media="(prefers-color-scheme: light)" srcset=".github/readme/heading-why-light.webp" />
      <img src=".github/readme/heading-why-light.webp" alt="Both directions, one governed path" width="560" />
    </picture>
  </a>
</p>

<p align="center">
  Most email APIs hide SMTP behind a single JSON send endpoint. Corbie owns both directions:<br />
  receive mail, scan it, route it in Lua, and deliver it from one control plane.
</p>

<table>
  <tr>
    <td width="50%"><strong>Works behind CGNAT and firewalls.</strong><br />Your workers connect out over WebSocket using the listener's credential to pull incoming mail and delivery events. No public webhook URL needed.</td>
    <td width="50%"><strong>Four DNS records, no SPF sprawl.</strong><br />Verify a domain with three CNAMEs (<code>bounces</code>, <code>s1</code>, <code>s2</code>) and one <code>_dmarc</code> TXT record. You never touch your root <code>@</code> SPF record, and DKIM keys rotate without downtime.</td>
  </tr>
  <tr>
    <td><strong>Separate streams and IP pools.</strong><br />Keep transactional mail and marketing campaigns on separate listeners. Deliver through shared or dedicated IP pools with automatic warmup and throttling.</td>
    <td><strong>Isolated workspaces.</strong><br />Domains, listeners, credentials, routing scripts, suppressions, and sender reputation stay separated per workspace at both the API and database layers.</td>
  </tr>
</table>

<p align="center">
  <a href="docs/concepts/start-here/why-corbie.md">Why Corbie</a> · <a href="docs/concepts/domains/outbound-dns.md">Domains &amp; DNS</a> · <a href="docs/concepts/sending-and-receiving/README.md">Listeners &amp; streams</a>
</p>

<br />

<a name="lua-routing"></a>

<p align="center">
  <a href="#lua-routing">
    <picture>
      <source media="(prefers-color-scheme: dark)" srcset=".github/readme/heading-routing-dark.webp" />
      <source media="(prefers-color-scheme: light)" srcset=".github/readme/heading-routing-light.webp" />
      <img src=".github/readme/heading-routing-light.webp" alt="Route every message with Lua" width="500" />
    </picture>
  </a>
</p>

<p align="center">
  Every listener runs a small <strong>Lua 5.4</strong> script before SMTP acceptance finishes.<br />
  Check auth verdicts, spam scores, headers, or your own HTTP service, then decide what happens next.
</p>

<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset=".github/readme/scripts-dark.webp" />
    <source media="(prefers-color-scheme: light)" srcset=".github/readme/scripts-light.webp" />
    <img src=".github/readme/scripts-light.webp" width="100%" alt="A listener routing script inspects a message, calls an external endpoint via corbie.http, and branches to relay to a mail server and archive a copy to S3." />
  </picture>
</p>

- **Read what arrived:** Check session and TLS info, envelope addresses, decoded headers, SPF/DKIM/DMARC/ARC results (`mail.auth`), [Rspamd](https://rspamd.com/) spam and malware verdicts (`mail.verdicts`), and opt-in text, links, and attachment metadata.
- **Ask your own service:** Call a registered HTTPS endpoint with `corbie.http` (HMAC-SHA256 signed, SSRF-guarded, circuit-broken) while the SMTP session is still open.
- **Stage effects, pick one outcome:** Archive `.eml` copies to S3, forward with DKIM, ARC, and SRS intact, tag headers without breaking signatures, or add Bcc recipients. Finish with `deliver`, `relay`, `reply`, `drop`, `reject`, or `defer`.
- **Sandboxed and reversible:** Scripts run in WebAssembly with a 1 s time limit and 8 MiB memory cap. Drafts validate before saving, publishes are versioned for one-step rollback, and MTA faults fail safe with `451`.

<details>
<summary><strong>Example: quarantine spam, check an HTTP endpoint, archive, and relay in Lua</strong></summary>

```lua
local deps = {
  endpoint = { "risk-check" },
  storage  = { "mail-archive" },
  relay    = { "mailhub" },
}

function handle(mail, corbie)
  if mail.verdicts.has_malware then
    return corbie.reject{ code = 550, enhanced = "5.7.1", text = "malware detected" }
  end

  local check = corbie.http{
    ref = "risk-check",
    method = "POST",
    timeout_ms = 500,
    headers = { ["content-type"] = "application/json" },
    body = corbie.json:encode{ from = mail.from.address, subject = mail.message.subject },
  }

  if mail.verdicts.is_spam or (check.status == 200 and check.json and check.json.verdict == "quarantine") then
    corbie.archive:s3{ ref = "mail-archive", key = "quarantine/" .. mail.message.ref .. ".eml" }
    return corbie.drop{ reason = "quarantined" }
  end

  corbie.archive:s3{ ref = "mail-archive", key = mail.received_at.yyyy .. "/" .. mail.message.ref .. ".eml" }
  return corbie.relay:smtp{ ref = "mailhub" }
end
```

See [Writing Routing Scripts](docs/concepts/routing-and-actions/routing-scripts.md), [Script Recipes](docs/concepts/routing-and-actions/recipes.md), and the [Routing Scripts Reference](docs/reference/routing-scripts.md).

</details>

<br />

<a name="event-stream"></a>

<p align="center">
  <a href="#event-stream">
    <picture>
      <source media="(prefers-color-scheme: dark)" srcset=".github/readme/heading-events-dark.webp" />
      <source media="(prefers-color-scheme: light)" srcset=".github/readme/heading-events-light.webp" />
      <img src=".github/readme/heading-events-light.webp" alt="Stream events behind any firewall" width="560" />
    </picture>
  </a>
</p>

<p align="center">
  Pull acceptance and delivery attempt events over a WebSocket (<code>wss://</code>) using your listener's<br />
  existing credential. No public webhook server or firewall rules needed.
</p>

<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset=".github/readme/stream-dark.webp" />
    <source media="(prefers-color-scheme: light)" srcset=".github/readme/stream-light.webp" />
    <img src=".github/readme/stream-light.webp" width="100%" alt="A durable queue of received, delivered, and deferred mail events pulled and acknowledged by an application worker." />
  </picture>
</p>

- **Same credential as SMTP:** Authenticate with the listener's `username` and `secret`.
- **Durable work queue:** Events stay queued for 24 hours until your worker calls `Ack()`. Multiple workers with the same credential share the queue automatically.
- **Raw `.eml` on demand:** Inbound `accepted` events carry a signed, single-message Bearer JWT (~25-hour TTL) and SHA-256 hash so your code can stream the full `.eml` and attachments when needed.
- **Real SMTP telemetry:** Every `attempt` event (`smtp` or `s3`) includes `source_ip`, `remote_host`, `smtp_code`, `enhanced_status_code`, normalized `reason`, remote banner, and `next_retry_at_utc`.

<details>
<summary><strong>Example: consume events and stream raw .eml messages in TypeScript</strong></summary>

```ts
import { NotificationClient } from "@corbie-js/mail/notify";
import { fetchAndParseRawEmail } from "@corbie-js/mail/mime";

const client = await NotificationClient.connect({
  url: notificationsUrl,
  username: process.env.CORBIE_KEY_PREFIX!,
  secret: process.env.CORBIE_KEY_SECRET!,
  listener: listenerId,
});

// Returning acknowledges the event; throwing leaves it queued for redelivery.
await client.consume(async (event) => {
  if (event.kind === "accepted" && event.accepted.rawEmail) {
    const email = await fetchAndParseRawEmail(event.accepted.rawEmail);
    console.log(email.subject, email.attachments.length);
  } else if (event.kind === "attempt") {
    console.log(event.attempt.channel, event.attempt.status, event.attempt.smtpCode);
  }
});
```

See [Client Notification Stream](docs/concepts/webhooks-and-events/client-notification-stream.md) and [Event Payloads & Raw Email Access](docs/concepts/webhooks-and-events/raw-email-access.md).

</details>

<br />

<a name="modern-smtp"></a>

<p align="center">
  <a href="#modern-smtp">
    <picture>
      <source media="(prefers-color-scheme: dark)" srcset=".github/readme/heading-smtp-dark.webp" />
      <source media="(prefers-color-scheme: light)" srcset=".github/readme/heading-smtp-light.webp" />
      <img src=".github/readme/heading-smtp-light.webp" alt="Modern SMTP, not 1982" width="400" />
    </picture>
  </a>
</p>

<p align="center">
  Built on Corbie's open-source SMTP engine, <a href="https://github.com/synqronlabs/raven"><code>raven</code></a>, with modern IETF<br />
  extensions across submission, inbound MTA, and outbound delivery.
</p>

| Extension | RFC | What it gives your application |
| --- | --- | --- |
| **`CHUNKING` (`BDAT`) & `BINARYMIME`** | [RFC 3030](https://www.rfc-editor.org/rfc/rfc3030.html) | Stream payloads in sized byte chunks without dot-stuffing or `354` round-trip stalls. |
| **`DELIVERBY`** | [RFC 2852](https://www.rfc-editor.org/rfc/rfc2852.html) | Set hard delivery deadlines (`BY=300;R`) so stale 2FA or OTP codes expire instead of arriving hours late. |
| **`REQUIRETLS`** | [RFC 8689](https://www.rfc-editor.org/rfc/rfc8689.html) | Require verified TLS on the outbound MX hop and fail rather than falling back to cleartext. |
| **`PIPELINING`** | [RFC 2920](https://www.rfc-editor.org/rfc/rfc2920.html) | Batch `MAIL FROM`, multiple `RCPT TO`, and `BDAT` commands in a single network flight. |
| **`DSN`** | [RFC 3461](https://www.rfc-editor.org/rfc/rfc3461.html) | Preserve Delivery Status Notification parameters (`RET`, `ENVID`, `NOTIFY`, `ORCPT`) across inbound relays and forwards. |
| **`SMTPUTF8` & `8BITMIME`** | [RFC 6531](https://www.rfc-editor.org/rfc/rfc6531.html) · [RFC 6152](https://www.rfc-editor.org/rfc/rfc6152.html) | Native UTF-8 mailbox local parts and internationalized headers with automatic outbound enforcement. |
| **`Message-ID` deduplication** | [RFC 5322](https://www.rfc-editor.org/rfc/rfc5322.html) | Best-effort 24-hour submission idempotency per workspace, listener, `Message-ID`, and recipient. |

<details>
<summary><strong>Example: send with DELIVERBY and REQUIRETLS in Go</strong></summary>

```go
client, err := mail.New(
	mail.WithAddress(submissionHost, mail.DefaultAddressPort),
	mail.WithCredentials(os.Getenv("CORBIE_KEY_PREFIX"), os.Getenv("CORBIE_KEY_SECRET")),
)
if err != nil {
	log.Fatal(err)
}
defer client.Close()

result, err := client.Send(ctx, mail.NewMessage().
	From("Acme <noreply@acme.example>").
	To("customer@example.com").
	Subject("Your verification code: 428193").
	Text("Your code is 428193. It expires in 10 minutes.").
	DeliveryBy(mail.DeliveryBy{Within: 10 * time.Minute, Mode: mail.DeliveryReturn}).
	RequireTLS())
```

See [High-Performance SMTP Extensions](docs/concepts/sending-and-receiving/smtp-extensions.md).

</details>

<br />

<a name="deliverability"></a>

<p align="center">
  <a href="#deliverability">
    <picture>
      <source media="(prefers-color-scheme: dark)" srcset=".github/readme/heading-deliverability-dark.webp" />
      <source media="(prefers-color-scheme: light)" srcset=".github/readme/heading-deliverability-light.webp" />
      <img src=".github/readme/heading-deliverability-light.webp" alt="Deliverability and analytics" width="460" />
    </picture>
  </a>
</p>

<p align="center">
  Edge agents warm up sending IPs and back off when destination servers throttle.<br />
  Bounces, complaints, and a 730-day mail ledger close the loop.
</p>

<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset=".github/readme/analytics-dark.webp" />
    <source media="(prefers-color-scheme: light)" srcset=".github/readme/analytics-light.webp" />
    <img src=".github/readme/analytics-light.webp" width="100%" alt="Delivered and deferred weekly message counts broken down by day." />
  </picture>
</p>

- **Edge IP pools and warmup:** `corbie edge` runs on the hosts that hold your sending IPs, pacing new IPs through daily warmup steps and throttling per destination MX on `421` and `4.7.x` responses.
- **Automatic suppressions:** Signed return paths (`b+<token>@bounces.<domain>`) match synchronous rejections, [RFC 3464](https://www.rfc-editor.org/rfc/rfc3464.html) bounces, [RFC 5965](https://www.rfc-editor.org/rfc/rfc5965.html) spam complaints, and [RFC 8058](https://www.rfc-editor.org/rfc/rfc8058.html) one-click unsubscribes back to your suppression list.
- **Rspamd scanning and training:** Scan incoming mail for spam and malware, and feed `.eml` samples (`learnSpam` / `learnHam`) over HTTP to train per-listener Bayesian filters.
- **Nine analytics endpoints:** Inspect delivery rates, time series, SMTP code breakdowns, period comparisons, 168-cell activity heatmaps, and per-domain retry lifecycles across 17 metrics and 20 dimensions.

<p align="center">
  <a href="docs/concepts/sending-and-receiving/ip-pools.md">IP pools &amp; warmup</a> · <a href="docs/concepts/deliverability/bounces-and-complaints.md">Bounces &amp; suppressions</a> · <a href="docs/concepts/deliverability/analytics.md">Mail analytics API</a>
</p>

<br />

<a name="sdks"></a>

<p align="center">
  <a href="#sdks">
    <picture>
      <source media="(prefers-color-scheme: dark)" srcset=".github/readme/heading-sdks-dark.webp" />
      <source media="(prefers-color-scheme: light)" srcset=".github/readme/heading-sdks-light.webp" />
      <img src=".github/readme/heading-sdks-light.webp" alt="Integrate in your stack" width="400" />
    </picture>
  </a>
</p>

<p align="center">
  First-party mail and control-plane SDKs, backed by the <a href="openapi/">OpenAPI contract</a>.
</p>

| Language | Mail runtime (`SMTP`, `notify`, `mime`, `webhook`, `feedback`) | Control Plane API |
| --- | --- | --- |
| **TypeScript** | [`@corbie-js/mail`](https://synqronlabs.github.io/corbie-js) | [`@corbie-js/admin`](https://synqronlabs.github.io/corbie-admin-js/) |
| **Python** | [`corbie`](https://synqronlabs.github.io/corbie-py/) | — |
| **Go** | [`corbie-go/mail`](https://github.com/synqronlabs/corbie-go) | [`corbie-go/admin`](https://github.com/synqronlabs/corbie-go) |
| **Java** | [`sh.corbie:mail`](https://synqronlabs.github.io/corbie-java/mail/) | [`sh.corbie:admin`](https://synqronlabs.github.io/corbie-java/admin/) |

<p align="center">
  <sub>Control-plane SDKs use scoped workspace bearer tokens; mail SDKs use listener credentials (<code>username</code> + <code>secret</code>).</sub>
</p>

<br />

<a name="get-started"></a>

<p align="center">
  <a href="#get-started">
    <picture>
      <source media="(prefers-color-scheme: dark)" srcset=".github/readme/heading-started-dark.webp" />
      <source media="(prefers-color-scheme: light)" srcset=".github/readme/heading-started-light.webp" />
      <img src=".github/readme/heading-started-light.webp" alt="Get started" width="240" />
    </picture>
  </a>
</p>

<p align="center">
  Verify a domain with four DNS records, mint a listener credential, and send your first email in minutes.
</p>

<p align="center">
  <a href="docs/concepts/start-here/quickstart.md">Quickstart guide</a> · <a href="docs/guides/README.md">Framework sending guides</a> · <a href="https://corbie.sh/docs/reference/api/">Control Plane API reference</a> · <a href="docs/README.md">All documentation</a>
</p>

<details>
<summary><strong>Build from source &amp; run locally</strong></summary>

You need the Go toolchain pinned in [`go.mod`](go.mod), `make`, and Docker or Podman for integration tests and images. `make generate` installs the remaining pinned tools it needs:

```sh
make generate   # generated code and the routing-script sandbox; needed after a fresh clone
make build      # builds bin/corbie
make test       # unit tests with the race detector
```

`make dev-up` runs the full platform on a local k3d cluster with a simulated outside world for DNS and delivery. See [`deploy/local/README.md`](deploy/local/README.md) for prerequisites and usage, or `make help` for every target.

</details>

<details>
<summary><strong>Container images &amp; cosign verification</strong></summary>

Each commit to `main` and each release tag publishes `ghcr.io/synqronlabs/corbie` for `linux/amd64` and `linux/arm64`, with an SBOM and provenance signed by [`.github/workflows/image.yml`](.github/workflows/image.yml). Verify an image before running it:

```sh
cosign verify ghcr.io/synqronlabs/corbie:<tag> \
  --certificate-identity-regexp '^https://github.com/synqronlabs/corbie/\.github/workflows/image\.yml@' \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com
```

</details>

<br />

<a name="build-with-us"></a>

<p align="center">
  <a href="#build-with-us">
    <picture>
      <source media="(prefers-color-scheme: dark)" srcset=".github/readme/heading-build-dark.webp" />
      <source media="(prefers-color-scheme: light)" srcset=".github/readme/heading-build-light.webp" />
      <img src=".github/readme/heading-build-light.webp" alt="Build with us" width="260" />
    </picture>
  </a>
</p>

<p align="center">
  Corbie is open source under the <a href="LICENSE">GNU Affero General Public License, version 3</a>.<br />
  Read <a href="ARCHITECTURE.md">ARCHITECTURE.md</a> for the code map, <a href="CONTRIBUTING.md">CONTRIBUTING.md</a> and <a href="docs/style.md">docs/style.md</a> to propose a change, or report vulnerabilities privately via <a href="SECURITY.md">SECURITY.md</a>.
</p>
