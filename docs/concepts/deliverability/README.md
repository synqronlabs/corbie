---
title: Introduction to Deliverability
description: How Corbie tracks bounces, complaints, one-click unsubscribes, automatic suppressions, and real-time analytics to protect your sender reputation.
sidebar:
  label: Deliverability & Analytics
  order: 6
---

Sending an email does not end when a destination MX returns `250 OK`. A recipient's mailbox provider may reject the message later with an asynchronous bounce (DSN), a user may click "Report Spam" (generating an ARF complaint), or a subscriber may trigger a one-click unsubscribe ([RFC 8058](https://www.rfc-editor.org/rfc/rfc8058.html)).

Corbie closes this feedback loop automatically so your domains maintain high inbox placement without manual list hygiene.

```d2 title="How feedback returns to Corbie and protects future sends"
direction: down

send: Corbie delivers outbound task (b+<token>@bounces.<domain>)
provider: Recipient Mailbox Provider

later: Asynchronous Feedback {
  dsn: Delivery Failure (DSN Bounce)
  complaint: Spam Complaint (ARF)
  unsubscribe: One-Click Unsubscribe (RFC 8058)
}

feedback: Corbie Feedback Service
result: Correlated Analytics + Automatic Suppression

send -> provider: SMTP delivery
provider -> later: Later event occurs
later.dsn -> feedback
later.complaint -> feedback
later.unsubscribe -> feedback
feedback -> result
```

## Deliverability in Corbie

- [Bounces, Complaints & Unsubscribes](bounces-and-complaints.md): Understand synchronous vs. asynchronous DSN bounces, ARF complaint correlation, and RFC 8058 one-click unsubscribes.
- [Suppressions & Reputation](suppressions.md): Manage automatic and manual address suppressions, and see how workspace reputation protects your domains.
- [Mail Analytics](analytics.md): Query delivery metrics, time series, heatmaps, and cohort lifecycles across 17 metrics and 20 dimensions.
- [Quotas & Rate Limits](quotas-and-guardrails.md): Learn how resource quotas, burst/rate/concurrency guardrails, and MTA rate limits keep traffic predictable.
