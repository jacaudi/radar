# Changelog

## [1.3.0](https://github.com/jacaudi/radar/compare/v1.2.0...v1.3.0) (2026-12-21)


### Features

* **log:** omit blank string fields from the scan access line ([#68](https://github.com/jacaudi/radar/issues/68)) ([1685b08](https://github.com/jacaudi/radar/commit/1685b08ec6b283b9146bc5100f590e817632e995)), refs [#67](https://github.com/jacaudi/radar/issues/67)


### Dependencies

* **renovate:** upgrading googleapis/release-please-action from v5.0.2 to v5.0.3 ([#72](https://github.com/jacaudi/radar/issues/72)) ([f277a25](https://github.com/jacaudi/radar/commit/f277a25d90f644bd15b6d5cc064e5e70ac75b632))
* **renovate:** upgrading playwright from 1.66.0 to 1.66.1 ([#74](https://github.com/jacaudi/radar/issues/74)) ([84213de](https://github.com/jacaudi/radar/commit/84213de6d19a1ded2197b74fc00729ac1044f02f))

## [1.2.0](https://github.com/jacaudi/radar/compare/v1.1.0...v1.2.0) (2026-12-13)


### Features

* **api:** select the scan tilt with tilt= ([7343f48](https://github.com/jacaudi/radar/commit/7343f48f9c42b755bcc897865dc106bdfe0f3fe4)), closes [#47](https://github.com/jacaudi/radar/issues/47)
* **api:** serve velocity, correlation coefficient and differential reflectivity ([#60](https://github.com/jacaudi/radar/issues/60)) ([28b38d9](https://github.com/jacaudi/radar/commit/28b38d949d07113d3f977051180d87c2a7c63fcd)), closes [#48](https://github.com/jacaudi/radar/issues/48)
* **api:** toggleable ProbSevere overlay (NOAA/CIMSS MRMS, prob_severe) ([#62](https://github.com/jacaudi/radar/issues/62)) ([16b7273](https://github.com/jacaudi/radar/commit/16b727393e514fa729cbace9911476227375cb8a)), closes [#50](https://github.com/jacaudi/radar/issues/50)
* **api:** toggleable storm-track overlay (Level III NST, product 58) ([#59](https://github.com/jacaudi/radar/issues/59)) ([632b416](https://github.com/jacaudi/radar/commit/632b41627fa4e9462de3d51d2e8918148d82ab62)), closes [#49](https://github.com/jacaudi/radar/issues/49)
* **server:** gzip GeoJSON by Accept-Encoding, with Vary and a tag per coding ([9472e00](https://github.com/jacaudi/radar/commit/9472e00fdf9ed2de5d56cf297d519563cb580ab3)), closes [#51](https://github.com/jacaudi/radar/issues/51)
* **server:** mark every /v1/scan error no-store and pin HEAD to GET ([e74a184](https://github.com/jacaudi/radar/commit/e74a184b639e1a57d5413c03d6503644693103f7)), closes [#51](https://github.com/jacaudi/radar/issues/51)
* **server:** send a weak ETag on /v1/scan and answer If-None-Match with 304 ([4fcf129](https://github.com/jacaudi/radar/commit/4fcf12944d56d73337cac48bc6ace034739f3ec6)), closes [#51](https://github.com/jacaudi/radar/issues/51)
* **server:** send Cache-Control on /v1/scan 200s and 304s ([323ddc9](https://github.com/jacaudi/radar/commit/323ddc94eaeaa41ed2f4441253fcb58561cfcb47)), closes [#51](https://github.com/jacaudi/radar/issues/51)
* **server:** send CORS headers on every /v1/scan response ([9385b1b](https://github.com/jacaudi/radar/commit/9385b1bf520a07b7c928f801e89d82ca5599163e)), closes [#51](https://github.com/jacaudi/radar/issues/51)


### Bug Fixes

* **server:** address the review of the /v1/scan cache contract ([92af88b](https://github.com/jacaudi/radar/commit/92af88b7e8f787c5458598201d8ef04aa0eba625)), closes [#51](https://github.com/jacaudi/radar/issues/51)
* **server:** recompute a cached 304's data age and correct the * wording ([a1d7865](https://github.com/jacaudi/radar/commit/a1d7865d393d5220a318b272df1e397759ff9e1f)), closes [#51](https://github.com/jacaudi/radar/issues/51)


### Dependencies

* **renovate:** upgrading astral-sh/setup-uv from v10.4.1 to v10.4.2 ([#41](https://github.com/jacaudi/radar/issues/41)) ([bdbb78e](https://github.com/jacaudi/radar/commit/bdbb78ecfde7181047a0a723ad2e098bc7b85ae8))
* **renovate:** upgrading common from 5.3.0 to 5.4.0 ([#42](https://github.com/jacaudi/radar/issues/42)) ([c120666](https://github.com/jacaudi/radar/commit/c120666fc81399c72c0ebedfe8cb78feaa5135e3))
* **renovate:** upgrading go from 1.27.4 to 1.27.5 ([#46](https://github.com/jacaudi/radar/issues/46)) ([2cefd2b](https://github.com/jacaudi/radar/commit/2cefd2b11d983de4028ae430a03e37cd3bd924ba))
* **renovate:** upgrading go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp from v0.72.0 to v0.73.0 ([#40](https://github.com/jacaudi/radar/issues/40)) ([c60f077](https://github.com/jacaudi/radar/commit/c60f077908811eca348da8274bdedc5e76b407cd))
* **renovate:** upgrading golang.org/x/perf from 4febdb0 to 331cfee ([#64](https://github.com/jacaudi/radar/issues/64)) ([a06ed29](https://github.com/jacaudi/radar/commit/a06ed295ae4af390f42a06a60bb6336dd806d0e6))
* **renovate:** upgrading golang.org/x/vuln from v1.10.0 to v1.11.0 ([#44](https://github.com/jacaudi/radar/issues/44)) ([95d09d2](https://github.com/jacaudi/radar/commit/95d09d21aecb7ad06b7347c66fcce7288c96c726))
* **renovate:** upgrading googleapis/release-please-action from v5.0.1 to v5.0.2 ([#65](https://github.com/jacaudi/radar/issues/65)) ([1736433](https://github.com/jacaudi/radar/commit/1736433865be4b80126d023a868a52cc3315597a))
* **renovate:** upgrading opentelemetry-go monorepo ([#37](https://github.com/jacaudi/radar/issues/37)) ([6c6a670](https://github.com/jacaudi/radar/commit/6c6a67082f0bc8b0701627adca2a7d946066c244))
* **renovate:** upgrading playwright from 1.65.2 to 1.66.0 ([#45](https://github.com/jacaudi/radar/issues/45)) ([de1540d](https://github.com/jacaudi/radar/commit/de1540df86ec18ac81169e97f99a127950912776))


### Documentation

* document the tilt parameter and WithTilt ([a22c7e5](https://github.com/jacaudi/radar/commit/a22c7e591ed258b3a2b90ae819da4e8b5cea5727)), closes [#47](https://github.com/jacaudi/radar/issues/47)
* **radarclient:** correct the Level III N0B fallback claim ([6492ec4](https://github.com/jacaudi/radar/commit/6492ec4e3c4d0eed5d7c7af63051ec354bc54f0b)), closes [#53](https://github.com/jacaudi/radar/issues/53)
* state the /v1/scan cache contract in docs/ and the OpenAPI document ([c887b63](https://github.com/jacaudi/radar/commit/c887b63c5261a3b832a8684906b740bceeffc39b)), closes [#51](https://github.com/jacaudi/radar/issues/51)

## [1.1.0](https://github.com/jacaudi/radar/compare/v1.0.0...v1.1.0) (2026-12-04)


### Features

* **archive2:** tell whether a Level II file ends its volume ([6a1ced7](https://github.com/jacaudi/radar/commit/6a1ced733fed343ffb61545d673ea68781c2aa1c))
* **config:** add S3_BUCKET_L2_ARCHIVE ([d2673ef](https://github.com/jacaudi/radar/commit/d2673ef2fbbbdc1ce6c1b107524eb8a364382449))
* **frames:** keep only full frames with --require; viewer and Shortcut ask for sweep ([df3c493](https://github.com/jacaudi/radar/commit/df3c4930e685e70b7ced73d44f619a28b7eb353d))
* **level2:** find past volumes in the archive bucket ([b83b007](https://github.com/jacaudi/radar/commit/b83b00735413c7eaa6b46ce938416d1e22f5b41d))
* **level3:** find the newest product in a time window ([679a633](https://github.com/jacaudi/radar/commit/679a633d3b6e7bee632670d9832345c86201e996))
* **metrics:** count require requests by the rung that served them ([e3afb16](https://github.com/jacaudi/radar/commit/e3afb164937040179c10b75023c77e0286532647))
* **pipeline:** add NewestIn to the Fetcher contract and key archive refs apart ([9ac9277](https://github.com/jacaudi/radar/commit/9ac92776826401af62b7373aae9d7e3d55498d63))
* **pipeline:** bound the require ladder by a time window ([59759f8](https://github.com/jacaudi/radar/commit/59759f8a190f887a66a43ef2d5e19e674e4f6797))
* **pipeline:** remember each site's last full snapshot and expose Spans360 ([3624f9e](https://github.com/jacaudi/radar/commit/3624f9e85c5fe5a245f4c8e62a8992b632fd81fa))
* **pipeline:** resolve recent at times through the live path ([db82fc4](https://github.com/jacaudi/radar/commit/db82fc4bbc7b33950a5578715813e9d6f8ed78a7))
* **pipeline:** serve a scan at a given time from the archive leg ([0df9514](https://github.com/jacaudi/radar/commit/0df9514c6ca1a4f382d5f1f46b6fb9a9bfdf3c25))
* **pipeline:** serve require=sweep|volume through a three-rung ladder ([9d11918](https://github.com/jacaudi/radar/commit/9d119180ed642ac0dd10a9f2b812dcd875642c4d))
* **pipeline:** step back to the previous complete volume under its own flight ([362536a](https://github.com/jacaudi/radar/commit/362536ad91b7ed3f1c02f233bf91335b5b9af1f8))
* **radarclient:** add WithAt ([b3f185e](https://github.com/jacaudi/radar/commit/b3f185e19b463bb7bd56a3d76478a750baf2a987))
* **radarclient:** add WithRequire ([a50457a](https://github.com/jacaudi/radar/commit/a50457a6b83d616e5c542fde7d33e479aca99e1a))
* **scan:** add the Require rule for full-image requests ([b3c984f](https://github.com/jacaudi/radar/commit/b3c984f2ae8534a09f0dcd5940191ec051cd2cf3))
* **scan:** share the 20-minute stale threshold and flag archive refs ([ae5d8f7](https://github.com/jacaudi/radar/commit/ae5d8f700f43d77631db633913892207daf4c6e7))
* **server:** accept at=&lt;RFC 3339 time&gt; on /v1/scan ([0a80281](https://github.com/jacaudi/radar/commit/0a80281469fd33caf2125f18d7427666f4deb662))
* **server:** accept require=sweep|volume on /v1/scan ([9ba3feb](https://github.com/jacaudi/radar/commit/9ba3feb72319caf3e5ddef0fe7f8c64e24c95dda))
* **shortcut:** add a Cherri shortcut that shows the latest radar image ([d83d17e](https://github.com/jacaudi/radar/commit/d83d17ec484a46b2305653a4ef4b1638d06c5289))


### Bug Fixes

* address security audit finding S1 ([f5af350](https://github.com/jacaudi/radar/commit/f5af35069bc160e8d4a2cad2d446c6d4ea48d048))
* address security audit finding S1 ([7e1e0cd](https://github.com/jacaudi/radar/commit/7e1e0cdf0bdf7a8625d62122374891c1d92ed6c0))
* **frames:** skip incomplete volumes before download and log written frames ([118c091](https://github.com/jacaudi/radar/commit/118c0912b04b669258053e3c8517832f1c9868ed))
* **level2:** wrap a cancel during the end-of-volume check ([46c9d8a](https://github.com/jacaudi/radar/commit/46c9d8a831a3ce2c4b315e5a6b2a13cd931ffd36))
* **radar:** log each /v1/scan request at INFO ([01c1b53](https://github.com/jacaudi/radar/commit/01c1b53979c72d2a70210005ed8259d1918283ff)), closes [#32](https://github.com/jacaudi/radar/issues/32)
* **server:** address the final review's minor findings ([1341d5a](https://github.com/jacaudi/radar/commit/1341d5aaea0015d3228e8df7e623821457b389fa)), closes [#32](https://github.com/jacaudi/radar/issues/32)
* **server:** record every request in one access record ([458a607](https://github.com/jacaudi/radar/commit/458a607650ec5a559f0f71e4d2b718d7abcda7d9)), closes [#32](https://github.com/jacaudi/radar/issues/32)
* **server:** refuse the zero time as at ([2d65e9c](https://github.com/jacaudi/radar/commit/2d65e9c8dd839a851aefc5fffe71e64adb70b11f))


### Dependencies

* **renovate:** upgrading docker/dockerfile from 1.7 to 1.29 ([866b75c](https://github.com/jacaudi/radar/commit/866b75ca4f2b11ecede7c85fca4926252f165d91))
* **renovate:** upgrading GitHub Actions ([36af408](https://github.com/jacaudi/radar/commit/36af408fe905b3e794b4e5146c9602cd04ddbd65))
* **renovate:** upgrading go-toolchain ([797d74f](https://github.com/jacaudi/radar/commit/797d74f01f93e5353127f3d6e895664f3e98a88a))
* **renovate:** upgrading node from v24.23.0 to v26.14.0 ([c923e55](https://github.com/jacaudi/radar/commit/c923e5508f2aca885f22686e4ea9dcc8d939ee67))
* **renovate:** upgrading playwright from 1.63.0 to 1.65.2 ([363bbd8](https://github.com/jacaudi/radar/commit/363bbd876867f47606cc093e893869138cb46080))


### Documentation

* add the archive-stall live-edge caveat and state the at rung exactly ([33d9546](https://github.com/jacaudi/radar/commit/33d95465f70b757911f7c2b27a725d5745e90b2f))
* correct the require 404 example ([4d1bfa5](https://github.com/jacaudi/radar/commit/4d1bfa5b8c729f238201703b149292434d5044c3))
* describe at= as built ([414d572](https://github.com/jacaudi/radar/commit/414d572f47642916f7540efc1ad43e5d8edce3d6))
* **design:** a scan at a given time (at=) ([3cdc266](https://github.com/jacaudi/radar/commit/3cdc2661056160ca151cb42e0201f1f701b87038))
* **design:** at= listings hold at most 4 discovery slots ([d711dc3](https://github.com/jacaudi/radar/commit/d711dc3c2ca1cc774bcef0147b1cad7eabe58b94))
* **design:** fold drift D1–D8 into the at= design as built ([21136d3](https://github.com/jacaudi/radar/commit/21136d33f4ba38517c9d1266b9516f75b0914663))
* **design:** full-image scans on request (require=) ([59cbdf7](https://github.com/jacaudi/radar/commit/59cbdf78edc6f89b4404ae6b0b74930144bf4bbc))
* **design:** one log line per /v1/scan request ([#32](https://github.com/jacaudi/radar/issues/32)) ([fa31c5e](https://github.com/jacaudi/radar/commit/fa31c5e6cd88547cdec9c03f77f2f3f81b4e07e6))
* **design:** scan-require as built ([c95138e](https://github.com/jacaudi/radar/commit/c95138ecc9c04fb1a87e980d5c9af3e529977952))
* document at= ([0f7f20e](https://github.com/jacaudi/radar/commit/0f7f20ee5e661d25b1ccc211a4deff0c1b4f0e9c))
* document require=sweep|volume ([45ee539](https://github.com/jacaudi/radar/commit/45ee53988ab5425cb124fe8e040410f269602ac4))
* document the scan access line ([41f50e1](https://github.com/jacaudi/radar/commit/41f50e1158feb6f38e99f000f6e4566d83fac8ee)), closes [#32](https://github.com/jacaudi/radar/issues/32)
* drop the scan-require implementation plan from the tree ([d8250bf](https://github.com/jacaudi/radar/commit/d8250bf257d3a6c39ea3167ca1bcb97fce113306))
* say exactly when rung="at" is counted ([dd6815b](https://github.com/jacaudi/radar/commit/dd6815b0bbc277b1f4d90527600dd7442034c570))


### Miscellaneous Chores

* **repo:** ignore docs/plans ([29faeee](https://github.com/jacaudi/radar/commit/29faeee789644548502c98b15e29de1aed1f0dea))
* **viewer:** lower the viewer's dBZ floor to 10 ([#34](https://github.com/jacaudi/radar/issues/34)) ([55e1c5b](https://github.com/jacaudi/radar/commit/55e1c5bfcf4a3301894afcc5c702e8806ce777a3))

## [1.0.0](https://github.com/jacaudi/radar/compare/v0.1.0...v1.0.0) (2026-12-02)


### ⚠ BREAKING CHANGES

* **sites:** github.com/jacaudi/radar is no longer an importable package; the site table is internal. Use github.com/jacaudi/radar/radarclient (NearestSite, IsValidSite, NormalizeSite).

### Refactors

* **service:** remove the python service ([b7ae9fe](https://github.com/jacaudi/radar/commit/b7ae9fe66b308cce1d10e4a1b08b22219a3c5523))
* **sites:** move the site table to internal/sites ([9c7a8aa](https://github.com/jacaudi/radar/commit/9c7a8aa0bbe2d0a94c109b483a62bfb749be4f6e))


### Dependencies

* **renovate:** upgrading matplotlib from 3.11.1 to 3.11.2 ([#6](https://github.com/jacaudi/radar/issues/6)) ([6838e29](https://github.com/jacaudi/radar/commit/6838e291986e0d80534eb43316c71d9fd1385176))


### Documentation

* drop the python service from the docs ([29afb6c](https://github.com/jacaudi/radar/commit/29afb6cb164055571c43bd3c3d4b45a9d5269fd1))

## 0.1.0 (2026-12-01)


### ⚠ BREAKING CHANGES

* **service:** rewrite the radar service in go behind the same /v1/scan contract ([#1](https://github.com/jacaudi/radar/issues/1))

### Features

* **api:** accept ?min_dbz= to set the GeoJSON floor per request ([418cc90](https://github.com/jacaudi/radar/commit/418cc90f46a4d6acfcce0bc84d1f6b9c87f7f6a4))
* **api:** GET /metrics via one OTel MeterProvider ([c954eac](https://github.com/jacaudi/radar/commit/c954eaca1fec60044bcf43f93f78a630ab814847))
* **api:** GET /ready ([0c86aaa](https://github.com/jacaudi/radar/commit/0c86aaa011dcb1dd4536e88043ecdefd5447a7ed))
* **client:** Config, New, the transport stack, and both encodings ([ce3b4ed](https://github.com/jacaudi/radar/commit/ce3b4edafdcb16c1dedce72b1b0b58d7c53877c9))
* **client:** functional options that write straight into url.Values ([05b8b6c](https://github.com/jacaudi/radar/commit/05b8b6c1c8c1efb5643ba293acaa8894f92739d6))
* **client:** module skeleton, the embedded site table, the go-tricorder lint gate, and a two-language taskfile ([ce6f905](https://github.com/jacaudi/radar/commit/ce6f90517b79d5516915881bd9c7ff24068c15f6))
* **client:** NearestSite and IsValidSite over the embedded table ([bbbfdfa](https://github.com/jacaudi/radar/commit/bbbfdfa47a3193f2922b1db8792c0321609e3748))
* **client:** port DRAS's retry transport onto a per-status attempt table ([981ab90](https://github.com/jacaudi/radar/commit/981ab9037ae522b79a063d383270c1d9c91bf6a5))
* **client:** the six sentinels and the structured APIError ([031c51b](https://github.com/jacaudi/radar/commit/031c51b784bbcd7c07ac22398e40bc21938622fb))
* **client:** the X-Radar-Metadata decoder, shared by both encodings ([29520c5](https://github.com/jacaudi/radar/commit/29520c5c1391e6974fb2694857600c41d7de9704))
* **config:** add the four READY_* knobs ([65d55db](https://github.com/jacaudi/radar/commit/65d55db51e80502b8016c070b841b0058f8c668a))
* **docker:** containerize the service ([16fd95b](https://github.com/jacaudi/radar/commit/16fd95b84bb9acc9403aab6813d97b3eb34e7984))
* **geojson:** drop the capture floor to 0 dBZ ([eeb79a5](https://github.com/jacaudi/radar/commit/eeb79a52457f1318629f10a5d319edd04e395174))
* **geojson:** raise the capture floor to 15 dBZ ([2299058](https://github.com/jacaudi/radar/commit/22990581da70db002ee6c994e6ace9e0b83578db))
* **geojson:** raise the capture floor to 20 dBZ ([89385df](https://github.com/jacaudi/radar/commit/89385df7c23f6b7f2f6135ade3ec97a9da722bc2))
* **readiness:** decode Level II at startup, closing the last decode gap ([1896657](https://github.com/jacaudi/radar/commit/1896657d2db9b3c98beba53d9d70dc0f57d55501))
* **readiness:** network checks, the refresher, and static retry ([9e328f8](https://github.com/jacaudi/radar/commit/9e328f89d294b9b82c6b48378a381414a8e918d2))
* **readiness:** render_queue check with hysteresis in both directions ([7e4df82](https://github.com/jacaudi/radar/commit/7e4df821e1997a11d8a756351f65782f2ade4ebe))
* **readiness:** start the monitor, export §7.4's metrics, smoke both ([f88c7f1](https://github.com/jacaudi/radar/commit/f88c7f1ae9d02274aac9dab1716a086a799d7f32))
* **readiness:** startup smoke render, from a fixture that ships ([d61ce76](https://github.com/jacaudi/radar/commit/d61ce763a7b41c6eb9f562b7ec781eefa9bd5131))
* **readiness:** the check result model ([79de59f](https://github.com/jacaudi/radar/commit/79de59f9464a6c1b9734222387ea7532ca4f02bc))
* **readiness:** the four static checks ([ae60026](https://github.com/jacaudi/radar/commit/ae600268286a081ed98119aa31fb956d3b7a880b))
* **service:** rewrite the radar service in go behind the same /v1/scan contract ([#1](https://github.com/jacaudi/radar/issues/1)) ([fc4882d](https://github.com/jacaudi/radar/commit/fc4882d8c0a463cc0e0965e42f2433109c24eede))
* **task-10:** byte-budgeted payload cache ([631507c](https://github.com/jacaudi/radar/commit/631507cc4990a14775384de4f8f5b33d13c8aac7))
* **task-11:** bounded render queue with fail-fast admission ([097aa22](https://github.com/jacaudi/radar/commit/097aa22a78fe5f09538895bc4e976a3554477b12))
* **task-12:** request orchestration with discovery-first cache keys ([c0562e2](https://github.com/jacaudi/radar/commit/c0562e2424fd3fe597ecc44fe359803b0952faa1))
* **task-13:** v1 wire contract serving the full source x format matrix ([52901af](https://github.com/jacaudi/radar/commit/52901afd95c05cd06aab160164dc6df17fb2ecd9))
* **task-1:** project scaffolding, test harness, and fixtures ([fefea60](https://github.com/jacaudi/radar/commit/fefea6036623f53f37101dea6027f156601b4ade))
* **task-2:** site table with both ICAO and 3-char code forms ([62b575e](https://github.com/jacaudi/radar/commit/62b575eb26d5136d5d0ac73150c815744962bc79))
* **task-3:** error code set and environment configuration ([44f725f](https://github.com/jacaudi/radar/commit/44f725f399c4eaffc3d5b6c3b9b8795a0f64dcd0))
* **task-4:** source-agnostic domain model ([0205a81](https://github.com/jacaudi/radar/commit/0205a81bf568118cf137780d8c0371c02b7cecc2))
* **task-5:** Source protocol and the Level III source ([a837750](https://github.com/jacaudi/radar/commit/a8377500dc09fea01f8455359891bb4e98ef98f4))
* **task-6:** Level II source with explicit sweep selection ([f3b5d52](https://github.com/jacaudi/radar/commit/f3b5d521d6aa47c33d243441dc77ab56ef6c0c4c))
* **task-7:** Renderer protocol and GeoJSON renderer across both sources ([62594e6](https://github.com/jacaudi/radar/commit/62594e6acc2f6e14dcc3b6c6f144f5781ab850f7))
* **task-8:** port basemap, furniture, style, and view presets from dras ([7ba6eea](https://github.com/jacaudi/radar/commit/7ba6eea5310ae11effc010c1cc7328384b606289))
* **task-9:** PNG renderer across both sources ([3846bd2](https://github.com/jacaudi/radar/commit/3846bd2f9819ce1cc4d0f090dcf950840368dbc0))
* **tools:** promote the map viewer to the application smoke test ([3607246](https://github.com/jacaudi/radar/commit/36072468aedcacf032f37c180c9d8ad29e8d7508))


### Bug Fixes

* **client:** do not dereference a missing response in the redirect transport ([e913921](https://github.com/jacaudi/radar/commit/e9139213e9250c8fea10d3f5c66417fd29d90d70))
* **client:** keep the error code when only the detail is unusable ([b9eb898](https://github.com/jacaudi/radar/commit/b9eb898294db662325771fb2f6ee0aba3cff2567))
* **client:** reject a BaseURL ending in a bare ? or # in New ([cab75d2](https://github.com/jacaudi/radar/commit/cab75d2419df03d56e12e7a95f2048a8ebad041f))
* **client:** stop following redirects, so a Location header cannot reach error text ([68af9e4](https://github.com/jacaudi/radar/commit/68af9e4a17aa73d0f47894f5819d05b08e27ddbf))
* **client:** stricter BaseURL handling, a typed Metadata.Source, and two tests that could not fail ([5662fd2](https://github.com/jacaudi/radar/commit/5662fd2217987f9038cc58c05ae2a28214773a60))
* **docs:** correct the alert recipe, the middleware claim, and six weak ([1a59169](https://github.com/jacaudi/radar/commit/1a59169f5ea964f904196952d3c3fddc6ce65cca))
* **geojson:** colour isobands with the PNG's reflectivity scale ([c73876f](https://github.com/jacaudi/radar/commit/c73876f7d667353c54487a387e36b65920c7e303))
* **geojson:** separate the data floor from the display cut, and size the edge budget by range ([19283e1](https://github.com/jacaudi/radar/commit/19283e149cb34e62e3314c8a05bff26b5b15cd89))
* **geojson:** stop rendering radial wedges at the sweep edges ([558c878](https://github.com/jacaudi/radar/commit/558c87890e4103deb40ac603254e0d3592031a82))
* **httpretry:** cap an absurd Retry-After instead of overflowing into an immediate retry ([b389104](https://github.com/jacaudi/radar/commit/b3891048f6b86545f5e72c517095b1dd3dfacbe0))
* **httpretry:** stop retrying a scheme mismatch, and harden three transport tests ([060315f](https://github.com/jacaudi/radar/commit/060315fe4ea1becb8e2432c72b9f50b746850193))
* **integration:** close the whole-branch review's blocking and significant findings ([f28483c](https://github.com/jacaudi/radar/commit/f28483cd92472b4db1de73c651df0f66d31a9995))
* **integration:** validate the product before keying a lock on it ([080b5f7](https://github.com/jacaudi/radar/commit/080b5f76ede9c9046b9da97b8003b23ae40ed60e))
* **metrics:** type the instruments, and stop the docs describing output ([c610540](https://github.com/jacaudi/radar/commit/c6105404938f29a2eaa7fff2b4a300f25702f174))
* **png:** draw the scan time, not an age, into a cached image ([ca3cba9](https://github.com/jacaudi/radar/commit/ca3cba9e73f4ef662ec2e83495089d9e9c1a9e33))
* **png:** drop footer fields to fit a narrow image, and size the strip in inches ([52e6036](https://github.com/jacaudi/radar/commit/52e60368f001de9a00d7e3d09c80fe5519f59296))
* **png:** give the scale bar label the same white halo as the city labels ([f6cb6d5](https://github.com/jacaudi/radar/commit/f6cb6d5a2a71146fe55683ab7f4afcac86b69705))
* **png:** move the dBZ colour bar under the map, and fill water to every edge ([cf78b92](https://github.com/jacaudi/radar/commit/cf78b927a3698f40bd94ec13707e701b5c9f5fd8))
* **png:** print "v" only before a version number in the footer ([7611105](https://github.com/jacaudi/radar/commit/7611105493eefa61c7e0c7053cb4e6846345fc28))
* **png:** stop drawing Py-ART's default latitude and longitude grid ([eb8557f](https://github.com/jacaudi/radar/commit/eb8557f1e601ae1fcf5ad4859bf225c898b6d561))
* **png:** with the footer off, put its line in a strip above the map ([6ef69aa](https://github.com/jacaudi/radar/commit/6ef69aaa2fe379b232c42884974e78fb4996dae1))
* **readiness:** report render_queue when it is not gating, and stop the ([4017464](https://github.com/jacaudi/radar/commit/40174649ada0fbceb065796fa840cca5789f7e15))
* **render:** clip gates beyond RANGE_LIMIT_KM before rendering ([3a55cc7](https://github.com/jacaudi/radar/commit/3a55cc7600e5fcdedae5e51f19e8647fd9e91126))
* **render:** put green back on the reflectivity scale ([adceb72](https://github.com/jacaudi/radar/commit/adceb72bd97e6b8d6202641fb5c769597c727e5f))
* **task-12:** fold Level II volume progress into the cache key ([d6f88c5](https://github.com/jacaudi/radar/commit/d6f88c58d4511e41cd7c7beb107343adca825881))
* **task-13:** close three wire-surface gaps found by probing the running app ([014746c](https://github.com/jacaudi/radar/commit/014746c13201c461909ce63c90d8ad0af9d97b2f))
* **task-2:** add verified overseas ICAO exceptions RKJK/RKSG/RODN ([d15a2b6](https://github.com/jacaudi/radar/commit/d15a2b68d4d610cf9d9f10b9df51161aa06c0e8c))
* **task-2:** finish the 13-&gt;16 amendment and add generator guards ([6865375](https://github.com/jacaudi/radar/commit/68653757fc4497a456dc3f5a7e95f7ea9b928cb5))
* **task-3:** cgroup test now runner-independent, NoReturn on _blank ([07b9dd5](https://github.com/jacaudi/radar/commit/07b9dd519e1559640afd81fb99443d930c70c6ff))
* **task-3:** close config fail-fast hole, single-source defaults ([ae609b0](https://github.com/jacaudi/radar/commit/ae609b0ceaeb9baafa513a336ee5209f1441b0bc))
* **task-4:** _iso_z verifies UTC instead of stamping Z blind ([6f94d38](https://github.com/jacaudi/radar/commit/6f94d3887a79cb3727c7e80873f29b03f75270d5))
* **task-5:** build_sources only builds sources that exist ([ce6a1c2](https://github.com/jacaudi/radar/commit/ce6a1c2964bf9d2a8dce7288197310db378a061a))
* **task-5:** catch BotoCoreError too, and move MPLBACKEND to the package init ([9c9bcab](https://github.com/jacaudi/radar/commit/9c9bcab31413ddaa06ed6d76eb917ec2712f4180))
* **task-6:** header-only Level II volume must not beat a usable one ([0c05b6d](https://github.com/jacaudi/radar/commit/0c05b6d08a81f5ac0b255cad58128e11fa14217f))
* **task-7:** build only what exists in get_renderer, make iso_z public ([a35ed93](https://github.com/jacaudi/radar/commit/a35ed93d6a082ab293984451e92d995db23f51ed))
* **task-7:** parse negative contour bands, single-source the data extent ([50d3d20](https://github.com/jacaudi/radar/commit/50d3d20b94a5a3767baa0394dac67e4de9de5b05))
* **task-8:** drop redundant Agg backend line, restore style.py rationale ([ad45ee7](https://github.com/jacaudi/radar/commit/ad45ee75df2d13fe0e07c9f1e720de9fc090e335))
* **task-9:** close the PNG figure leak found in review ([9e1505c](https://github.com/jacaudi/radar/commit/9e1505c2e8363dc21b25ae752fad618d6da4409c))
* **tasks,docs:** the smoke leg's environment, the gate's description, and stale comments ([cba0a65](https://github.com/jacaudi/radar/commit/cba0a652f3d6df456cf37d53b23a23adca2124d4))
* **tasks:** make three Go tasks independent of the caller's environment ([6d96cce](https://github.com/jacaudi/radar/commit/6d96cceec67e1d6961bc7be34384c0f97fccdf62))
* **test,docs:** close two regressions the fix wave introduced ([85a2b55](https://github.com/jacaudi/radar/commit/85a2b55c380f6a8202561fe8c25f6688a9b2eb02))


### Refactors

* **client:** spell the "radar GET &lt;path&gt;:" error lead once ([2136617](https://github.com/jacaudi/radar/commit/213661726d44b197d6642ec80f2d396a621feb45))


### Documentation

* add optional raw source archive ([a4c7f8b](https://github.com/jacaudi/radar/commit/a4c7f8bf6603e142dfc8603f0410e61d9e3a6080))
* add OTel observability with two sinks per signal, and probe starvation guards ([7f93c60](https://github.com/jacaudi/radar/commit/7f93c60ec2f330f434e97d2335a5e7e1398a570d))
* add unified radar service design ([da5ba68](https://github.com/jacaudi/radar/commit/da5ba68a3113a02e8ef6eb5ae328fec01449bd98))
* archive destination becomes a URI, local or S3 ([2733fc3](https://github.com/jacaudi/radar/commit/2733fc3282349d42e378bb88a56e0f0fca049960))
* **claude:** add repo guidance with a two-layer testing contract ([2e17d0c](https://github.com/jacaudi/radar/commit/2e17d0ce8586e8d1b2e234820d14fa1fd1e63e17))
* **client:** correct four comment sentences the fix-wave re-review found inaccurate ([ca609c9](https://github.com/jacaudi/radar/commit/ca609c9c448487b29a58bc51aed9e2e8a2c93107))
* **client:** record the follow-ups in the design's amendment note ([d1a9abd](https://github.com/jacaudi/radar/commit/d1a9abd065abe5e770c5a4e0587794a185f436e0))
* correct design defects found by the plan gate ([ecb9985](https://github.com/jacaudi/radar/commit/ecb99853da0e86f144c3a1543f1d3963f88ba09a))
* default READY_FAIL_ON_QUEUE_FULL to true ([f08b9d8](https://github.com/jacaudi/radar/commit/f08b9d8b33498793c0dde61e7630beec043f665d))
* drop the implementation plans from the tree ([f42f43e](https://github.com/jacaudi/radar/commit/f42f43e87cdfb780f6832472cbeb78ece8287c2a))
* move design to docs/designs/ for the feature-workflow Spec: convention ([e9d6228](https://github.com/jacaudi/radar/commit/e9d62281140702993f1c013fb12c70ca26a566e8))
* radar deploys as its own Service, not a pod sidecar ([2989905](https://github.com/jacaudi/radar/commit/298990561787a150eb04fc9824672370a6a13c8c))
* revision pass resolving adversarial review findings ([f2ac102](https://github.com/jacaudi/radar/commit/f2ac10217defa24ecf26aba099be74f764ba23ba))
* **smoke:** make reading /tmp/smoke.png part of the smoke routine ([d44d109](https://github.com/jacaudi/radar/commit/d44d109644cbcae5531ce47d52181df591bd5d59))
* span lines are DEBUG-level, drop TRACE_SPANS_TO_STDOUT ([72d13ee](https://github.com/jacaudi/radar/commit/72d13eefbc4ca36e086e462cfb9fe0105946ac83))


### Miscellaneous Chores

* **gitignore:** ignore docs/prompts ([7ec3d47](https://github.com/jacaudi/radar/commit/7ec3d47e43e2cd850fc96db527c06012354ad07a))
