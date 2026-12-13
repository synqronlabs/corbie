---
title: Signing In
description: Sign in with an identity provider or a passkey, link more than one sign-in method, and manage sessions and your account.
sidebar:
  order: 2
---

Corbie never stores a password for you. You sign in through an **identity provider** that your installation offers, or with a **passkey**:

- **Identity providers:** the operator of your installation chooses which ones are offered. Corbie supports GitHub and any OpenID Connect provider, such as Google, Microsoft, Okta, Keycloak, Authentik, or Dex. Multi-factor authentication is your provider's: Corbie relies on the provider to check you.
- **Passkeys:** a passkey on your device or password manager. Corbie stores only the passkey's public key.

The sign-in page lists the methods your installation offers.

## Who can create an account

Signing in for the first time creates your account, if your installation admits you. The operator chooses who it admits:

- **Anyone** who signs in with an offered provider.
- **Invited people only**, the default: you need a pending invite to a workspace, sent to an email address your provider reports as verified. Sign in with that provider, then accept the invite.
- **People at the operator's email domains**, with a verified address at one of them, as well as invited people.

The first person to sign in to a new installation always gets an account. If the sign-in page says your installation does not admit new accounts, ask a workspace owner to invite you.

## Your sign-in methods

Your account is identified by the sign-in method you used, not by your email address. Two providers that report the same email address are still two different sign-in methods, and Corbie never joins them on its own.

To use more than one method, **link** it while you are signed in: open **Settings → Security** in the dashboard, choose a provider or add a passkey, and complete it. From then on, any of your linked methods signs you in to the same account.

> [!WARNING]
> **Signing in with a method you have not linked creates a new account**
>
> If you sign in with a provider you never linked, Corbie cannot know it is you, so it creates a second, empty account. To fix it, sign in with the new method and delete that empty account from **Settings → Security**, which frees the method. Then sign in with your original method and link the new one to it.

You cannot remove your last identity provider. A passkey is a sign-in method but not an identity
provider, so your account always keeps at least one linked provider.
Removing a method signs you out of every session you started with it.

## Sessions

A dashboard session ends after a period of inactivity or after its maximum lifetime, whichever comes first; by default these are 7 days idle and 30 days in total, and the operator of your installation can change them. Signing out ends the session at once (`DELETE /v1/me/session`).

Scripts and services should not use your session. Give them a [workspace API token](api-tokens-and-scopes.md) instead.

## Deleting your account

You can delete your account from **Settings → Security**, or with `DELETE /v1/me`. Corbie refuses while you are still a member of any workspace, so leave or hand over your workspaces first, and while a connected application you approved is still installed in one of them.

Deleting your account does not delete the API tokens you created: they belong to their workspaces. The audit log keeps its record of what you did.

## Company single sign-on

Requiring members of a workspace to sign in through your company's own identity provider is not available yet. Until it is, an installation's operator can offer your provider as one of the installation's sign-in methods.
