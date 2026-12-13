// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

// Package passkey serves WebAuthn passkeys as a third sign-in method (docs/design/identity.md,
// "Sign-in methods"). Registration attaches a credential to the signed-in user; sign-in is a
// discoverable credential ceremony that mints the same one-time code provider sign-in does, so the
// dashboard's exchange and its PKCE binding are unchanged. The ceremonies are the library's; this
// package stores the challenge in Valkey and the credential record in Postgres.
package passkey
