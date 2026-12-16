---
title: Create a submission credential
description: Create the listener credential your application authenticates with when it submits mail through Corbie.
sidebar:
  order: 1
---

Every guide authenticates with a **submission credential**: a username and secret
pair that belongs to one submission listener. It is an SMTP credential, not a
control-plane bearer token, and Corbie shows the secret only once when the
credential is created.

## In the dashboard

1. **Add a submission listener**

   Open **Listeners** in the dashboard and choose **Add listener**. Give it a
   display name, set **Listener type** to **Submission**, and choose the traffic
   class: **Transactional** for application mail such as receipts, alerts, and
   password resets, or **Marketing** for bulk mail. Without a routing script
   the listener delivers through your workspace's leased pools for the stream
   type, or a shared pool if it leases none, which is what you want here.

   The guided setup (takeoff) creates the listener and its first credential for you.

2. **Create a listener credential**

   Open the listener, switch to its **Credentials** tab, and choose **Create
   credential**. Copy the **username** and **secret** before you leave the page — the
   secret is displayed once and cannot be recovered. If you lose it, create a
   new credential and delete the old one from the same screen.

3. **Note the submission endpoint**

   Your application connects to the submission endpoint for your environment —
   `@@SMTP_SUBMISSION_HOST@@` on port `@@SMTP_SUBMISSION_PORT@@` in production. The guided setup shows
   the exact host and port next to the first credential.

4. **Authorize the sending domain**

   The credential proves who is submitting; the `From` address still has to be
   authorized. Open the listener's **Sending domains** tab and select the
   domains it may send from. A domain must be onboarded and its DNS records
   verified first — see
   [Domains and sending policies](../concepts/domains/README.md).

## Store the credential

Store the endpoint and credential in the `.env` file the guides read:

```bash title=".env"
# The submission endpoint shown by Corbie.
CORBIE_HOST=@@SMTP_SUBMISSION_HOST@@
CORBIE_PORT=@@SMTP_SUBMISSION_PORT@@

# The submission listener credential. The secret is shown only once.
CORBIE_USERNAME=crb_tx_ab12cd34ef56
CORBIE_SECRET=replace-me

# A sender on a verified, granted sending domain.
CORBIE_MAIL_FROM=noreply@your-domain.example
```

Keep the secret in your secret manager or deployment environment. It should
never reach source control or a client-side bundle.

## Rotate or revoke

Create a replacement credential on the same screen, deploy it, then delete the old credential.
Listeners read credentials through a short-lived cache, so allow a few minutes
after creating or deleting a credential instead of recreating configuration that is
already correct. Repeated authentication failures can also trip a temporary
source-IP lockout, so fix the credential rather than retrying blindly.

> [!NOTE]
> **Listener credentials are not control-plane tokens**
>
> Control-plane bearer tokens for the `/v1/...` API are separate workspace API
> tokens created for automation, including the admin SDKs and the
> Terraform/OpenTofu provider. See
> [API Tokens & Scopes](../concepts/identity/api-tokens-and-scopes.md)
> for how the two differ.
