---
title: Users, Workspaces & Members
description: How people, workspaces, and roles fit together in Corbie, and how members join, change roles, and leave.
sidebar:
  label: Identity
  order: 1
---

Corbie has two kinds of things in its identity model: **users**, which are people, and **workspaces**, which hold everything you configure. A user takes part in a workspace through a **membership** with a role.

```d2 title="Users belong to workspaces through memberships"
direction: right

alex: User (Alex)
sam: User (Sam)

prod: Workspace acme-prod {
  domains: Domains, listeners, scripts, tokens
}
staging: Workspace acme-staging {
  domains: Domains, listeners, scripts, tokens
}

alex -> prod: owner
alex -> staging: admin
sam -> prod: operator
```

## Users

A user is one person, however many workspaces they belong to. Corbie stores no password: you sign in with an identity provider your installation offers, such as Google, GitHub, or your company's OpenID Connect provider, or with a passkey. One user can link several sign-in methods. See [Signing In](signing-in.md).

Your email address is something a provider tells Corbie about you, used for notifications and for matching invitations. It is not what identifies your account.

## Workspaces

A **workspace** holds everything you build: domains, listeners, routing scripts, suppressions, integrations, API tokens, and the mail that passes through them. Workspaces are isolated from each other. A leaked credential or a runaway script in `acme-staging` cannot read or change anything in `acme-prod`, and each workspace has its own sender reputation, suppressions, and [quotas](../deliverability/quotas-and-guardrails.md).

Each workspace has a **slug**, such as `acme-prod`, that names it in API paths: `/v1/tenants/acme-prod/...`. The API's path says `tenants` for historical reasons; a tenant and a workspace are the same thing.

Any signed-in user can create a workspace on the dashboard or with `POST /v1/workspaces`, and becomes its first owner. Use separate workspaces to keep environments (production, staging) or business units apart.

> [!TIP]
> **One workspace per environment**
>
> Keeping production and staging in separate workspaces means a test campaign can never damage production's sender reputation or exhaust its rate limits.

## Members and roles

Every member of a workspace has exactly one role:

| Role | Can do |
| --- | --- |
| **owner** | Everything an admin can, plus changing or removing other owners and closing the workspace. |
| **admin** | Configure everything, manage API tokens and connected applications, read the audit log and analytics, invite members, and remove members who are not owners. |
| **operator** | Configure mail: domains, listeners, routing scripts, listener credentials, integrations, and templates. Operators cannot store an integration's secrets (such as a relay password), read the audit log or analytics, or manage members, API tokens, or connected applications. |

A workspace always has at least one owner: Corbie refuses to remove or demote the last one. Give at least two people the owner role, and have every owner link a second sign-in method, so losing one account never locks the workspace.

The exact scopes each role grants are listed in [API Tokens & Scopes](api-tokens-and-scopes.md#what-each-role-can-do).

## Inviting members

Membership is by invitation only. An owner or admin invites someone by email address with a role, on the dashboard or with `POST /v1/tenants/{slug}/invites`. Corbie emails a single-use link that expires.

The invited person opens the link, signs in (or creates a user by signing in for the first time), and accepts. The invitation is accepted straight away when one of the sign-in methods on their account reports the invited address as verified. Otherwise the acceptance waits until a member with permission to invite confirms it, so an invitation cannot be taken over by someone who merely got hold of the link.

Removing a member removes their membership in that workspace. Their user, and their memberships in other workspaces, are unaffected. API tokens they created belong to the workspace and keep working until they are revoked or expire.

## Closing a workspace

An owner can close a workspace. A closed workspace is read-only: members can still read its configuration, so they can export what they need, but every change is refused with `409 tenant_closed`, and the workspace is deleted later.

## Holds

The operator of your installation can place a **hold** on a workspace. An `access` hold refuses changes and inbound mail; an `outbound` hold refuses sending, with a temporary `451 4.7.1` so your clients retry later instead of bouncing. `GET /v1/tenants/{slug}` reports whether the workspace is held (`held.access`, `held.outbound`). Reads keep working while a workspace is held.

## In this section

- [Signing In](signing-in.md): Sign-in providers, passkeys, linking methods, sessions, and deleting your account.
- [API Tokens & Scopes](api-tokens-and-scopes.md): Workspace API tokens, listener credentials, and the scopes each role grants.
- [Connected Applications](connected-applications.md): Let a third-party application act on one workspace with the permissions you approve.
