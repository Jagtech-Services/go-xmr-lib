# Changelog

## [1.2.0](https://github.com/Jagtech-Services/go-xmr-lib/compare/v1.0.4...v1.2.0) (2026-12-14)


### Features

* **hashValidation:** give POST /seed its own, longer timeout ([674a075](https://github.com/Jagtech-Services/go-xmr-lib/commit/674a075808735c756214b9af90efb79e935e443a))
* **hashValidation:** remember the variant the daemon reports in default mode ([5584516](https://github.com/Jagtech-Services/go-xmr-lib/commit/558451611d3f089184b3a401b9ecce014af27e38))
* **hashValidation:** report the fork's 1.2.0 /info fields in ValidatorInfo ([597b797](https://github.com/Jagtech-Services/go-xmr-lib/commit/597b7972901b6b8169b132f8c6859908efb08f59))
* **hashValidation:** select the RandomX variant per request and track seed slots ([c2eb78f](https://github.com/Jagtech-Services/go-xmr-lib/commit/c2eb78f1f949753701cfe000be7c8029e16e118a))


### Bug Fixes

* **daemon:** keep the daemon's fields when support refuses a template ([df60d3c](https://github.com/Jagtech-Services/go-xmr-lib/commit/df60d3ca10bba1163a8c08fdf70364b7f19f284a))
* **daemon:** send params as an object, return JSON-RPC errors, add Client and SubmitBlock ([75e8c82](https://github.com/Jagtech-Services/go-xmr-lib/commit/75e8c82b8f4bbb5f66ff418cfca29740a1e3ee31))
* do not follow HTTP redirects in the daemon, wallet and RandomX clients ([b6b1f30](https://github.com/Jagtech-Services/go-xmr-lib/commit/b6b1f309d313f474b5b2c5c73833e01e92874487))
* **hashValidation:** count an answer without the variant header as rx/0 ([fb1884f](https://github.com/Jagtech-Services/go-xmr-lib/commit/fb1884fa7d6a3351254fad6b68f1763194b9fe60))
* **hashValidation:** keep a forced reseed from being skipped after SetCurrentSeed ([e671241](https://github.com/Jagtech-Services/go-xmr-lib/commit/e6712412148cd4ddb2ce5e3c83e6e9728e86432a))
* **hashValidation:** make Commitment reject a hash that is not 32 bytes ([cb92975](https://github.com/Jagtech-Services/go-xmr-lib/commit/cb929751f8ce60b2eae5f8cec0c1403e138450ed))
* **hashValidation:** never return a nil hash without an error, heal seed mismatches, serialize reseeds ([edef355](https://github.com/Jagtech-Services/go-xmr-lib/commit/edef355ad25880054595c103888041816e9bd48b))
* **hashValidation:** resend a request that met the daemon's idle close ([3c44092](https://github.com/Jagtech-Services/go-xmr-lib/commit/3c44092c149e1b744eb1a025a98209fc08a3ccad))
* **hashValidation:** share a failed seed push with the callers queued for it ([a6fab96](https://github.com/Jagtech-Services/go-xmr-lib/commit/a6fab96cf9441ee599a6bf932d0284e875fff2a2))
* **proto:** correct go_package and carry next_seed_hash on BlockTemplate ([ccc4a48](https://github.com/Jagtech-Services/go-xmr-lib/commit/ccc4a48bd1fa512791c03a8fe8aa0486631efe52))
* **support:** refuse an address whose public keys Monero refuses ([5f5273a](https://github.com/Jagtech-Services/go-xmr-lib/commit/5f5273a90b5037a0e325dc8b41de821e8d7fa263))
* **support:** serialize the tx count as a varint, bounds-check template parsing, validate address length ([ded4805](https://github.com/Jagtech-Services/go-xmr-lib/commit/ded4805ba8a3aa1435f8f894a5d8526fe134f05b))
* **wallet:** do not report a transfer without a transaction hash as success ([240c023](https://github.com/Jagtech-Services/go-xmr-lib/commit/240c02311b8502bc785eb54a960df70e923a4d5d))
* **wallet:** treat every unconfirmed transfer outcome as ambiguous, report store errors ([2063e8a](https://github.com/Jagtech-Services/go-xmr-lib/commit/2063e8ae6be34d849cb5375bd1d257a236a359d4))
* **wallet:** treat only refusal HTTP statuses as definitive for transfers ([be266eb](https://github.com/Jagtech-Services/go-xmr-lib/commit/be266eb7283fa1675626edcbf203afa4e2b8928c))
* **wallet:** treat transfer JSON-RPC errors as ambiguous unless proven pre-commit ([b4e5636](https://github.com/Jagtech-Services/go-xmr-lib/commit/b4e5636c232005687048561683e830767b70cf9b))


### Miscellaneous Chores

* remove Python packaging files committed by mistake ([63da5d0](https://github.com/Jagtech-Services/go-xmr-lib/commit/63da5d0b32cdc011740ff035d9144921bda07d53))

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
