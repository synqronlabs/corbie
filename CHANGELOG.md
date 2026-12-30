# Changelog

## [0.7.4](https://github.com/synqronlabs/corbie/compare/v0.7.3...v0.7.4) (2026-12-30)


### Bug Fixes

* **natsauth:** let control plane answer edge relay requests ([#106](https://github.com/synqronlabs/corbie/issues/106)) ([87ef817](https://github.com/synqronlabs/corbie/commit/87ef817ae21fe1b948173f5335ab833da6f5e16b))

## [0.7.3](https://github.com/synqronlabs/corbie/compare/v0.7.2...v0.7.3) (2026-12-30)


### Bug Fixes

* **spool:** read object metadata through the stream leader ([#102](https://github.com/synqronlabs/corbie/issues/102)) ([2096e32](https://github.com/synqronlabs/corbie/commit/2096e32fcfa84af0110796d19247be31c32fcfec))

## [0.7.2](https://github.com/synqronlabs/corbie/compare/v0.7.1...v0.7.2) (2026-12-29)


### Features

* **tenant:** read any workspace for platform administrators ([#98](https://github.com/synqronlabs/corbie/issues/98)) ([08369e1](https://github.com/synqronlabs/corbie/commit/08369e1d8739ee20d4d866f67915e532ea856af6))

## [0.7.1](https://github.com/synqronlabs/corbie/compare/v0.7.0...v0.7.1) (2026-12-20)


### Bug Fixes

* **connected-apps:** answer 409 when revoking a revoked installation ([#92](https://github.com/synqronlabs/corbie/issues/92)) ([04962c7](https://github.com/synqronlabs/corbie/commit/04962c7a4ef5fab67b633e09b341f82918b50519))
* **connected-apps:** report each installation's status and revoked_at ([#90](https://github.com/synqronlabs/corbie/issues/90)) ([60a26f0](https://github.com/synqronlabs/corbie/commit/60a26f01d09305f45f53603812853018925d5927))

## [0.7.0](https://github.com/synqronlabs/corbie/compare/v0.6.0...v0.7.0) (2026-12-19)


### ⚠ BREAKING CHANGES

* **events:** on Submission listeners, accepted events' envelope.mail_from is now the client's MAIL FROM rather than the rewritten bounce address. A consumer that read the bounce address from envelope.mail_from must read envelope.return_path instead.

### Bug Fixes

* **deploy:** grant each service the OpenBao paths it uses ([#87](https://github.com/synqronlabs/corbie/issues/87)) ([b346efc](https://github.com/synqronlabs/corbie/commit/b346efc8bf246ca00186d4436d9ee835caad308e))
* **events:** report the client's MAIL FROM on submission accepted events ([#88](https://github.com/synqronlabs/corbie/issues/88)) ([e31d8ab](https://github.com/synqronlabs/corbie/commit/e31d8ab8d17f1030b2d5edb58d4ec8ff822e9367))

## [0.6.0](https://github.com/synqronlabs/corbie/compare/v0.5.1...v0.6.0) (2026-12-18)


### ⚠ BREAKING CHANGES

* **telemetry:** metric names and units changed; dashboards and alerts built on the old names need updating (see docs/reference/observability.md).
* **edge:** metric names and units changed; dashboards and alerts built on the old names need updating (see docs/reference/observability.md).
* **telemetry:** metric names and units changed; dashboards and alerts built on the old names need updating (see docs/reference/observability.md).

### Features

* **edge:** export telemetry over TLS with auth headers; link public callers' traces ([#84](https://github.com/synqronlabs/corbie/issues/84)) ([e5796b0](https://github.com/synqronlabs/corbie/commit/e5796b0a0df92575d32461d922549f3a6308298d))
* **ledger:** record each event's trace and keep outbox work in its trace ([#83](https://github.com/synqronlabs/corbie/issues/83)) ([ef1ae85](https://github.com/synqronlabs/corbie/commit/ef1ae85b71ce2c0c967f012bb1a7841aa99a34ad))
* **telemetry:** make metrics alertable and add release, runtime, and pool signals ([#82](https://github.com/synqronlabs/corbie/issues/82)) ([018a871](https://github.com/synqronlabs/corbie/commit/018a871fcbfcf7111bfe645b84ce20de08fad50c))
* **telemetry:** measure outcomes, NATS auth, webhooks, and the outbox; trace Rspamd and MTA-STS calls ([#85](https://github.com/synqronlabs/corbie/issues/85)) ([732a194](https://github.com/synqronlabs/corbie/commit/732a194fc1d00e173c449d2c822574a898a4aaec))


### Bug Fixes

* **delivery:** apply cached MTA-STS policies and log failed lookups ([#76](https://github.com/synqronlabs/corbie/issues/76)) ([66b2a1e](https://github.com/synqronlabs/corbie/commit/66b2a1e7d438c7a0aa4549ca708359026f1b8fcf))
* **edge:** surface reserve and FCrDNS resolver errors ([#77](https://github.com/synqronlabs/corbie/issues/77)) ([6cc70d5](https://github.com/synqronlabs/corbie/commit/6cc70d50ecef5d24defae8c39d13a1bf2c035125))
* log swallowed control-plane and service failures with their cause ([#80](https://github.com/synqronlabs/corbie/issues/80)) ([6035ec0](https://github.com/synqronlabs/corbie/commit/6035ec09b386afa646e54c553861a245f96620f0))
* **mta:** keep backend failures apart from negative answers on accept ([#78](https://github.com/synqronlabs/corbie/issues/78)) ([c0d5eb9](https://github.com/synqronlabs/corbie/commit/c0d5eb908156543049c4b6de0abbf26fb25b3402)), closes [#69](https://github.com/synqronlabs/corbie/issues/69)
* **routing:** log redacted causes of outbound HTTP failures ([#79](https://github.com/synqronlabs/corbie/issues/79)) ([fdc2635](https://github.com/synqronlabs/corbie/commit/fdc26351e0c77e1ae13718cc5e00fa7d7a9c5b4e))
* **telemetry:** keep the mail trace across delivery and mark span failures ([#81](https://github.com/synqronlabs/corbie/issues/81)) ([c994a96](https://github.com/synqronlabs/corbie/commit/c994a96cdc6de3503282548497b2827bcb67c004))

## [0.5.1](https://github.com/synqronlabs/corbie/compare/v0.5.0...v0.5.1) (2026-12-17)


### Bug Fixes

* **release:** sync skill version to 0.5.0 and always update PRs ([#66](https://github.com/synqronlabs/corbie/issues/66)) ([8e1dcbb](https://github.com/synqronlabs/corbie/commit/8e1dcbbc6a9d07efeda04b71f9d6f0b7f36c7755))

## [0.5.0](https://github.com/synqronlabs/corbie/compare/v0.4.1...v0.5.0) (2026-12-17)


### ⚠ BREAKING CHANGES

* **mta:** MTA scripts now see every same-listener recipient in mail.envelope.rcpt_to and a matching mail.message.recipient_count instead of only the current recipient and 1.

### Features

* **mta:** expose all same-listener recipients in routing facts ([#60](https://github.com/synqronlabs/corbie/issues/60)) ([f82a31e](https://github.com/synqronlabs/corbie/commit/f82a31efca75f1bdd051175d35e9ac589f9c85cd))


### Bug Fixes

* **deploy:** give the ClickHouse pod the full wait budget in dev-up ([#58](https://github.com/synqronlabs/corbie/issues/58)) ([a781bc2](https://github.com/synqronlabs/corbie/commit/a781bc27a96fa9ff6db7dd24cec168f2f2b74cf0))
* **mta:** stop emitting accepted events for suppressed recipients ([#59](https://github.com/synqronlabs/corbie/issues/59)) ([e40e7d0](https://github.com/synqronlabs/corbie/commit/e40e7d01be4bf913095253e97096dba020adc1f5))
* **routing:** add body truncation flag and body-access checks ([#61](https://github.com/synqronlabs/corbie/issues/61)) ([0f2e91b](https://github.com/synqronlabs/corbie/commit/0f2e91bfd2778486112e42e8a0976b6c714515ea))
* **routing:** harden and document corbie.http timeouts and errors ([#62](https://github.com/synqronlabs/corbie/issues/62)) ([156f60b](https://github.com/synqronlabs/corbie/commit/156f60bc100425898cb925aa0d2ba962b28eba5a))

## [0.4.1](https://github.com/synqronlabs/corbie/compare/v0.4.0...v0.4.1) (2026-12-16)


### Features

* **submission:** take the client address from a PROXY header behind a passthrough proxy ([#48](https://github.com/synqronlabs/corbie/issues/48)) ([c01e05b](https://github.com/synqronlabs/corbie/commit/c01e05be2f595a84f9da6beb911c4b070784dc5c))

## [0.4.0](https://github.com/synqronlabs/corbie/compare/v0.3.1...v0.4.0) (2026-12-15)


### ⚠ BREAKING CHANGES

* **api:** replaceDomain requires sending_enabled in the request body. Clients must send the domain's current value to keep today's behavior.

### Features

* **api:** make sending_enabled writable on replaceDomain ([#38](https://github.com/synqronlabs/corbie/issues/38)) ([a96e979](https://github.com/synqronlabs/corbie/commit/a96e9798cbaec522c3cf4a3068a908271eda1dfc))
* **api:** return relay and storage integration configuration on read ([#37](https://github.com/synqronlabs/corbie/issues/37)) ([3d1f9a5](https://github.com/synqronlabs/corbie/commit/3d1f9a5c5202c4f9f22d160d7630ea78ad56f27d))
* **submission:** accept raw messages over HTTPS ([#40](https://github.com/synqronlabs/corbie/issues/40)) ([6302e6a](https://github.com/synqronlabs/corbie/commit/6302e6a88e7abd1247afa346e3dbc4171f9b911d))
* **webhooks:** deliver listener notifications to webhook subscriptions ([#43](https://github.com/synqronlabs/corbie/issues/43)) ([8ed636b](https://github.com/synqronlabs/corbie/commit/8ed636b731d79e6edb8069678ccd89ff651a5662))


### Bug Fixes

* **controlplane:** create listener notification consumers on the client tier ([#44](https://github.com/synqronlabs/corbie/issues/44)) ([8d4493c](https://github.com/synqronlabs/corbie/commit/8d4493c9ebc802e8293a7d7e91fe749ca372bd6f))

## [0.3.1](https://github.com/synqronlabs/corbie/compare/v0.3.0...v0.3.1) (2026-12-14)


### Bug Fixes

* **auth:** key credential cache digests with a per-process HMAC ([#35](https://github.com/synqronlabs/corbie/issues/35)) ([ba071c6](https://github.com/synqronlabs/corbie/commit/ba071c6968844e5424fc9ac5569db0aca989f5f5))
* **deps:** apply Renovate's open Go updates ([#28](https://github.com/synqronlabs/corbie/issues/28)) ([1fce4f5](https://github.com/synqronlabs/corbie/commit/1fce4f5b25f763de31f1114ab281da49ba73ee3c))

## [0.3.0](https://github.com/synqronlabs/corbie/compare/v0.2.0...v0.3.0) (2026-12-14)


### Bug Fixes

* **deps:** move off the retracted lz4 v4.1.27 ([#21](https://github.com/synqronlabs/corbie/issues/21)) ([cf92c41](https://github.com/synqronlabs/corbie/commit/cf92c41aa149cfb76fd2b03e4c77e8646916d1ee))
