# Changelog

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
