---
title: Webhook Endpoints & Signatures
description: Register HTTPS webhook endpoints that routing scripts call with corbie.http or that receive a listener's notifications, verify HMAC-SHA256 request signatures, and rotate signing secrets.
sidebar:
  order: 3
---

A **Webhook Endpoint** (`webhook_ref`) is an HTTPS URL plus a signing secret, registered in your workspace. It is used in two ways:

- A [routing script](../routing-and-actions/routing-scripts.md) names it under `deps.endpoint` and calls it with `corbie.http` to ask your service for a decision while a message is being received, for example a risk score, a mailbox lookup, or a custom notification.
- A [webhook subscription](client-notification-stream.md#receiving-events-on-a-webhook) on a listener has the listener's accepted messages (with a signed link to the raw `.eml`), delivery attempts, and script faults POSTed to it, retried until it answers `2xx`.

An endpoint a published script or a subscription uses cannot be deactivated or deleted.

## Destination safety requirements

Every endpoint URL must:

- Use **`https://`** with a publicly routable hostname. TLS certificates are always verified.
- Never resolve to loopback (`127.0.0.0/8`, `::1`), private RFC 1918/4193 ranges, link-local, or cloud metadata ranges (checked at configuration time and again at connection time, after resolving).
- Answer directly: HTTP `3xx` redirects are never followed.

A script chooses the method, query parameters, body (up to 32 KiB), and a small set of request headers (`accept`, `accept-language`, `content-type`, `idempotency-key`, and `x-*` names other than `x-corbie-*`). It cannot change the endpoint's scheme, host, or path: query parameters from the script are added to the endpoint URL's query string, which Corbie re-encodes with the parameters sorted by name, and that target is what is requested and signed. The script never sees the signing secret.

## What a call looks like

Each `corbie.http` call is one request, made while the SMTP client waits. Unless the endpoint has a [stored credential](#calling-a-third-party-api), the request is signed and carries these headers:

| Header | Example | Meaning |
| --- | --- | --- |
| `X-Corbie-Webhook-ID` | `01958f40-9a10-7c22-8f00-112233445566` | A unique ID for this request. |
| `X-Corbie-Timestamp` | `1760544002` | Unix timestamp (seconds) when the request was signed. |
| `X-Corbie-Signature-Kid` | `whk_01958f3a` | Identifier of the signing secret version used. |
| `X-Corbie-Signature` | `sha256=8f4c...` | Hex-encoded HMAC-SHA256 digest of the canonical request string. |
| `X-Corbie-Listener` | `01958f30-...` | The listener whose script made the call. Not signed. |
| `X-Corbie-Revision` | `01958f31-...` | The script revision that made the call. Not signed. |

The default method is `POST`. Answer within the script's `timeout_ms` (100 ms by default, at most 800 ms; a literal above 800 is refused when saving, publishing, or simulating). Corbie reads at most 64 KiB of the response, exposes only `content-type`, `retry-after`, and `x-*` response headers, and parses the body as JSON when it can. A per-endpoint circuit breaker stops calling an endpoint that keeps failing, so the script's `error` branch runs at once instead of waiting for a timeout on every message.

## Signature verification

Corbie computes the HMAC-SHA256 digest using your endpoint's 256-bit signing secret over six newline-separated (`\n`) components:

```text
<X-Corbie-Timestamp>\n
<X-Corbie-Webhook-ID>\n
<HTTP-Method-Uppercase>\n
<Lowercase-Host[:Port]>\n
<Escaped-Path[?Raw-Query]>\n
<Lowercase-SHA256-Hex-Of-Raw-Request-Body>
```

The examples below answer the `risk-check` call from [Writing Routing Scripts](../routing-and-actions/routing-scripts.md#calling-your-service-with-corbiehttp). The first-party mail SDKs implement this check, including the timestamp window (±5 minutes by default), a body-size limit, constant-time comparison, and per-key secrets for rotation. Pass them the **raw** request body and the **public** URL the request was sent to:

```ts title="TypeScript (@corbie-js/mail/webhook)"
import { Hono } from "hono";
import { Verifier, WebhookError } from "@corbie-js/mail/webhook";

const verifier = new Verifier({ secret: process.env.CORBIE_ENDPOINT_SECRET! });
const app = new Hono();

app.post("/corbie/risk-check", async (c) => {
  try {
    await verifier.verify(c.req.raw); // any Fetch API Request
  } catch (error) {
    return c.body(null, error instanceof WebhookError ? error.status : 500);
  }
  // The body is whatever your script sent: here, { from } from the risk-check example.
  const { from } = await c.req.json();
  return c.json({ verdict: (await isBlocked(from)) ? "block" : "allow" });
});
```

```python title="Python (corbie.webhook)"
import os

from flask import Flask, request
from corbie.errors import InvalidSignatureError, WebhookError
from corbie.webhook import Verifier, WebhookRequest

verifier = Verifier(secret=os.environ["CORBIE_ENDPOINT_SECRET"])
app = Flask(__name__)

@app.post("/corbie/risk-check")
def risk_check():
    try:
        verifier.verify(WebhookRequest.create(
            method=request.method,
            url=request.url,
            headers=dict(request.headers),
            body=request.get_data(),
        ))
    except InvalidSignatureError:
        return "", 401
    except WebhookError:
        return "", 400
    sender = request.get_json()["from"]
    return {"verdict": "block" if is_blocked(sender) else "allow"}
```

```go title="Go (corbie-go/mail/webhook)"
verifier, err := webhook.NewVerifier(webhook.WithSecret(os.Getenv("CORBIE_ENDPOINT_SECRET")))
if err != nil {
    log.Fatal(err)
}

http.HandleFunc("POST /corbie/risk-check", func(w http.ResponseWriter, r *http.Request) {
    if err := verifier.Verify(r); err != nil {
        status := http.StatusBadRequest
        switch {
        case errors.Is(err, webhook.ErrInvalidSignature):
            status = http.StatusUnauthorized
        case errors.Is(err, webhook.ErrBodyTooLarge):
            status = http.StatusRequestEntityTooLarge
        }
        http.Error(w, "invalid request", status)
        return
    }
    // Verify leaves the body readable; your script decides its schema.
    var check struct {
        From string `json:"from"`
    }
    if err := json.NewDecoder(r.Body).Decode(&check); err != nil {
        http.Error(w, "bad payload", http.StatusBadRequest)
        return
    }
    verdict := "allow"
    if isBlocked(check.From) {
        verdict = "block"
    }
    json.NewEncoder(w).Encode(map[string]string{"verdict": verdict})
})
```

```java title="Java (sh.corbie:mail)"
WebhookVerifier verifier = WebhookVerifier.builder()
        .secret(System.getenv("CORBIE_ENDPOINT_SECRET"))
        .build();

// In your handler: the method, public URL, headers, and exact raw body.
try {
    verifier.verify(method, requestUri, headers, rawBody);
} catch (InvalidSignatureException e) {
    return; // answer 401 Unauthorized
}
// The body is yours to decode after verification.
```

Without an SDK, check that `X-Corbie-Timestamp` is within an acceptable window (such as ±300 seconds), recompute the digest over the exact bytes you received, and compare it to `X-Corbie-Signature` in constant time. The signing secret is used as literal key bytes; do not base64-decode it.

Behind a proxy, rebuild the public host and path the request was sent to before verifying. `X-Corbie-Listener` and `X-Corbie-Revision` are useful for logging and routing your own handler, but they are outside the signature, so never authorize on them alone.

## Notification webhook deliveries

A [webhook subscription](client-notification-stream.md#receiving-events-on-a-webhook) POSTs a client notification event as the request body and names its type in `X-Corbie-Event` (`accepted`, `attempt`, or `fault`). The request uses the same signing scheme as a `corbie.http` call (or the stored credential described below instead of a signature), and `X-Corbie-Webhook-ID` is the event ID, identical on every retry. The first-party mail SDKs verify the signature and decode the event in one step:

```ts title="TypeScript (@corbie-js/mail/webhook)"
import { Verifier } from "@corbie-js/mail/webhook";

const verifier = new Verifier({ secret: process.env.CORBIE_ENDPOINT_SECRET! });

// Inside a Fetch API handler, with the raw Request:
const event = await verifier.verifyEvent(request); // or verifyNotification
if (event.kind === "accepted") {
  console.log("accepted", event.accepted.taskId);
} else if (event.kind === "attempt") {
  console.log("attempt", event.attempt.channel, event.attempt.status);
} else {
  console.log("script fault", request.headers.get("X-Corbie-Webhook-ID"));
}
```

```python title="Python (corbie.webhook)"
import os

from corbie.webhook import Verifier, WebhookRequest

verifier = Verifier(secret=os.environ["CORBIE_ENDPOINT_SECRET"])

# Build WebhookRequest from your framework's method, public URL, headers, and raw body.
event = verifier.verify_event(request)  # or verify_notification
if event.accepted is not None:
    handle_accepted(event.accepted)
elif event.attempt is not None:
    handle_attempt(event.attempt)
else:
    handle_fault(event.fault)
```

```go title="Go (corbie-go/mail/webhook)"
verifier, err := webhook.NewVerifier(webhook.WithSecret(os.Getenv("CORBIE_ENDPOINT_SECRET")))
if err != nil {
    log.Fatal(err)
}

http.HandleFunc("POST /corbie/events", func(w http.ResponseWriter, r *http.Request) {
    event, err := verifier.VerifyEvent(r)
    if err != nil {
        status := http.StatusBadRequest
        switch {
        case errors.Is(err, webhook.ErrInvalidSignature):
            status = http.StatusUnauthorized
        case errors.Is(err, webhook.ErrBodyTooLarge):
            status = http.StatusRequestEntityTooLarge
        }
        http.Error(w, "invalid request", status)
        return
    }
    switch {
    case event.Accepted != nil:
        log.Printf("accepted %s", event.Accepted.TaskID)
    case event.Attempt != nil:
        log.Printf("attempt %s: %s", event.Attempt.TaskID, event.Attempt.Status)
    case event.Fault != nil:
        log.Printf("script fault %s", r.Header.Get(webhook.HeaderWebhookID))
    }
    w.WriteHeader(http.StatusNoContent)
})
```

```java title="Java (sh.corbie:mail)"
WebhookVerifier verifier = WebhookVerifier.builder()
        .secret(System.getenv("CORBIE_ENDPOINT_SECRET"))
        .build();

// In your handler: the method, public URL, headers, and exact raw body.
NotificationEvent event = verifier.verifyEvent(method, requestUri, headers, rawBody);
if (event instanceof AcceptedNotification accepted) {
    handleAccepted(accepted);
} else if (event instanceof AttemptNotification attempt) {
    handleAttempt(attempt);
} else if (event instanceof FaultNotification fault) {
    handleFault(fault);
}
```

`X-Corbie-Event` is not part of the signature. Ignore event types your receiver does not recognise; return any `2xx` status to acknowledge a delivery, and Corbie retries anything else. Map a missing event header or undecodable body to `400`, a signature mismatch to `401`, and an oversized body to `413`. An endpoint with a stored credential receives its credential header instead of the signature headers, but the delivery still carries `X-Corbie-Event`, `X-Corbie-Listener`, and `X-Corbie-Webhook-ID` so you can identify and deduplicate it. Those headers are **not signed** in credential mode; the delivery is authenticated by the stored credential over TLS, so validate that credential yourself instead of calling the SDK verifier. This differs deliberately from `corbie.http`, which omits all `X-Corbie-` headers when a credentialed endpoint calls a third-party API: subscriptions keep them because duplicate retry detection matters more for event deliveries. If you need proof of origin and integrity, use signing instead of a stored credential. To decode a delivery you verified separately, use `decodeEvent` from `@corbie-js/mail/webhook` or `@corbie-js/mail/notify`, `decode_event` from `corbie.webhook` or `corbie.notify`, `notify.DecodeEvent` or `webhook.DecodeEvent` in Go, or `WebhookVerifier.decodeEvent` in Java.

## Calling a third-party API

Some services you may want a script to ask, such as a hosted classification model, are not yours to change: they authenticate with an API key and cannot verify Corbie's signature. Store the key on the endpoint instead:

```bash
curl -X PUT "@@CONTROL_PLANE_BASE_URL@@/v1/tenants/${slug}/webhook-endpoints/${endpoint_id}/credential" \
  -H "Authorization: Bearer $CORBIE_API_TOKEN" \
  -H "Content-Type: application/json" \
  -d '{"header": "Authorization", "value": "Bearer '"$VENDOR_API_KEY"'"}'
```

From then on, every `corbie.http` call to that endpoint carries the stored header and is **not signed**, and no `X-Corbie-` headers are sent to the third party. (Notification webhook deliveries are different: they keep their `X-Corbie-` context headers for identification and deduplication, but those headers are not signed either; see [Notification webhook deliveries](#notification-webhook-deliveries).) The header is `Authorization` (the default) or an `X-` header such as `X-API-Key`. The value is write-only: scripts cannot read or override it, it never appears in simulation traces or logs, and the API never returns it. On the dashboard, use **Set API credential** in the endpoint's menu. Setting it again replaces it, `DELETE …/credential` removes it so calls are signed again, and either change reaches running listeners within 30 seconds. Both need the `webhook_endpoints.write` and `credentials.write` scopes.

Only point a credentialed endpoint at a service you trust with the content your script sends it.

## Secret rotation

Rotate an endpoint's signing secret with `POST /v1/tenants/{slug}/webhook-endpoints/{endpoint_id}/rotate-secret`. The new secret is shown once. During cutover, configure the verifier with both secrets keyed by their `X-Corbie-Signature-Kid` (`keys` in TypeScript and Python, `WithKey` in Go, `.key(kid, secret)` in Java), then drop the old one once traffic has moved.

While a published routing script declares an endpoint, it cannot be deactivated or deleted. Remove it from the script's `deps` and publish first.
