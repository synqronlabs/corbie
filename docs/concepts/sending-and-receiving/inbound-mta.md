---
title: Inbound Mail (MTA Listeners)
description: Receive mail from the Internet with per-recipient routing contexts, SPF/DKIM/DMARC/ARC verification, and Rspamd spam and malware scanning.
sidebar:
  order: 4
---

An **MTA Listener** (`listener_type: "mta"`) receives incoming email from external mail servers for domains bound to it via verified [Inbound Routes](../domains/inbound-routes.md).

## Independent per-recipient routing contexts

In SMTP, a single incoming message transaction can name multiple `RCPT TO` recipients even across different domains or mailboxes in your workspace:

```text
MAIL FROM:<customer@sender.org>
RCPT TO:<support@acme.com>
RCPT TO:<archive@acme.com>
RCPT TO:<unknown@unverified.org>
```

Corbie evaluates **each accepted recipient as its own isolated routing context**:

1. **At `RCPT TO` time:** Each recipient domain is checked independently against verified Inbound Routes. An unknown or unverified domain is rejected immediately with `550` without aborting valid sibling recipients.
2. **After `DATA` / `BDAT`:** The bound MTA listener's [routing script](../routing-and-actions/routing-scripts.md) runs once for each accepted recipient, independently.
3. **Mixed outcomes are safe:** If the script relays mail for `support@acme.com` (`corbie.relay:smtp`) but rejects `spamtrap@acme.com` (`corbie.reject`), Corbie drops only the rejected recipient context, records a workspace-visible inbound routing outcome, and delivers the accepted sibling normally. A defer (`corbie.defer`) from any recipient defers the whole message, so the sender's retry never repeats a side effect.

> [!TIP]
> **Inspecting policy rejections**
>
> When an inbound routing script rejects a recipient, Corbie persists the outcome (with the script revision that decided it) so you can audit why a message was refused without generating backscatter bounce DSNs. Query persisted rejections with `GET /v1/tenants/{slug}/inbound-routing-outcomes`.

## Built-in authentication verification

Before running your routing script, Corbie verifies the incoming message's cryptographic authentication **once** and exposes it as `mail.auth`:

| Variable | Possible values | Description |
| --- | --- | --- |
| `mail.auth.spf.status` | `"pass"`, `"fail"`, `"softfail"`, `"neutral"`, `"none"`, `"temperror"`, `"permerror"` | SPF check on the connecting IP and the `MAIL FROM` identity, or the HELO identity for a null `MAIL FROM:<>` ([RFC 7208 §2.4](https://www.rfc-editor.org/rfc/rfc7208.html#section-2.4)). |
| `mail.auth.dkim.status` | `"pass"`, `"fail"`, `"policy"`, `"neutral"`, `"none"`, `"temperror"`, `"permerror"` | Aggregate result of verifying `DKIM-Signature` headers on the message. |
| `mail.auth.dkim.any_pass` | `true`, `false` | Whether at least one `DKIM-Signature` verified. |
| `mail.auth.dkim.any_aligned_pass` | `true`, `false` | Whether at least one passing signature aligns with the `From:` domain. |
| `mail.auth.dmarc.status` | `"pass"`, `"fail"`, `"none"`, `"temperror"`, `"permerror"` | DMARC policy evaluation and alignment with the `From:` domain. |
| `mail.auth.dmarc.aligned_spf_pass` | `true`, `false` | Whether SPF passed with DMARC alignment. |
| `mail.auth.dmarc.aligned_dkim_pass` | `true`, `false` | Whether DKIM passed with DMARC alignment. |
| `mail.auth.arc.status` | `"pass"`, `"fail"`, `"none"` | Authenticated Received Chain validation for forwarded mail. |

MTA listeners prepend an `Authentication-Results` header, with `smtp_mta.domain` as the authserv-id, to every emitted copy of the message: the notification payloads, the downloadable raw email, archived S3 objects, and forwarded or relayed mail. The reported SPF, DKIM, DMARC, and ARC verdicts are the same ones your script reads.

## Rspamd spam & malware scanning

When inbound scanning is allowed for your workspace, you can enable [Rspamd](https://rspamd.com/) scanning on any MTA listener. `GET /v1/tenants/{slug}/quotas` reports whether it is allowed as `effective.mta_rspamd_scanning_enabled`, which is off unless set. It is a per-workspace setting, not part of a guardrail profile: the operator of your installation sets it in the workspace's guardrail overrides (`PUT /v1/platform/tenants/{slug}/guardrail-overrides` with `mta_rspamd_scanning_enabled`), and an overrides replacement that leaves it out keeps the current setting.

When enabled, Corbie scans the raw message before your routing script runs and populates `mail.verdicts` for the [script](../routing-and-actions/routing-scripts.md) and `verdicts` in your [notification payloads](../webhooks-and-events/raw-email-access.md):

| Field | Type | Meaning |
| --- | --- | --- |
| `verdicts.is_spam` | `bool` | `true` when Rspamd's action is stronger than `no action` or `greylist` (`add header`, `rewrite subject`, `soft reject`, or `reject`); it is not a direct `score >= required_score` comparison. Rspamd also uses `soft reject` for rate limits, so `is_spam` can be `true` for mail that is not spam; check `verdicts.action` to tell them apart. |
| `verdicts.has_malware` | `bool` | `true` when malware signatures were detected. |
| `verdicts.malware_names` | `string[]` | Names of detected malware signatures (empty when clean). |
| `verdicts.score` | `float` | Numeric spam score assigned by Rspamd. |
| `verdicts.required_score` | `float` | Threshold score configured for spam classification. |
| `verdicts.action` | `string` | Recommended Rspamd action (e.g. `"no action"`, `"add header"`, `"reject"`). |
| `verdicts.is_skipped` | `bool` | `true` when scanning was disabled or skipped for the message. |

### Enabling Rspamd scanning on an MTA listener

```ts title="TypeScript (@corbie-js/admin)"
import { AdminClient } from "@corbie-js/admin";

const admin = new AdminClient({
  baseUrl: "@@CONTROL_PLANE_BASE_URL@@",
  token: process.env.CORBIE_API_TOKEN!,
});
const listener = await admin
  .workspace("acme-prod")
  .listeners()
  .get(mtaListenerId);

await listener.updateRspamdScanning(true);
```

```go title="Go (corbie-go/admin)"
ws := client.Workspace("acme-prod")
listener, err := ws.Listeners.SetRspamdScanning(ctx, mtaListenerID, true)
if err != nil {
    return err
}
log.Printf("rspamd scanning enabled=%t", listener.RspamdScanningEnabled)
```

```java title="Java (sh.corbie:admin)"
AdminClient admin = new AdminClient("@@CONTROL_PLANE_BASE_URL@@", token);
Listener listener = admin.workspace("acme-prod").listeners().get(mtaListenerId);

listener.updateRspamdScanning(true);
```

```sh title="curl"
curl -sS -X PUT "@@CONTROL_PLANE_BASE_URL@@/v1/tenants/acme-prod/listeners/$MTA_LISTENER_ID/rspamd-scanning" \
  -H "Authorization: Bearer $CORBIE_API_TOKEN" \
  -H "Content-Type: application/json" \
  -d '{
    "enabled": true
  }'
```
