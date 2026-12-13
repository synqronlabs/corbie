-- Copyright 2026 Synqronlabs Private Limited
-- SPDX-License-Identifier: AGPL-3.0-only

-- Passkeys are a third sign-in method (docs/design/identity.md, "Sign-in methods"). A passkey's
-- identity is its credential: user_identities.issuer is the RP ID and subject is the base64url
-- credential ID, so the existing unique (issuer, subject) lookup finds it. The credential record is
-- the library's JSON form, written back on every successful sign-in.

-- +goose Up
ALTER TABLE user_identities DROP CONSTRAINT user_identities_provider_kind_check;
ALTER TABLE user_identities
    ADD CONSTRAINT user_identities_provider_kind_check
    CHECK (provider_kind::text = ANY (ARRAY['oidc', 'github', 'webauthn']::text[]));

CREATE TABLE webauthn_credentials (
    identity_id uuid NOT NULL,
    rp_id text NOT NULL,
    credential jsonb NOT NULL,
    aaguid uuid,
    sign_count bigint DEFAULT 0 NOT NULL,
    created_at timestamp with time zone DEFAULT CURRENT_TIMESTAMP NOT NULL,
    last_used_at timestamp with time zone DEFAULT CURRENT_TIMESTAMP NOT NULL,
    CONSTRAINT webauthn_credentials_sign_count_check CHECK (sign_count >= 0),
    CONSTRAINT webauthn_credentials_rp_id_check CHECK (btrim(rp_id) <> '')
);
ALTER TABLE ONLY webauthn_credentials
    ADD CONSTRAINT webauthn_credentials_pkey PRIMARY KEY (identity_id);
ALTER TABLE ONLY webauthn_credentials
    ADD CONSTRAINT webauthn_credentials_identity_id_fkey FOREIGN KEY (identity_id) REFERENCES user_identities(id) ON DELETE CASCADE;

-- The passkey ceremonies are public and unauthenticated until the assertion validates; limit them
-- the way the provider sign-in operations are limited.
INSERT INTO control_plane_operation_rate_limits (operation_id, requests_per_minute, burst) VALUES
    ('beginPasskeySignIn', 60, 20),
    ('finishPasskeySignIn', 60, 20)
ON CONFLICT (operation_id) DO NOTHING;

-- +goose Down
DELETE FROM control_plane_operation_rate_limits
WHERE operation_id IN ('beginPasskeySignIn', 'finishPasskeySignIn');

DROP TABLE webauthn_credentials;

ALTER TABLE user_identities DROP CONSTRAINT user_identities_provider_kind_check;
ALTER TABLE user_identities
    ADD CONSTRAINT user_identities_provider_kind_check
    CHECK (provider_kind::text = ANY (ARRAY['oidc', 'github']::text[]));
