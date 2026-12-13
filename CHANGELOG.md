# Changelog

## [1.1.0](https://github.com/Jagtech-Services/go-xmr-lib/compare/v1.0.4...v1.1.0) (2026-10-28)


### Module path

* the module is `github.com/Jagtech-Services/go-xmr-lib`; it was `github.com/Snipa22/go-xmr-lib`. Importers change their import paths. No code changed ([f12ecaf](https://github.com/Jagtech-Services/go-xmr-lib/commit/f12ecaf82f7da6c7ab2200b3ebf0636fa5ccb888))

## [1.0.4](https://github.com/Jagtech-Services/go-xmr-lib/compare/v1.0.3...v1.0.4) (2026-10-11)


### Bug Fixes

* **hashValidation:** force-reseed randomx-service on 403/notInitialized ([ca12cac](https://github.com/Jagtech-Services/go-xmr-lib/commit/ca12cac53f2f5b1a9fe22cd5f131f004d978cde3))

## [1.0.3](https://github.com/Jagtech-Services/go-xmr-lib/compare/v1.0.2...v1.0.3) (2026-10-09)


### Bug Fixes

* **support:** return an error instead of looping/panicking on malformed tx_extra ([d8d6d3c](https://github.com/Jagtech-Services/go-xmr-lib/commit/d8d6d3c62b87db53be409f235d8901602995bc38))

## [1.0.2](https://github.com/Jagtech-Services/go-xmr-lib/compare/v1.0.1...v1.0.2) (2026-09-28)


### Bug Fixes

* **support:** correct nonce endianness in block header parsing and serialization ([e65ee59](https://github.com/Jagtech-Services/go-xmr-lib/commit/e65ee599ba637e457aebf093ed6259f437a3efb6))
* **support:** GetBlockID must hash varint-length-prefixed hashing blob per get_object_hash template ([c1130c7](https://github.com/Jagtech-Services/go-xmr-lib/commit/c1130c738de7a1409e4af1e0a45e2871b30bc076))

## [1.0.1](https://github.com/Jagtech-Services/go-xmr-lib/compare/v1.0.0...v1.0.1) (2026-09-27)


### Bug Fixes

* **hashValidation:** give RXVerifier a pooled HTTP transport instead of net/http's 2-idle-conn default ([4dd4b7c](https://github.com/Jagtech-Services/go-xmr-lib/commit/4dd4b7ccf654c1fc6b05520b7d772ff0400a8d62))

## [1.0.0](https://github.com/Jagtech-Services/go-xmr-lib/compare/v0.2.5...v1.0.0) (2026-09-26)


### ⚠ BREAKING CHANGES

* **wallet:** every exported RPC-calling function in wallet/*.go and daemon/*.go now takes a context.Context as its first parameter (wallet.SendXMR, wallet.SaveWalletState, daemon.GetBlockTemplate, daemon.GetLastBlockHeader, daemon.GetBlockHeaderByHash, daemon.GetBlockHeaderByHeight). Downstream callers (e.g. go-crypto-pool) must update call sites; no compatibility shims are provided since bounding these real-money-moving/network calls correctly is the point of the fix.

### Bug Fixes

* **hashValidation:** bound RXVerifier requests, close response bodies, guard currentSeed ([ae931ac](https://github.com/Jagtech-Services/go-xmr-lib/commit/ae931ac4edaab388391ef10cd5ccabed4d68cb0b))
* **wallet:** add context/timeout, error classification, and reconciliation RPC methods ([8e84307](https://github.com/Jagtech-Services/go-xmr-lib/commit/8e843078d91bfa7df2c1261fc49bef8e8bec9935))

## [0.2.5](https://github.com/Jagtech-Services/go-xmr-lib/compare/v0.2.4...v0.2.5) (2026-08-07)


### Bug Fixes

* **hashValidation:** RXVerifier.Hash sent malformed/wrong-endpoint requests ([618bb83](https://github.com/Jagtech-Services/go-xmr-lib/commit/618bb83e9e104cf0876391a130a589cc3c3e167c))

## [0.2.4](https://github.com/Jagtech-Services/go-xmr-lib/compare/v0.2.3...v0.2.4) (2025-06-01)


### Bug Fixes

* **proto:** share to int64 ([9b0e07e](https://github.com/Jagtech-Services/go-xmr-lib/commit/9b0e07e8fb06befd350416dad2b2845bedf9bcc5))

## [0.2.3](https://github.com/Jagtech-Services/go-xmr-lib/compare/v0.2.2...v0.2.3) (2025-05-18)


### Bug Fixes

* **block:** add raw monerod response ([6ac84ff](https://github.com/Jagtech-Services/go-xmr-lib/commit/6ac84ffa3dbe7cf4c8378087a361cdd243dd1253))

## [0.2.2](https://github.com/Jagtech-Services/go-xmr-lib/compare/v0.2.1...v0.2.2) (2025-05-18)


### Bug Fixes

* **transaction:** add merge mining headers ([13b674e](https://github.com/Jagtech-Services/go-xmr-lib/commit/13b674e410cd059f0c3a5e9faad22b31ed7f074b))

## [0.2.1](https://github.com/Jagtech-Services/go-xmr-lib/compare/v0.2.0...v0.2.1) (2024-05-28)


### Bug Fixes

* **docs:** remove completed tasks ([8c11dfe](https://github.com/Jagtech-Services/go-xmr-lib/commit/8c11dfe39ec1cca8c00922fbd613366b96e387a5))
