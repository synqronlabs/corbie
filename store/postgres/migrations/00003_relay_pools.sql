-- Copyright 2026 Synqronlabs Private Limited
-- SPDX-License-Identifier: AGPL-3.0-only

-- Smarthost relays are delivered by the edge agents from pools (core/docs/design/delivery.md,
-- "Smarthost relays"): a relay bound to no dedicated pool goes to a pool of the relay stream type.
-- Listeners keep their three stream types; only pools gain the fourth.

-- +goose Up
ALTER TABLE ip_pools DROP CONSTRAINT ip_pools_stream_type_check;
ALTER TABLE ip_pools ADD CONSTRAINT ip_pools_stream_type_check CHECK (((stream_type)::text = ANY ((ARRAY['transactional'::character varying, 'marketing'::character varying, 'system'::character varying, 'relay'::character varying])::text[])));

-- +goose Down
ALTER TABLE ip_pools DROP CONSTRAINT ip_pools_stream_type_check;
ALTER TABLE ip_pools ADD CONSTRAINT ip_pools_stream_type_check CHECK (((stream_type)::text = ANY ((ARRAY['transactional'::character varying, 'marketing'::character varying, 'system'::character varying])::text[])));
