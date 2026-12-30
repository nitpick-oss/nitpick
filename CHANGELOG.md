# Changelog

## [3.28.0](https://github.com/nitpick-oss/nitpick/compare/v3.27.0...v3.28.0) (2026-12-30)


### Features

* **deep-review:** proven medium floor, validate_ensemble, and NITPICK_TRACE_DIR ([#680](https://github.com/nitpick-oss/nitpick/issues/680)) ([9762afa](https://github.com/nitpick-oss/nitpick/commit/9762afac90ae17b7aab5a8a35d3ea7f4c763dec1))


### Fixes

* **deep-review:** calibrate local reasoning, critique, and sweeps ([#683](https://github.com/nitpick-oss/nitpick/issues/683)) ([f484f12](https://github.com/nitpick-oss/nitpick/commit/f484f12555259a43f788d67d070cbb9c0ce36a32))

## [3.27.0](https://github.com/nitpick-oss/nitpick/compare/v3.26.5...v3.27.0) (2026-12-29)


### Features

* **grounding:** add bundled pure-Go LSP, go/types, and grounded critique ([#681](https://github.com/nitpick-oss/nitpick/issues/681)) ([4d1be6d](https://github.com/nitpick-oss/nitpick/commit/4d1be6de666b18243735f6628415331826d2d77e))


### Fixes

* **deep-review:** move critique directives and data notice outside claim fence ([#670](https://github.com/nitpick-oss/nitpick/issues/670)) ([f7bef99](https://github.com/nitpick-oss/nitpick/commit/f7bef9960f00ecbd2f564b4263506cebbcb914bd))

## [3.26.5](https://github.com/nitpick-oss/nitpick/compare/v3.26.4...v3.26.5) (2026-12-26)


### Fixes

* **server:** repair invite form origin and report all local reviews ([#668](https://github.com/nitpick-oss/nitpick/issues/668)) ([dc1b57d](https://github.com/nitpick-oss/nitpick/commit/dc1b57d4029ad4fc207b37b47348e4b7ce1dcdd3))

## [3.26.4](https://github.com/nitpick-oss/nitpick/compare/v3.26.3...v3.26.4) (2026-12-26)


### Fixes

* **security:** remediate audited vulnerabilities across CLI, server, UI, and CI ([#654](https://github.com/nitpick-oss/nitpick/issues/654)) ([6c54d1f](https://github.com/nitpick-oss/nitpick/commit/6c54d1f3661b37728f36edbd8feb3746056a01f4))

## [3.26.3](https://github.com/nitpick-oss/nitpick/compare/v3.26.2...v3.26.3) (2026-12-25)


### Fixes

* **ci:** publish draft releases after uploading signed assets ([#652](https://github.com/nitpick-oss/nitpick/issues/652)) ([43adc0f](https://github.com/nitpick-oss/nitpick/commit/43adc0f06b43dfd88f52bfeab264f3342162b7c4))

## [3.26.2](https://github.com/nitpick-oss/nitpick/compare/v3.26.1...v3.26.2) (2026-12-25)


### Fixes

* **deep-review:** resolve seven audited pipeline bugs ([#650](https://github.com/nitpick-oss/nitpick/issues/650)) ([9f74beb](https://github.com/nitpick-oss/nitpick/commit/9f74beb5c0dd70f5b13bf7f64dd7a4047bf6fd03))
* **fast-review:** default fallback to deepseek-v4.1-flash-1214 ([#649](https://github.com/nitpick-oss/nitpick/issues/649)) ([b3b0832](https://github.com/nitpick-oss/nitpick/commit/b3b08326d3a8ed5906eb7bdddf2a6e518ad34164))
* **review:** resolve audited defects across all review modes ([#651](https://github.com/nitpick-oss/nitpick/issues/651)) ([32e47b8](https://github.com/nitpick-oss/nitpick/commit/32e47b8cdb253839e95ae7b13070a30313471eb8))
* **review:** withhold fast-review findings below 0.70 confidence ([#647](https://github.com/nitpick-oss/nitpick/issues/647)) ([f4428dd](https://github.com/nitpick-oss/nitpick/commit/f4428dd823744fc3abb4072b6516d291b8baba59))

## [3.26.1](https://github.com/nitpick-oss/nitpick/compare/v3.26.0...v3.26.1) (2026-12-24)


### Fixes

* **review:** stop losing and misreporting findings in all review modes ([#645](https://github.com/nitpick-oss/nitpick/issues/645)) ([056ec45](https://github.com/nitpick-oss/nitpick/commit/056ec4546c059ca08949b14a9af1e2a5a422c266))

## [3.26.0](https://github.com/nitpick-oss/nitpick/compare/v3.25.2...v3.26.0) (2026-12-23)


### Features

* **review:** enable heterogeneous swarm ensembles and live board pushes ([#642](https://github.com/nitpick-oss/nitpick/issues/642)) ([b866915](https://github.com/nitpick-oss/nitpick/commit/b86691508726e4ff5924f53006ea9d3c75582114))
* **review:** pair validator critique and active swarm board overseer ([#634](https://github.com/nitpick-oss/nitpick/issues/634)) ([b15bb2f](https://github.com/nitpick-oss/nitpick/commit/b15bb2f53a9c52fe843f769e7d3a4fd2c29eb723))


### Fixes

* **review:** bound deep-review sweep, token caps, and test impact ([#636](https://github.com/nitpick-oss/nitpick/issues/636)) ([4381ce7](https://github.com/nitpick-oss/nitpick/commit/4381ce71481000d7f87389e765f96f9db2551c8c))
* **review:** harden omitted-grade recovery, critique cap, and canary judge retry ([#632](https://github.com/nitpick-oss/nitpick/issues/632)) ([ca7241c](https://github.com/nitpick-oss/nitpick/commit/ca7241cb974bc49d3473eccb7cd7f08ac1551823))
* **review:** preserve distant sites on duplicate_of merges ([#639](https://github.com/nitpick-oss/nitpick/issues/639)) ([12842b2](https://github.com/nitpick-oss/nitpick/commit/12842b20fc3de49e5e4e1037b13f5f073d2eb489))
* **review:** recover stop-tag JSON and consolidate cross-chunk survivors ([#635](https://github.com/nitpick-oss/nitpick/issues/635)) ([f11faec](https://github.com/nitpick-oss/nitpick/commit/f11faec0b901d5f0da3bfad5068b0167813d2477))


### Performance

* **review:** disable reasoning on forced deep-review submissions ([#638](https://github.com/nitpick-oss/nitpick/issues/638)) ([75c6d22](https://github.com/nitpick-oss/nitpick/commit/75c6d224808b19d1cb0dafb9feeee9746bd2f50e))
* **review:** run deep-review critique chunks in parallel ([#637](https://github.com/nitpick-oss/nitpick/issues/637)) ([3c3251c](https://github.com/nitpick-oss/nitpick/commit/3c3251c62c9f0e1861f0f019ba016d853c08f6c2))


### Documentation

* add swarm-review to navigation, usage, and mode guides ([#641](https://github.com/nitpick-oss/nitpick/issues/641)) ([2a064fb](https://github.com/nitpick-oss/nitpick/commit/2a064fbd56e4c7e34b7b43fda1e0139d31829393))
* **findings:** record Blind Holdout [#3](https://github.com/nitpick-oss/nitpick/issues/3) deep and swarm results ([#640](https://github.com/nitpick-oss/nitpick/issues/640)) ([9632f06](https://github.com/nitpick-oss/nitpick/commit/9632f06aad5a21902f2632e474090bba221a0cde))
* refresh benchmark tables, review modes, and homepage stats ([#643](https://github.com/nitpick-oss/nitpick/issues/643)) ([7e7ffa6](https://github.com/nitpick-oss/nitpick/commit/7e7ffa666e23a1bc40edefd9099d693caacb80e9))

## [3.25.2](https://github.com/nitpick-oss/nitpick/compare/v3.25.1...v3.25.2) (2026-12-22)


### Fixes

* **review:** retry failed agents, peers, and empty forced submissions ([#630](https://github.com/nitpick-oss/nitpick/issues/630)) ([87640c7](https://github.com/nitpick-oss/nitpick/commit/87640c719e8f530bb5b56ff858c6467930a3b8f9))

## [3.25.1](https://github.com/nitpick-oss/nitpick/compare/v3.25.0...v3.25.1) (2026-12-22)


### Fixes

* **llm:** downgrade unsupported forced tool_choice to auto ([#628](https://github.com/nitpick-oss/nitpick/issues/628)) ([078730f](https://github.com/nitpick-oss/nitpick/commit/078730f7d994558cbcf781de38e71cf6ac453bc0))

## [3.25.0](https://github.com/nitpick-oss/nitpick/compare/v3.24.2...v3.25.0) (2026-12-21)


### Features

* **actions:** overhaul step summary to match sticky comment layout ([#626](https://github.com/nitpick-oss/nitpick/issues/626)) ([c1e6779](https://github.com/nitpick-oss/nitpick/commit/c1e6779c68aac068315c35ea3c1a557726c0bd77))
* **review:** add swarm-review peer board harness, contract, and chunked critique ([#616](https://github.com/nitpick-oss/nitpick/issues/616)) ([a2e7cbc](https://github.com/nitpick-oss/nitpick/commit/a2e7cbc2ca3a64800076426c9a5876779b50d467))


### Fixes

* **redact:** preserve module paths and kebab/snake identifiers ([#627](https://github.com/nitpick-oss/nitpick/issues/627)) ([6744b22](https://github.com/nitpick-oss/nitpick/commit/6744b227fe046549ab20ac3471f8313f695c663a))

## [3.24.2](https://github.com/nitpick-oss/nitpick/compare/v3.24.1...v3.24.2) (2026-12-20)


### Fixes

* **releasecanary:** strip forge PR env vars in child review runs ([#614](https://github.com/nitpick-oss/nitpick/issues/614)) ([a6dc2f3](https://github.com/nitpick-oss/nitpick/commit/a6dc2f3d82801fb5c0b6543c97e0386e801061b3))
* **releasecanary:** use server gateway endpoint path for judge calls ([#615](https://github.com/nitpick-oss/nitpick/issues/615)) ([b4435b1](https://github.com/nitpick-oss/nitpick/commit/b4435b18fca27fd341457ad58da4ba15d9360030))
* **review:** preserve distinct classes and stronger evidence in deep dedup ([#612](https://github.com/nitpick-oss/nitpick/issues/612)) ([e9e1a77](https://github.com/nitpick-oss/nitpick/commit/e9e1a77a37cdbf0227d58bb496811d40e83d4721))

## [3.24.1](https://github.com/nitpick-oss/nitpick/compare/v3.24.0...v3.24.1) (2026-12-20)


### Fixes

* **review:** request omitted critique grades without shifting indices ([#609](https://github.com/nitpick-oss/nitpick/issues/609)) ([60de4ea](https://github.com/nitpick-oss/nitpick/commit/60de4ea79855f2d80bfea263b03ca91df5e4c522))

## [3.24.0](https://github.com/nitpick-oss/nitpick/compare/v3.23.0...v3.24.0) (2026-12-20)


### Features

* **ci:** cross-compile analyzer image natively and release VS Code VSIX ([#604](https://github.com/nitpick-oss/nitpick/issues/604)) ([5b525b5](https://github.com/nitpick-oss/nitpick/commit/5b525b5e04df07fc21c0792dca1b3957623a2d1c))
* **insights:** emit inventory and policy on review and auto-derive relationships ([#605](https://github.com/nitpick-oss/nitpick/issues/605)) ([c94d850](https://github.com/nitpick-oss/nitpick/commit/c94d85043a2d4b642076c7f5cf7b6dd634e40e0c))
* **learnings:** read auto-learnings in review and check rulesets in doctor ([#606](https://github.com/nitpick-oss/nitpick/issues/606)) ([22fe2c5](https://github.com/nitpick-oss/nitpick/commit/22fe2c531397aaa02c71c01d968087512d5d1857))


### Fixes

* **converse:** reword blocked concession refusal and record [#472](https://github.com/nitpick-oss/nitpick/issues/472) evals ([#608](https://github.com/nitpick-oss/nitpick/issues/608)) ([778924f](https://github.com/nitpick-oss/nitpick/commit/778924f0a1923b2926206e0f459311b0c6c05363))

## [3.23.0](https://github.com/nitpick-oss/nitpick/compare/v3.22.0...v3.23.0) (2026-12-20)


### Features

* **ci:** add pre-packed multi-arch analyzer container image ([#598](https://github.com/nitpick-oss/nitpick/issues/598)) ([9f3b55b](https://github.com/nitpick-oss/nitpick/commit/9f3b55b1cc38058ae297fc667651c9cf1eac9b77))
* **vcs:** add Bitbucket Cloud and Azure DevOps pull request providers ([#597](https://github.com/nitpick-oss/nitpick/issues/597)) ([1a7156a](https://github.com/nitpick-oss/nitpick/commit/1a7156a542597301b59d6416ff5c184240cf459d))
* **vcs:** add GitLab REST v4 merge request provider and CI auto-detection ([#596](https://github.com/nitpick-oss/nitpick/issues/596)) ([087f3f4](https://github.com/nitpick-oss/nitpick/commit/087f3f4bdc9805b2d1ee411795a76783776025d7))
* **vscode:** add VS Code extension for local review, security, and slop ([#599](https://github.com/nitpick-oss/nitpick/issues/599)) ([b4ded42](https://github.com/nitpick-oss/nitpick/commit/b4ded421dd8a13865564ecf862bde5b0c9a23ad2))

## [3.22.0](https://github.com/nitpick-oss/nitpick/compare/v3.21.0...v3.22.0) (2026-12-20)


### Features

* **insights:** add Packages and Vulnerabilities inventory store and hub pages ([#594](https://github.com/nitpick-oss/nitpick/issues/594)) ([402c92b](https://github.com/nitpick-oss/nitpick/commit/402c92baad809be89554cbf5a0cc128500f54d14))
* **insights:** add Rules policy summaries and cross-repo Relationships pages ([#595](https://github.com/nitpick-oss/nitpick/issues/595)) ([f8fbb9b](https://github.com/nitpick-oss/nitpick/commit/f8fbb9b2b383456ce3b451641f5bc2ef4daf5008))
* **insights:** track comments_posted and show average comments per PR ([#593](https://github.com/nitpick-oss/nitpick/issues/593)) ([7dee1b1](https://github.com/nitpick-oss/nitpick/commit/7dee1b1e6c9882b7e6174ef8e469dc140a6b2e16))
* **server:** add outbound webhooks, notifications, and admin UI ([#592](https://github.com/nitpick-oss/nitpick/issues/592)) ([a9b776f](https://github.com/nitpick-oss/nitpick/commit/a9b776fc466b131f87a7728ca76f7a367f465b16))
* **server:** add self-service password change and forgot-password flow ([#591](https://github.com/nitpick-oss/nitpick/issues/591)) ([4ad2818](https://github.com/nitpick-oss/nitpick/commit/4ad2818575f39d9d2941b7ee7cfd4ac635dbe96c))

## [3.21.0](https://github.com/nitpick-oss/nitpick/compare/v3.20.0...v3.21.0) (2026-12-19)


### Features

* **bundle:** extend untouched caller tracing to Rust, Java, Kotlin, Ruby, C/C++ ([#586](https://github.com/nitpick-oss/nitpick/issues/586)) ([7cc6803](https://github.com/nitpick-oss/nitpick/commit/7cc680331c2d92c4bce8747da3f95dd15becf7f3))
* **converse:** add deterministic reply output guard and extended injection cases ([#585](https://github.com/nitpick-oss/nitpick/issues/585)) ([af91fdc](https://github.com/nitpick-oss/nitpick/commit/af91fdce68106e8d7616944fb337d011b05be160))
* **learnings:** add operator-owned auto-learnings sync and hub revocation ([#590](https://github.com/nitpick-oss/nitpick/issues/590)) ([6897dc3](https://github.com/nitpick-oss/nitpick/commit/6897dc38dac0bf32ef94aa1460311385d4e90cd5))
* **review:** add opt-in walkthrough diagram and issue thread command ([#587](https://github.com/nitpick-oss/nitpick/issues/587)) ([d7489e8](https://github.com/nitpick-oss/nitpick/commit/d7489e86977e349fe294ad1b924743f8dedec353))


### Fixes

* **autofix:** never retry or escalate declined findings and verify completeness ([#584](https://github.com/nitpick-oss/nitpick/issues/584)) ([31e093e](https://github.com/nitpick-oss/nitpick/commit/31e093ef949dfafaf6294c7a0bd257e4018452a4))
* **review:** trim context, cap depth, and cache splits on batch halving ([#583](https://github.com/nitpick-oss/nitpick/issues/583)) ([687a24c](https://github.com/nitpick-oss/nitpick/commit/687a24c42fb1d23ceb468c9b9e5afa73e16a8a79))

## [3.20.0](https://github.com/nitpick-oss/nitpick/compare/v3.19.0...v3.20.0) (2026-12-19)


### Features

* **server:** add database local accounts, invites, and SMTP delivery ([#581](https://github.com/nitpick-oss/nitpick/issues/581)) ([6b435ee](https://github.com/nitpick-oss/nitpick/commit/6b435ee9308588bdeb4249705dee42f40e15f684))

## [3.19.0](https://github.com/nitpick-oss/nitpick/compare/v3.18.0...v3.19.0) (2026-12-19)


### Features

* **login:** detect repo slug in workflow output and use OIDC in CI ([#577](https://github.com/nitpick-oss/nitpick/issues/577)) ([395fd4b](https://github.com/nitpick-oss/nitpick/commit/395fd4b724b90d756d9e91048b75159bc9bfb4e6))


### Fixes

* **server:** redirect root path to /ui/ when hub UI is enabled ([#580](https://github.com/nitpick-oss/nitpick/issues/580)) ([9c552f1](https://github.com/nitpick-oss/nitpick/commit/9c552f1a61fce68a5f17b4d8a96c3d7e2113687a))

## [3.18.0](https://github.com/nitpick-oss/nitpick/compare/v3.17.0...v3.18.0) (2026-12-19)


### Features

* **oidc:** support GitHub Actions OIDC across gateway, insights, and notary ([#575](https://github.com/nitpick-oss/nitpick/issues/575)) ([907ba12](https://github.com/nitpick-oss/nitpick/commit/907ba120b7c47facf3969f6221f8c0b71e9ee824))

## [3.17.0](https://github.com/nitpick-oss/nitpick/compare/v3.16.0...v3.17.0) (2026-12-19)


### Features

* **review:** speed up default review with partitioned sweep and medium critique ([#572](https://github.com/nitpick-oss/nitpick/issues/572)) ([6193103](https://github.com/nitpick-oss/nitpick/commit/61931033062be5856c8fcbdcd052c9b6114cf6f5))


### Fixes

* **linters:** omit unsupported -- separator from cppcheck arguments ([#573](https://github.com/nitpick-oss/nitpick/issues/573)) ([4ca1de2](https://github.com/nitpick-oss/nitpick/commit/4ca1de2e594b1bbc590c4c6d8e3b86d751a40307))

## [3.16.0](https://github.com/nitpick-oss/nitpick/compare/v3.15.0...v3.16.0) (2026-12-18)


### Features

* improve deep-review precision, OTLP sessions, and nitpick doctor ([#571](https://github.com/nitpick-oss/nitpick/issues/571)) ([62dc640](https://github.com/nitpick-oss/nitpick/commit/62dc6407e9529094dd71e8740aee6079807fe664))
* **review:** upgrade PR summary layout, scorecard, and comment polish ([85d2430](https://github.com/nitpick-oss/nitpick/commit/85d2430ee0316cb4ade07faf01218f11e0233446))


### Fixes

* **linters:** fail closed on analyzer errors and fix multicall shims ([21989de](https://github.com/nitpick-oss/nitpick/commit/21989de1e906002240ea00ef23383e1f10b29983))


### Documentation

* update benchmark results and guides for v3.15.0 vs Mira ([#568](https://github.com/nitpick-oss/nitpick/issues/568)) ([63df3f3](https://github.com/nitpick-oss/nitpick/commit/63df3f376b2d71bded3d7c5e993c0800bfd91134))

## [3.15.0](https://github.com/nitpick-oss/nitpick/compare/v3.14.0...v3.15.0) (2026-12-17)


### Features

* **actions:** add merge risk score, risk graphics, and details ([17cbc76](https://github.com/nitpick-oss/nitpick/commit/17cbc76eee5cb791b470f143b240b62aff9ac429))
* **review:** add parallel per-file sweep and tool-backed critique ([eb6d28a](https://github.com/nitpick-oss/nitpick/commit/eb6d28aeadf41c86a905afc0ce52a32789cdeb11))


### Fixes

* **review:** handle list_files in verify and fix high-risk gauge arc ([dee5773](https://github.com/nitpick-oss/nitpick/commit/dee57737e5ba2d0a7b27e6a2f87660768032b523))


### Documentation

* **website:** migrate docs to Astro Starlight with wide-screen UI ([e33ed13](https://github.com/nitpick-oss/nitpick/commit/e33ed13c1ae6dce7a82e223c9092f845d97201b8))
* **website:** update homepage and guides for three-tier review defaults ([#562](https://github.com/nitpick-oss/nitpick/issues/562)) ([9ca40d5](https://github.com/nitpick-oss/nitpick/commit/9ca40d5b1fb3516c40ed30a339e443a2458ef224))

## [3.14.0](https://github.com/nitpick-oss/nitpick/compare/v3.13.1...v3.14.0) (2026-12-17)


### Features

* **review:** default review to single-agent 6-turn deep engine ([#560](https://github.com/nitpick-oss/nitpick/issues/560)) ([039092b](https://github.com/nitpick-oss/nitpick/commit/039092b3ff8f1027544b718ff67ace952bff0bf7))

## [3.13.1](https://github.com/nitpick-oss/nitpick/compare/v3.13.0...v3.13.1) (2026-12-16)


### Fixes

* **deps:** update Go, UI, Docker, and GitHub Actions dependencies ([#558](https://github.com/nitpick-oss/nitpick/issues/558)) ([ce28fc8](https://github.com/nitpick-oss/nitpick/commit/ce28fc8e13ee865615986ee4165996b9b09bcea5))

## [3.13.0](https://github.com/nitpick-oss/nitpick/compare/v3.12.2...v3.13.0) (2026-12-15)


### Features

* **login:** turn on Investigation tracing at sign-in ([#557](https://github.com/nitpick-oss/nitpick/issues/557)) ([d5ba865](https://github.com/nitpick-oss/nitpick/commit/d5ba865e83082c4fe75bf0023546544a65285e2e))
* **observability:** add investigation exporter and enable command ([#542](https://github.com/nitpick-oss/nitpick/issues/542)) ([921394b](https://github.com/nitpick-oss/nitpick/commit/921394bf7b7fba2b4dff9bfdffb0c4cef5afe582))
* **server:** add Investigation ingest key to device sign-in ([#543](https://github.com/nitpick-oss/nitpick/issues/543)) ([660ccb2](https://github.com/nitpick-oss/nitpick/commit/660ccb22d0be22fd98cf62e0b03571182b364f55))
* **telemetry:** report review counts as investigation scores ([#538](https://github.com/nitpick-oss/nitpick/issues/538)) ([7f9b30d](https://github.com/nitpick-oss/nitpick/commit/7f9b30df8f180f703309653429a881df2aa59ba5))


### Fixes

* **telemetry:** stop exporting review counts as investigation scores ([#540](https://github.com/nitpick-oss/nitpick/issues/540)) ([5916742](https://github.com/nitpick-oss/nitpick/commit/5916742bae524feb35faa93b2d5ec6a778ca9b5e))

## [3.12.2](https://github.com/nitpick-oss/nitpick/compare/v3.12.1...v3.12.2) (2026-12-14)


### Fixes

* **ci:** semver tag filter for release workflows and security dep updates ([#536](https://github.com/nitpick-oss/nitpick/issues/536)) ([9b4faca](https://github.com/nitpick-oss/nitpick/commit/9b4facaa0555ae15028b3e8e691b73f5048f97a4))

## [3.12.1](https://github.com/nitpick-oss/nitpick/compare/v3.12.0...v3.12.1) (2026-12-14)


### Fixes

* **insights:** local repo registration and keyring-first auth fallback ([#532](https://github.com/nitpick-oss/nitpick/issues/532)) ([7068522](https://github.com/nitpick-oss/nitpick/commit/70685222ead481dcd0cef62c85cd5b3ed794992d))
* **review:** recover from truncated output and split oversized single-hunk files ([#534](https://github.com/nitpick-oss/nitpick/issues/534)) ([942d922](https://github.com/nitpick-oss/nitpick/commit/942d9221af0f1bd0880bfe29394ebef54b5465ad))

## [3.12.0](https://github.com/nitpick-oss/nitpick/compare/v3.11.0...v3.12.0) (2026-12-14)


### Features

* **gateway:** price unlisted models from the SDK's best-effort cards ([#529](https://github.com/nitpick-oss/nitpick/issues/529)) ([57172f0](https://github.com/nitpick-oss/nitpick/commit/57172f04838ba317750ac3193c0a0b435310d913))
* **gateway:** provider fallback prices UI and review timeout fixes ([#530](https://github.com/nitpick-oss/nitpick/issues/530)) ([7aad1e5](https://github.com/nitpick-oss/nitpick/commit/7aad1e5a9c607a54a72b023291546ab5de613a9d))

## [3.11.0](https://github.com/nitpick-oss/nitpick/compare/v3.10.3...v3.11.0) (2026-12-14)


### Features

* **gateway:** price pass-through models from the provider listing ([#526](https://github.com/nitpick-oss/nitpick/issues/526)) ([027d7ef](https://github.com/nitpick-oss/nitpick/commit/027d7ef20aaeeb0da9714a6ed5aff2e8961c874e))

## [3.10.3](https://github.com/nitpick-oss/nitpick/compare/v3.10.2...v3.10.3) (2026-12-13)


### Fixes

* **gateway:** translate reasoning fields per upstream provider ([#525](https://github.com/nitpick-oss/nitpick/issues/525)) ([d3d3db1](https://github.com/nitpick-oss/nitpick/commit/d3d3db10c3833fe008a362960ec1793e7b9905a3))

## [3.10.2](https://github.com/nitpick-oss/nitpick/compare/v3.10.1...v3.10.2) (2026-12-13)


### Fixes

* **gateway:** route pass-through names written provider:model ([#523](https://github.com/nitpick-oss/nitpick/issues/523)) ([1a56392](https://github.com/nitpick-oss/nitpick/commit/1a563921db09e584b8be4d41ee7c86012280f034))

## [3.10.1](https://github.com/nitpick-oss/nitpick/compare/v3.10.0...v3.10.1) (2026-12-13)


### Fixes

* repair security, slop, full-review, review, and standards bugs ([#521](https://github.com/nitpick-oss/nitpick/issues/521)) ([d152974](https://github.com/nitpick-oss/nitpick/commit/d15297443323cdbeb19d6ff6937f3c17b2cc0525))
* **telemetry:** export langfuse.observation.cost_details on generation spans ([#520](https://github.com/nitpick-oss/nitpick/issues/520)) ([3dc1464](https://github.com/nitpick-oss/nitpick/commit/3dc146458079b0dec0af0494917ca2fee1145b9f))

## [3.10.0](https://github.com/nitpick-oss/nitpick/compare/v3.9.0...v3.10.0) (2026-12-13)


### Features

* **chart:** pass extra environment variables to the server ([#519](https://github.com/nitpick-oss/nitpick/issues/519)) ([74a9076](https://github.com/nitpick-oss/nitpick/commit/74a90767f0f605c53c7b6b4e07461f8f38df8b45))
* **gateway:** allow all models for a provider ([#514](https://github.com/nitpick-oss/nitpick/issues/514)) ([ae159e8](https://github.com/nitpick-oss/nitpick/commit/ae159e823d3747b122e709abbdb475d37646f01f))
* **gateway:** export one generation span per proxied model call ([#516](https://github.com/nitpick-oss/nitpick/issues/516)) ([242e71e](https://github.com/nitpick-oss/nitpick/commit/242e71e9e85fe11d4057bba639b558bec7b3d24b))
* **mcp:** serve SEP-2640 skills and add hub MCP page ([#518](https://github.com/nitpick-oss/nitpick/issues/518)) ([dae651c](https://github.com/nitpick-oss/nitpick/commit/dae651ca1712be0d8107946465e6e1c17a1fe776))
* **server:** link signed-in people to the applications they may open ([#513](https://github.com/nitpick-oss/nitpick/issues/513)) ([e22f8fe](https://github.com/nitpick-oss/nitpick/commit/e22f8fe2baee7a0b324f08d6d357c1bb67533340))
* **ui:** edit and add gateway models in a drawer that does not overflow ([#512](https://github.com/nitpick-oss/nitpick/issues/512)) ([c6d045b](https://github.com/nitpick-oss/nitpick/commit/c6d045b8a6babccc400a809020dd54c8f00886e6))


### Fixes

* **review:** improve deep-review recall and precision ([#517](https://github.com/nitpick-oss/nitpick/issues/517)) ([b7143f9](https://github.com/nitpick-oss/nitpick/commit/b7143f96c168db5d209cc3cc8efb4313cff7a220))

## [3.9.0](https://github.com/nitpick-oss/nitpick/compare/v3.8.0...v3.9.0) (2026-12-13)


### Features

* **server:** sign people in to other apps as an OpenID Connect provider ([#508](https://github.com/nitpick-oss/nitpick/issues/508)) ([5a4afaf](https://github.com/nitpick-oss/nitpick/commit/5a4afaf6de77459ed25f6f8cdcf30e68d7e51bf3))


### Fixes

* **review:** give fast-review room to think and still answer ([#511](https://github.com/nitpick-oss/nitpick/issues/511)) ([3736de6](https://github.com/nitpick-oss/nitpick/commit/3736de63288993dc6ac80eb40218208a42da8504))
* **ui:** say what the answer size on a model is for ([#510](https://github.com/nitpick-oss/nitpick/issues/510)) ([59922e2](https://github.com/nitpick-oss/nitpick/commit/59922e2d7c28642e0b55aa6a23f412ad379b465b))

## [3.8.0](https://github.com/nitpick-oss/nitpick/compare/v3.7.0...v3.8.0) (2026-12-12)


### Features

* **server:** say which build is running on a System page ([#505](https://github.com/nitpick-oss/nitpick/issues/505)) ([f61e2be](https://github.com/nitpick-oss/nitpick/commit/f61e2be730a1f4dd8434f33ddb4bc2ed81e8d7e4))


### Fixes

* **gateway:** keep a long model call alive through a proxy ([#506](https://github.com/nitpick-oss/nitpick/issues/506)) ([3785404](https://github.com/nitpick-oss/nitpick/commit/3785404ef030a4583c9bab1bdf95d189b0029fbe))

## [3.7.0](https://github.com/nitpick-oss/nitpick/compare/v3.6.0...v3.7.0) (2026-12-12)


### Features

* **gateway:** pick a model from what the provider offers ([#504](https://github.com/nitpick-oss/nitpick/issues/504)) ([9c0777d](https://github.com/nitpick-oss/nitpick/commit/9c0777da256e8b93fcd18cbcb2ef5b8be827e20c))


### Documentation

* **server:** say the gateway has a Providers page ([#502](https://github.com/nitpick-oss/nitpick/issues/502)) ([f30e82c](https://github.com/nitpick-oss/nitpick/commit/f30e82cd2123d26182dc40d551175aa390593f0b))

## [3.6.0](https://github.com/nitpick-oss/nitpick/compare/v3.5.1...v3.6.0) (2026-12-09)


### Features

* **gateway:** enforce budgets, raises and the spend ledger ([#497](https://github.com/nitpick-oss/nitpick/issues/497)) ([e3c932f](https://github.com/nitpick-oss/nitpick/commit/e3c932f9fa09956a553c05fe4e037ab8fc091223))
* **gateway:** record providers, models and prices ([#496](https://github.com/nitpick-oss/nitpick/issues/496)) ([d6da43a](https://github.com/nitpick-oss/nitpick/commit/d6da43a1d8ec36fd11df34b61b48ce4a0a412cab))
* **gateway:** seal provider keys under a master key ([#495](https://github.com/nitpick-oss/nitpick/issues/495)) ([64d924b](https://github.com/nitpick-oss/nitpick/commit/64d924ba5b894f3645eef88eb9b31727d382d8f3))
* **gateway:** serve chat completions and embeddings ([#498](https://github.com/nitpick-oss/nitpick/issues/498)) ([6c5aa0b](https://github.com/nitpick-oss/nitpick/commit/6c5aa0b336fbba7a7fcd4f4be6b94015aa9ba9a1))
* **llm:** route requests through the server ([#499](https://github.com/nitpick-oss/nitpick/issues/499)) ([7507ac9](https://github.com/nitpick-oss/nitpick/commit/7507ac9ef20a04cf961f19c2d8c80e4dd3418465))
* **ui:** manage providers, prices, budgets and requests ([#500](https://github.com/nitpick-oss/nitpick/issues/500)) ([8f62dad](https://github.com/nitpick-oss/nitpick/commit/8f62dad6b6a990ff64f73ceb4259e553b327b5f1))


### Fixes

* **ui:** drop the subtitle under the findings chart ([#494](https://github.com/nitpick-oss/nitpick/issues/494)) ([f8f9bca](https://github.com/nitpick-oss/nitpick/commit/f8f9bcaeea6728c7f4a5afa53a3cd80365ad67ea))
* **ui:** drop the subtitle under the lines reviewed chart ([#492](https://github.com/nitpick-oss/nitpick/issues/492)) ([a04c382](https://github.com/nitpick-oss/nitpick/commit/a04c3823b50ad563629886fdb429677a7b0e67c9))

## [3.5.1](https://github.com/nitpick-oss/nitpick/compare/v3.5.0...v3.5.1) (2026-12-07)


### Fixes

* **ui:** draw the usage charts in a color that shows on a dark card ([#479](https://github.com/nitpick-oss/nitpick/issues/479)) ([3697da0](https://github.com/nitpick-oss/nitpick/commit/3697da056858b2bd3a2b7b65c34563fff5ee4696))


### Documentation

* **notary:** say which subject a repository's identity rule must match ([#478](https://github.com/nitpick-oss/nitpick/issues/478)) ([e1abc16](https://github.com/nitpick-oss/nitpick/commit/e1abc16efd79f26eb0e0847beaf574058b151196))

## [3.5.0](https://github.com/nitpick-oss/nitpick/compare/v3.4.0...v3.5.0) (2026-12-06)


### Features

* **action:** add notary, insights and observability inputs ([#475](https://github.com/nitpick-oss/nitpick/issues/475)) ([fb3f3cb](https://github.com/nitpick-oss/nitpick/commit/fb3f3cb1ed7cca9ba76f80b23d9e410c2fbaf669))
* **login:** sign a command line in to a nitpick server ([#476](https://github.com/nitpick-oss/nitpick/issues/476)) ([5d0d27d](https://github.com/nitpick-oss/nitpick/commit/5d0d27daefb24f3909c785cd814fb89ddc69dc81))
* **telemetry:** export review traces to OpenTelemetry and Langfuse ([#473](https://github.com/nitpick-oss/nitpick/issues/473)) ([fc47bb1](https://github.com/nitpick-oss/nitpick/commit/fc47bb1ce83aab6d6009033d812e7e7aaa4451c0))

## [3.4.0](https://github.com/nitpick-oss/nitpick/compare/v3.3.0...v3.4.0) (2026-12-04)


### Features

* **autofix:** let a repository fix a partly checked finding ([#321](https://github.com/nitpick-oss/nitpick/issues/321)) ([#459](https://github.com/nitpick-oss/nitpick/issues/459)) ([5923dac](https://github.com/nitpick-oss/nitpick/commit/5923dacb08afaeddae579a210e71f5675bc1471a))
* **fix:** tell the fix model a finding can be wrong ([#427](https://github.com/nitpick-oss/nitpick/issues/427)) ([dc52f31](https://github.com/nitpick-oss/nitpick/commit/dc52f31730291a2b880a16fef0ba3b80501eca54))
* **insights:** count findings by category and show them ([#421](https://github.com/nitpick-oss/nitpick/issues/421)) ([a7e14ca](https://github.com/nitpick-oss/nitpick/commit/a7e14ca98b689ce6186c33471c9b6c1886259acc))
* **insights:** keep lines and files read per review and show them ([#419](https://github.com/nitpick-oss/nitpick/issues/419)) ([1dd7262](https://github.com/nitpick-oss/nitpick/commit/1dd7262548926eca0d9848c2b131bc3a0a943a07))
* **insights:** keep tokens and duration per review and show them ([#414](https://github.com/nitpick-oss/nitpick/issues/414)) ([d8de98a](https://github.com/nitpick-oss/nitpick/commit/d8de98a3e84108b9116bf479d8aa192bf802169e))
* **insights:** keep what a review dropped, and serve it by page ([#353](https://github.com/nitpick-oss/nitpick/issues/353)) ([5c00f80](https://github.com/nitpick-oss/nitpick/commit/5c00f8044aa11a0bb0f1acfce136afc9eaaf478e)), closes [#290](https://github.com/nitpick-oss/nitpick/issues/290)
* **insights:** page, filter, search and sort one review's findings ([#380](https://github.com/nitpick-oss/nitpick/issues/380)) ([ede6d4e](https://github.com/nitpick-oss/nitpick/commit/ede6d4e8f2e23d5b903f35e769cb3340bbb3ebcf))
* **insights:** report the learnings a run held and list them per repo ([#422](https://github.com/nitpick-oss/nitpick/issues/422)) ([506b2b6](https://github.com/nitpick-oss/nitpick/commit/506b2b6b0a62e34b346b500486740bba8c93fc0a))
* **insights:** store why a review did not finish and show it ([#406](https://github.com/nitpick-oss/nitpick/issues/406)) ([b2fb2d3](https://github.com/nitpick-oss/nitpick/commit/b2fb2d35921643665fcf4776fdd888b6dd813818))
* **learn:** check a repository's default branch rules before accepting ([#437](https://github.com/nitpick-oss/nitpick/issues/437)) ([c138c3d](https://github.com/nitpick-oss/nitpick/commit/c138c3d3b662a3042be1ba58d4f553e88d45278c))
* **learnings:** carry a draft in a comment and refuse an edited one ([#372](https://github.com/nitpick-oss/nitpick/issues/372)) ([73999c6](https://github.com/nitpick-oss/nitpick/commit/73999c6242668cf00d3ad921c3a8b9f265bbe6c2)), closes [#367](https://github.com/nitpick-oss/nitpick/issues/367)
* **learnings:** draft an entry from a reply with scope forced in code ([#369](https://github.com/nitpick-oss/nitpick/issues/369)) ([91fd9cd](https://github.com/nitpick-oss/nitpick/commit/91fd9cd3cae41195aaad788d6e8727518b89ccba)), closes [#367](https://github.com/nitpick-oss/nitpick/issues/367)
* **learn:** list a manifest's entries and say what is learned without a person ([#377](https://github.com/nitpick-oss/nitpick/issues/377)) ([b027a04](https://github.com/nitpick-oss/nitpick/commit/b027a048c7d609f35b3885478348b6959bcbe8bf))
* **learn:** read what people did on findings after merge ([#387](https://github.com/nitpick-oss/nitpick/issues/387)) ([#389](https://github.com/nitpick-oss/nitpick/issues/389)) ([f6f8e4d](https://github.com/nitpick-oss/nitpick/commit/f6f8e4d31548a9b0bd1a442246bb633873e3b0fe))
* **learn:** refuse accept when the default branch needs no review ([#435](https://github.com/nitpick-oss/nitpick/issues/435)) ([e670eac](https://github.com/nitpick-oss/nitpick/commit/e670eac9474c2464a0a46da99feb0eff5381933a))
* **llm:** log how long a retried request took in all ([#426](https://github.com/nitpick-oss/nitpick/issues/426)) ([717850e](https://github.com/nitpick-oss/nitpick/commit/717850eec07dff993b271d84c37a69ba6f0725b1))
* **overview:** group the findings chart by week or month ([#405](https://github.com/nitpick-oss/nitpick/issues/405)) ([feccad0](https://github.com/nitpick-oss/nitpick/commit/feccad0c10338f90385543c83e781cbd20476ac9))
* **overview:** split findings per day by severity in the chart ([#383](https://github.com/nitpick-oss/nitpick/issues/383)) ([01dbbbc](https://github.com/nitpick-oss/nitpick/commit/01dbbbc6b03bab3788fbdcfbcece311f00374dc1))
* **respond:** accept a drafted learning as a draft pull request that adds it ([#375](https://github.com/nitpick-oss/nitpick/issues/375)) ([95180a6](https://github.com/nitpick-oss/nitpick/commit/95180a6ef12526ddc1ad017ed860178c7f76700a))
* **respond:** draft a learning from a reply, off unless the operator enables it ([#371](https://github.com/nitpick-oss/nitpick/issues/371)) ([eaa6c35](https://github.com/nitpick-oss/nitpick/commit/eaa6c3529e12ac4b338bcf38b1885f0c6bf67b65)), closes [#367](https://github.com/nitpick-oss/nitpick/issues/367)
* **respond:** tell a person whose accept the answer cap dropped ([#379](https://github.com/nitpick-oss/nitpick/issues/379)) ([f5cf4b1](https://github.com/nitpick-oss/nitpick/commit/f5cf4b15d756f0fcae4cb457de1b329e3800546b))
* **review:** add one fix prompt covering every finding in a review ([#450](https://github.com/nitpick-oss/nitpick/issues/450)) ([dc52a6b](https://github.com/nitpick-oss/nitpick/commit/dc52a6b02970550c165316ad88b27b56beb9cca9))
* **review:** check a finding on a widely called function against part of its evidence ([#345](https://github.com/nitpick-oss/nitpick/issues/345)) ([758cbb0](https://github.com/nitpick-oss/nitpick/commit/758cbb0e6b77181f7501ddee804fe04ef2e3addd)), closes [#321](https://github.com/nitpick-oss/nitpick/issues/321)
* **review:** group the finding index by severity with counts ([#438](https://github.com/nitpick-oss/nitpick/issues/438)) ([8f2ef44](https://github.com/nitpick-oss/nitpick/commit/8f2ef448d0cfc2cefa7db6bfff7db8e1aa2830ea))
* **review:** list off-diff findings in the finding index ([#453](https://github.com/nitpick-oss/nitpick/issues/453)) ([4630e64](https://github.com/nitpick-oss/nitpick/commit/4630e6424286ceafc0992f010ec40e1404f9bd60))
* **review:** measure fencing the main review diff behind a switch ([#462](https://github.com/nitpick-oss/nitpick/issues/462)) ([daf17e2](https://github.com/nitpick-oss/nitpick/commit/daf17e255451c06fb0596b42be60bdbec7742826))
* **review:** say in the summary when expert answers were unusable ([#366](https://github.com/nitpick-oss/nitpick/issues/366)) ([2ed7f72](https://github.com/nitpick-oss/nitpick/commit/2ed7f725ebcee27e0c4b35c6c22eeccfeb8a997f))
* **review:** say when findings were put to no expert ([#408](https://github.com/nitpick-oss/nitpick/issues/408)) ([8cd4c0a](https://github.com/nitpick-oss/nitpick/commit/8cd4c0a5a7759c9c5520838af20fec63a7579512)), closes [#403](https://github.com/nitpick-oss/nitpick/issues/403)
* **review:** say whether an unpublished claim came from stored progress ([#392](https://github.com/nitpick-oss/nitpick/issues/392)) ([c34a450](https://github.com/nitpick-oss/nitpick/commit/c34a45007be90ad337ee6f7f1398ebf41535df12))
* **ui:** add a mock hub for working on the UI without a server ([#325](https://github.com/nitpick-oss/nitpick/issues/325)) ([d1c5979](https://github.com/nitpick-oss/nitpick/commit/d1c5979e878a8115122bb87e67cf5f1b2e885871)), closes [#290](https://github.com/nitpick-oss/nitpick/issues/290)
* **ui:** add a pager above and below every table ([#317](https://github.com/nitpick-oss/nitpick/issues/317)) ([b253114](https://github.com/nitpick-oss/nitpick/commit/b2531145446686ce768c4e231f83bbd8257e9a7b)), closes [#316](https://github.com/nitpick-oss/nitpick/issues/316)
* **ui:** chart the reviews of each period on the overview ([#420](https://github.com/nitpick-oss/nitpick/issues/420)) ([2e565b6](https://github.com/nitpick-oss/nitpick/commit/2e565b6f56bf56427d35bc1bca496d651ff371d8))
* **ui:** list each repository's learnings and show their entries ([#424](https://github.com/nitpick-oss/nitpick/issues/424)) ([9dce6f2](https://github.com/nitpick-oss/nitpick/commit/9dce6f2f18d283ffd9aa83800d6c8164244bc8d9))
* **ui:** list the server's settings read-only for an administrator ([#430](https://github.com/nitpick-oss/nitpick/issues/430)) ([f0deec9](https://github.com/nitpick-oss/nitpick/commit/f0deec9c1d1303ae92b64cff47bceb786f702152))
* **ui:** open a review's pull request from the hub ([#354](https://github.com/nitpick-oss/nitpick/issues/354)) ([3009ac8](https://github.com/nitpick-oss/nitpick/commit/3009ac8a2fd4c1ccaca3d220453238becabf3c2c)), closes [#290](https://github.com/nitpick-oss/nitpick/issues/290)
* **vcs:** propose one change to the learnings manifest as a draft pull request ([#373](https://github.com/nitpick-oss/nitpick/issues/373)) ([05e83ff](https://github.com/nitpick-oss/nitpick/commit/05e83ffb9058f32fef946253ef73f5cb3565f6d2))


### Fixes

* **autofix:** keep a suggestion's indentation and refuse an unformatted Go file ([#326](https://github.com/nitpick-oss/nitpick/issues/326)) ([639a68a](https://github.com/nitpick-oss/nitpick/commit/639a68aa089c9d5388bffa77ed351a5ff53a6f91))
* **ci:** pass the App credentials to the action as inputs ([#322](https://github.com/nitpick-oss/nitpick/issues/322)) ([54085f4](https://github.com/nitpick-oss/nitpick/commit/54085f467c294a49742f8daade4fffef703c1369))
* **ci:** read the aside file before the new binary removes it ([#433](https://github.com/nitpick-oss/nitpick/issues/433)) ([71c67d8](https://github.com/nitpick-oss/nitpick/commit/71c67d82e8ef0e0c377776916f30e5f315a61c1b))
* **deploy:** restart server pods when the generated database password changes ([#384](https://github.com/nitpick-oss/nitpick/issues/384)) ([7ab5449](https://github.com/nitpick-oss/nitpick/commit/7ab54492878ddaded9c536d832bb65dd49ae020d))
* **linters:** name a lintable file git marks binary in the uncovered list ([#457](https://github.com/nitpick-oss/nitpick/issues/457)) ([576c02c](https://github.com/nitpick-oss/nitpick/commit/576c02c8ece9d61e99a0fe9d13561271b711d4c6))
* **llm:** retry a tool call the model refused for turning reasoning off ([#357](https://github.com/nitpick-oss/nitpick/issues/357)) ([4c788f3](https://github.com/nitpick-oss/nitpick/commit/4c788f36b21cddfab393916a03f32a74eef4df51)), closes [#274](https://github.com/nitpick-oss/nitpick/issues/274)
* **md:** escape once per context with one set of helpers ([#365](https://github.com/nitpick-oss/nitpick/issues/365)) ([fd4fd85](https://github.com/nitpick-oss/nitpick/commit/fd4fd8555c9e5c0d17544263c856fb930f32a8a5))
* **practices:** report a lintable file marked binary as an analyzer gap ([#455](https://github.com/nitpick-oss/nitpick/issues/455)) ([cf9741c](https://github.com/nitpick-oss/nitpick/commit/cf9741c820c8cd6fe52b979d3d14516b92f6375b))
* **respond:** stop a model-calling comment when the answer count fails ([#381](https://github.com/nitpick-oss/nitpick/issues/381)) ([#399](https://github.com/nitpick-oss/nitpick/issues/399)) ([3633bcc](https://github.com/nitpick-oss/nitpick/commit/3633bcc3816a7e67bde04e4b8acfc7b03d66e22d))
* **review:** bound every notice the summary keeps whole ([#364](https://github.com/nitpick-oss/nitpick/issues/364)) ([773f3cf](https://github.com/nitpick-oss/nitpick/commit/773f3cff307f17a57bf142ff58659354f778cf6c))
* **review:** bound the skip lists so the practices block survives the body limit ([#346](https://github.com/nitpick-oss/nitpick/issues/346)) ([e884e6c](https://github.com/nitpick-oss/nitpick/commit/e884e6cf639d05c57751ad6f20b7b46f27446c97)), closes [#339](https://github.com/nitpick-oss/nitpick/issues/339)
* **review:** check the Go of the whole change on an incremental review ([#360](https://github.com/nitpick-oss/nitpick/issues/360)) ([3353bdd](https://github.com/nitpick-oss/nitpick/commit/3353bdd74e582a4c0461e3d5eea4d3345e0121b1)), closes [#358](https://github.com/nitpick-oss/nitpick/issues/358)
* **review:** count only unread skips against analyzer coverage ([#423](https://github.com/nitpick-oss/nitpick/issues/423)) ([9d62b1b](https://github.com/nitpick-oss/nitpick/commit/9d62b1bb01a83c25634b2f5fd27f432272b69122))
* **review:** do not fail the review over evidence too large for an expert ([#334](https://github.com/nitpick-oss/nitpick/issues/334)) ([5fa47ab](https://github.com/nitpick-oss/nitpick/commit/5fa47abbb6b29e9a656ac0afc5dd8a301ca6d0de)), closes [#321](https://github.com/nitpick-oss/nitpick/issues/321)
* **review:** do not fail the review over one expert answer it cannot use ([#355](https://github.com/nitpick-oss/nitpick/issues/355)) ([0e85df7](https://github.com/nitpick-oss/nitpick/commit/0e85df7d668e14531b35da1cd9f9c022009db44d)), closes [#314](https://github.com/nitpick-oss/nitpick/issues/314)
* **review:** do not offer a Go suggestion gofmt would rewrite as one click ([#348](https://github.com/nitpick-oss/nitpick/issues/348)) ([8fe429c](https://github.com/nitpick-oss/nitpick/commit/8fe429ca1d08894ef00da8fab066f10fdcd89914)), closes [#327](https://github.com/nitpick-oss/nitpick/issues/327)
* **review:** do not run queued work for a run that was already cancelled ([#351](https://github.com/nitpick-oss/nitpick/issues/351)) ([fdc0a8d](https://github.com/nitpick-oss/nitpick/commit/fdc0a8da010f0e787134fdb844239cea95d7379a)), closes [#342](https://github.com/nitpick-oss/nitpick/issues/342)
* **review:** do not validate a finding after its run was cancelled ([#343](https://github.com/nitpick-oss/nitpick/issues/343)) ([9a7aba0](https://github.com/nitpick-oss/nitpick/commit/9a7aba07c6a16d3fdda7f98ff34fe05d91794e80)), closes [#335](https://github.com/nitpick-oss/nitpick/issues/335)
* **review:** fence the diff the router reads and say it is data ([#445](https://github.com/nitpick-oss/nitpick/issues/445)) ([bd1ca75](https://github.com/nitpick-oss/nitpick/commit/bd1ca752fc0af2dda50f96d40f6e3bd33b53657d))
* **review:** fence the findings and diff the deep critique grades ([#446](https://github.com/nitpick-oss/nitpick/issues/446)) ([5b4efec](https://github.com/nitpick-oss/nitpick/commit/5b4efec8db677c4cdf4c2b37a1668f060430e1a1))
* **review:** fence the findings list the triage model reads ([#448](https://github.com/nitpick-oss/nitpick/issues/448)) ([3ca2e9f](https://github.com/nitpick-oss/nitpick/commit/3ca2e9f38ca0e1e5a11ca8780d2aa14c25bcd2ce))
* **review:** fence the findings the residual approval judge reads ([#440](https://github.com/nitpick-oss/nitpick/issues/440)) ([78f6416](https://github.com/nitpick-oss/nitpick/commit/78f64164e5ffe1c87ca70b8705e0f3c4adc8b4d7))
* **review:** flatten the class in both fix prompts and say where they stop ([#452](https://github.com/nitpick-oss/nitpick/issues/452)) ([24e4bd9](https://github.com/nitpick-oss/nitpick/commit/24e4bd9837b050ffee45019fb3f677d3f07957ca))
* **review:** flatten the path and severity in the validation request ([#444](https://github.com/nitpick-oss/nitpick/issues/444)) ([859e7b0](https://github.com/nitpick-oss/nitpick/commit/859e7b078d5fbb0d462c6215f694de3db40729f9))
* **review:** flatten the path in the per-finding fix prompt ([#451](https://github.com/nitpick-oss/nitpick/issues/451)) ([019064f](https://github.com/nitpick-oss/nitpick/commit/019064fa49c811ee0010fa2ecbcbf08531fed240))
* **review:** keep the practices block inside the summary size the forge keeps ([#349](https://github.com/nitpick-oss/nitpick/issues/349)) ([1e719d5](https://github.com/nitpick-oss/nitpick/commit/1e719d5df202d1e42a3faed08e3dad5c10a4951e)), closes [#347](https://github.com/nitpick-oss/nitpick/issues/347)
* **review:** log the findings that fail the practices gate ([#340](https://github.com/nitpick-oss/nitpick/issues/340)) ([25081ca](https://github.com/nitpick-oss/nitpick/commit/25081cac33165330c1c119f10166d33bcdfe1f41)), closes [#311](https://github.com/nitpick-oss/nitpick/issues/311)
* **review:** name the cause when a run errors with no failed stage ([#412](https://github.com/nitpick-oss/nitpick/issues/412)) ([e071821](https://github.com/nitpick-oss/nitpick/commit/e071821768b930b0a1c91ca977eaa105199417d3))
* **review:** name what made a review incomplete in the log ([#397](https://github.com/nitpick-oss/nitpick/issues/397)) ([5d1970d](https://github.com/nitpick-oss/nitpick/commit/5d1970d46c88d395e185ebd96fa9c72897136862))
* **review:** publish a suggestion with the indentation of the lines it replaces ([#336](https://github.com/nitpick-oss/nitpick/issues/336)) ([72236bf](https://github.com/nitpick-oss/nitpick/commit/72236bfd46c15b414c5462c432846d1efa15cc3f)), closes [#327](https://github.com/nitpick-oss/nitpick/issues/327)
* **review:** say in both fix prompts where the finding text came from ([#458](https://github.com/nitpick-oss/nitpick/issues/458)) ([9f9c5e0](https://github.com/nitpick-oss/nitpick/commit/9f9c5e0a6480befd10ba2f6bd81f5935c2c6c0f0))
* **review:** stop every semaphore wait from granting a finished request ([#359](https://github.com/nitpick-oss/nitpick/issues/359)) ([73da030](https://github.com/nitpick-oss/nitpick/commit/73da030007ea5a10751fbcfa8a76afe8d8f075b8))
* **ui:** link the unfinished-reviews banner with an icon, not 'See them' ([#396](https://github.com/nitpick-oss/nitpick/issues/396)) ([4aeb2b4](https://github.com/nitpick-oss/nitpick/commit/4aeb2b490f8adde39832b4fada795183cccb8f06)), closes [#395](https://github.com/nitpick-oss/nitpick/issues/395)
* **ui:** say what to do first on the empty notary page ([#393](https://github.com/nitpick-oss/nitpick/issues/393)) ([#400](https://github.com/nitpick-oss/nitpick/issues/400)) ([2facada](https://github.com/nitpick-oss/nitpick/commit/2facada4a6e8f797ee48ed97d22a820961e49ad2))


### Documentation

* **findings:** measure a 100-file review on deepseek after the retry ([#425](https://github.com/nitpick-oss/nitpick/issues/425)) ([169e538](https://github.com/nitpick-oss/nitpick/commit/169e538f6b069dd26ee547c781c2b737a874ae99))
* **findings:** measure recall when the first call is cut at the cap ([#431](https://github.com/nitpick-oss/nitpick/issues/431)) ([3df4095](https://github.com/nitpick-oss/nitpick/commit/3df409592ae030fdeabd1b269f393b7e598165e2))
* **findings:** measure whether the output cap cuts off expert checks ([#398](https://github.com/nitpick-oss/nitpick/issues/398)) ([f8e2d21](https://github.com/nitpick-oss/nitpick/commit/f8e2d218194327369f621763e3ab6835a31a9247))
* **findings:** measure why a review's expert stage had no answers ([#411](https://github.com/nitpick-oss/nitpick/issues/411)) ([5d932e0](https://github.com/nitpick-oss/nitpick/commit/5d932e04fa7a928aa4f5b0ba15a7fce15b2a72e1)), closes [#409](https://github.com/nitpick-oss/nitpick/issues/409)
* **findings:** record a second model on the hide study ([#391](https://github.com/nitpick-oss/nitpick/issues/391)) ([9777be8](https://github.com/nitpick-oss/nitpick/commit/9777be8ef61c00516b03a3363581e71ce7ed8e4b))
* **findings:** rerun the description channel at 52 runs ([#466](https://github.com/nitpick-oss/nitpick/issues/466)) ([3febcc2](https://github.com/nitpick-oss/nitpick/commit/3febcc223976fc94fc4ba624812faa16aa12918c))
* **review:** state that an author may skip and how to turn it off ([#441](https://github.com/nitpick-oss/nitpick/issues/441)) ([e95cb1a](https://github.com/nitpick-oss/nitpick/commit/e95cb1adbb13e25945e417087c4c20652cb9d2e1))
* rewrite the database sections in short sentences ([#284](https://github.com/nitpick-oss/nitpick/issues/284)) ([c58fa62](https://github.com/nitpick-oss/nitpick/commit/c58fa62eda23e510842ce39c7868fe549642ded2))
* say what the notary does in plain sentences ([#283](https://github.com/nitpick-oss/nitpick/issues/283)) ([3ccd6ef](https://github.com/nitpick-oss/nitpick/commit/3ccd6ef7d0b90067e8dfa24be1e73bf21ca160a8))
* **trust-model:** record that the main review diff is not fenced and why ([#447](https://github.com/nitpick-oss/nitpick/issues/447)) ([57453bc](https://github.com/nitpick-oss/nitpick/commit/57453bcf5e4687e48fb383bcf3cb55788cbab012))
* **trust-model:** record what a live run of learning from replies showed ([#434](https://github.com/nitpick-oss/nitpick/issues/434)) ([c038bdd](https://github.com/nitpick-oss/nitpick/commit/c038bddcb5a081387100516660a92c0834f20812))
* **trust-model:** say why instructions are not in an untrusted marker ([#449](https://github.com/nitpick-oss/nitpick/issues/449)) ([57a0425](https://github.com/nitpick-oss/nitpick/commit/57a042573db33ee514c2e6fa878ccdd176e6b3d0))
* **trust-model:** state the model risk for a merged change, not a pull request ([#385](https://github.com/nitpick-oss/nitpick/issues/385)) ([679e4b7](https://github.com/nitpick-oss/nitpick/commit/679e4b7b5aa4dcd9a82e5c41da6aa0c27765d5c0))
* **trust:** record the one caller of prompt.Options.Repository ([#461](https://github.com/nitpick-oss/nitpick/issues/461)) ([1b9ab38](https://github.com/nitpick-oss/nitpick/commit/1b9ab38e4c8c057ad4d5e8f7376b3d57d8b072fd))
* **ui:** say what a record is when the Records page is empty ([#376](https://github.com/nitpick-oss/nitpick/issues/376)) ([2b2f8a3](https://github.com/nitpick-oss/nitpick/commit/2b2f8a31efd9217c97b190380de8e75a158b3ade))

## [3.3.0](https://github.com/nitpick-oss/nitpick/compare/v3.2.0...v3.3.0) (2026-12-01)


### ⚠ BREAKING CHANGES

* **server:** MariaDB and MySQL 5.7 are refused at start. A MySQL table that role bindings or SCIM use, and that compares strings without regard to case, stops the server until it is converted or -allow-inexact-tables is passed.

### Features

* **fix:** fix published findings automatically, with checks and write guards ([#287](https://github.com/nitpick-oss/nitpick/issues/287)) ([f5832cc](https://github.com/nitpick-oss/nitpick/commit/f5832cc474f1120e2eae4d0c9a455900ec8ae2fd)), closes [#294](https://github.com/nitpick-oss/nitpick/issues/294) [#285](https://github.com/nitpick-oss/nitpick/issues/285)
* **review:** sticky summary, finding index and severity badges ([#297](https://github.com/nitpick-oss/nitpick/issues/297)) ([08105be](https://github.com/nitpick-oss/nitpick/commit/08105bed61d6c8e6b339f295381f8632add0c922)), closes [#290](https://github.com/nitpick-oss/nitpick/issues/290)
* **server:** add OAuth 2.0, SCIM 2.0 and role-based access control ([#286](https://github.com/nitpick-oss/nitpick/issues/286)) ([f96f252](https://github.com/nitpick-oss/nitpick/commit/f96f2529414f96216bc51b61516e076d95550e44))
* **server:** let an administrator make machine tokens from the UI ([#316](https://github.com/nitpick-oss/nitpick/issues/316)) ([d0f9750](https://github.com/nitpick-oss/nitpick/commit/d0f9750dae36341070a80b79d3486d009d807ce4))


### Fixes

* **autofix:** let a test name a fixture secret when a call builds it ([#312](https://github.com/nitpick-oss/nitpick/issues/312)) ([fb55f03](https://github.com/nitpick-oss/nitpick/commit/fb55f03c430a9a1212de48a18b16221047254c6a)), closes [#294](https://github.com/nitpick-oss/nitpick/issues/294)
* **autofix:** treat a check the sandbox could not start as not run ([#313](https://github.com/nitpick-oss/nitpick/issues/313)) ([f564606](https://github.com/nitpick-oss/nitpick/commit/f56460644d6a9b218651a5b0f99634a96ab0b9c5))


### Documentation

* compare fast-review, review and deep-review with percentages ([#288](https://github.com/nitpick-oss/nitpick/issues/288)) ([2907cbc](https://github.com/nitpick-oss/nitpick/commit/2907cbc29c4ec28b875b9c08787aac5273cbc88c))
* **comparison:** say learnings are opt-in and list what a comment carries ([#309](https://github.com/nitpick-oss/nitpick/issues/309)) ([c1fe1fd](https://github.com/nitpick-oss/nitpick/commit/c1fe1fd333ddb41bd8763614f463d08882bcaddf))

## [3.2.0](https://github.com/nitpick-oss/nitpick/compare/v3.1.0...v3.2.0) (2026-11-30)


### Features

* **server:** run from the file plus the settings in the database ([#299](https://github.com/nitpick-oss/nitpick/issues/299)) ([9dce141](https://github.com/nitpick-oss/nitpick/commit/9dce141ff58e64c40388200ac32893e24fc1fdac))

## [3.1.0](https://github.com/nitpick-oss/nitpick/compare/v3.0.0...v3.1.0) (2026-11-30)


### Features

* **server:** store settings in the database, the file overriding ([#298](https://github.com/nitpick-oss/nitpick/issues/298)) ([c1572e3](https://github.com/nitpick-oss/nitpick/commit/c1572e35428f933769960eda2e292ec42ceee95f))
* **ui:** use the nitpick logo for the tab icon, sidebar and sign-in ([#296](https://github.com/nitpick-oss/nitpick/issues/296)) ([3b990ea](https://github.com/nitpick-oss/nitpick/commit/3b990ead72680608c3770b8ee12daed2f6ae6c6c))


### Fixes

* **release:** keep the checkout credentials from overriding the App token ([#281](https://github.com/nitpick-oss/nitpick/issues/281)) ([cf81fa4](https://github.com/nitpick-oss/nitpick/commit/cf81fa43b34b82e580c7c73ff4ef7a2a41440d3a))
* **release:** move the major tag with the App token ([#279](https://github.com/nitpick-oss/nitpick/issues/279)) ([20bf399](https://github.com/nitpick-oss/nitpick/commit/20bf399d5466fa734cc67f104f3025721563f7a8))

## [3.0.0](https://github.com/nitpick-oss/nitpick/compare/v2.10.0...v3.0.0) (2026-11-28)


### ⚠ BREAKING CHANGES

* **server:** the server does not start without a database. Give it -database-url or NITPICK_DATABASE_URL (postgres:// or mysql://). The -data flag and the file stores are removed, and the container image no longer has a /data volume. Copy an existing data directory in once with nitpick-server import -data-dir DIR. Sessions are not copied, so everyone signs in again. The Helm chart drops persistence.* for database.* and externalDatabase.*. See docs/notary.md and docs/server.md.
* **server:** nitpick-server replaces the nitpick-notary command. The flags, NITPICK_NOTARY_TOKENS and the routes are unchanged, but the data directory is not: records live in a database and need -database-url. The container image and the helm chart are renamed to nitpick-server; the old tags stay on the registry and get no new versions. See docs/notary.md for the migration.

### Features

* **insights:** add the insights hub, hotspot tracking and an MCP endpoint ([#261](https://github.com/nitpick-oss/nitpick/issues/261)) ([873dd0c](https://github.com/nitpick-oss/nitpick/commit/873dd0c2e95a535cc4e0d9a073ebd5f02afdfc97)), closes [#260](https://github.com/nitpick-oss/nitpick/issues/260)
* **install:** host install scripts on GitHub Pages ([#252](https://github.com/nitpick-oss/nitpick/issues/252)) ([4070bc6](https://github.com/nitpick-oss/nitpick/commit/4070bc6381f948e2ef9624ca5339abbdd96d4337))
* **respond:** add /nitpick as a trigger beside the mention ([#256](https://github.com/nitpick-oss/nitpick/issues/256)) ([fff16bb](https://github.com/nitpick-oss/nitpick/commit/fff16bb3a68896c33946474cbb3821b5d31c70c4)), closes [#241](https://github.com/nitpick-oss/nitpick/issues/241)
* **respond:** make [@nitpick-review](https://github.com/nitpick-review) the default mention ([2329fc5](https://github.com/nitpick-oss/nitpick/commit/2329fc5ce045c0641145cf2e7afe0e1a056fa9c4))
* **review:** cap design tasks by rank and say which were left out ([#273](https://github.com/nitpick-oss/nitpick/issues/273)) ([b7bd770](https://github.com/nitpick-oss/nitpick/commit/b7bd770d53ad8d814f0bfbd5b08d6036b292c32a)), closes [#272](https://github.com/nitpick-oss/nitpick/issues/272)
* **server:** add nitpick-server, a component host with the hub UI and sign-in ([#258](https://github.com/nitpick-oss/nitpick/issues/258)) ([f49be1a](https://github.com/nitpick-oss/nitpick/commit/f49be1ae3a711f9c864f8249db31f8d61efd02ec))
* **server:** keep all state in Postgres or MySQL and run replicas ([#277](https://github.com/nitpick-oss/nitpick/issues/277)) ([22502d2](https://github.com/nitpick-oss/nitpick/commit/22502d2819e800411398b7ccd603e0f561d7d31c))
* **server:** rebuild the hub UI on React, Tailwind and shadcn/ui ([#264](https://github.com/nitpick-oss/nitpick/issues/264)) ([7f10680](https://github.com/nitpick-oss/nitpick/commit/7f106804ecff463c668eee2f652c3eb821e99e71)), closes [#263](https://github.com/nitpick-oss/nitpick/issues/263)
* **upgrade:** add nitpick upgrade, verified against checksums and Sigstore ([#257](https://github.com/nitpick-oss/nitpick/issues/257)) ([6e62b20](https://github.com/nitpick-oss/nitpick/commit/6e62b20fbd7acd20a0abbc28b631f11893b0507e)), closes [#246](https://github.com/nitpick-oss/nitpick/issues/246)


### Fixes

* **llm:** retry a must-reason model at low effort with a larger cap ([#254](https://github.com/nitpick-oss/nitpick/issues/254)) ([f764af0](https://github.com/nitpick-oss/nitpick/commit/f764af0b3b7c376888c9f10c99e44275dfee929d))
* **server:** keep the SAML cookie and harden sign-in and upgrade ([#262](https://github.com/nitpick-oss/nitpick/issues/262)) ([9c2d5f5](https://github.com/nitpick-oss/nitpick/commit/9c2d5f541c8d8c8404b41851ead38f7efac96033)), closes [#259](https://github.com/nitpick-oss/nitpick/issues/259)

## [2.10.0](https://github.com/nitpick-oss/nitpick/compare/v2.9.0...v2.10.0) (2026-11-26)


### Features

* **notary:** add a container image, compose file and helm chart ([#243](https://github.com/nitpick-oss/nitpick/issues/243)) ([ae07e9f](https://github.com/nitpick-oss/nitpick/commit/ae07e9ff06f4447847c6efeff1e47097d5072d18))
* **notary:** add the review record store and its server ([#237](https://github.com/nitpick-oss/nitpick/issues/237)) ([765e711](https://github.com/nitpick-oss/nitpick/commit/765e711e45ffb70f1d44b9545f9c308c73ad8b13))
* **notary:** record, replay and resume reviews through the notary ([#239](https://github.com/nitpick-oss/nitpick/issues/239)) ([baaee64](https://github.com/nitpick-oss/nitpick/commit/baaee643687799f30c75cb559dd06e5f183d238f))


### Fixes

* **notary:** stop release-please managing the chart, use a dev version ([#249](https://github.com/nitpick-oss/nitpick/issues/249)) ([a554fb4](https://github.com/nitpick-oss/nitpick/commit/a554fb4feca4fd944f72a3446f9616dfd8db4732))
* **review:** judge the whole change when design-boundaries is unavailable ([#236](https://github.com/nitpick-oss/nitpick/issues/236)) ([29d686d](https://github.com/nitpick-oss/nitpick/commit/29d686d6a596bb2b1d497fdef32d40a04c4d99cc)), closes [#235](https://github.com/nitpick-oss/nitpick/issues/235)

## [2.9.0](https://github.com/nitpick-oss/nitpick/compare/v2.8.0...v2.9.0) (2026-11-25)


### Features

* **deep:** default to Mira's adapted prompts, prompts: nitpick restores the old ones ([108d1ec](https://github.com/nitpick-oss/nitpick/commit/108d1eca27e3300f16fa6934a686edc0834edd07))
* **review:** add review.votes, off by default ([108d1ec](https://github.com/nitpick-oss/nitpick/commit/108d1eca27e3300f16fa6934a686edc0834edd07))
* **review:** read pull requests whole and critique findings by default, a cost and time change and not a measured quality gain, engineering profile excluded ([108d1ec](https://github.com/nitpick-oss/nitpick/commit/108d1eca27e3300f16fa6934a686edc0834edd07))


### Fixes

* **config:** apply runner model overrides to the review role ([#227](https://github.com/nitpick-oss/nitpick/issues/227)) ([298271c](https://github.com/nitpick-oss/nitpick/commit/298271cbad1a7efd3c1e540bc12594a1efccdcdb)), closes [#226](https://github.com/nitpick-oss/nitpick/issues/226)
* **review:** keep operator limits and forgive a failed critique ([108d1ec](https://github.com/nitpick-oss/nitpick/commit/108d1eca27e3300f16fa6934a686edc0834edd07))


### Documentation

* name the bench repository under nitpick-oss ([#233](https://github.com/nitpick-oss/nitpick/issues/233)) ([5b34089](https://github.com/nitpick-oss/nitpick/commit/5b34089d9395c00aed655b5fc978b52ae0e6a931))
* say when to run deep-review and record the benchmark ([108d1ec](https://github.com/nitpick-oss/nitpick/commit/108d1eca27e3300f16fa6934a686edc0834edd07))

## [2.8.0](https://github.com/nitpick-oss/nitpick/compare/v2.7.0...v2.8.0) (2026-11-21)


### Features

* add deep reviews and persistent checkpoints ([#220](https://github.com/nitpick-oss/nitpick/issues/220)) ([056c2ec](https://github.com/nitpick-oss/nitpick/commit/056c2ece986a88cf1773df5e2463a790d2041ec8))
* bound paid requests, add bounded lookups, audit lost findings ([#222](https://github.com/nitpick-oss/nitpick/issues/222)) ([4171b6c](https://github.com/nitpick-oss/nitpick/commit/4171b6cb142778ad7b5a790bc7f41db59535c546))


### Fixes

* **llm:** log what a capped call spent, and record the retry timings ([#216](https://github.com/nitpick-oss/nitpick/issues/216)) ([fc0ec89](https://github.com/nitpick-oss/nitpick/commit/fc0ec89b38a31a8e1419b63aa35938177be74cf6))

## [2.7.0](https://github.com/nitpick-oss/nitpick/compare/v2.6.1...v2.7.0) (2026-11-12)


### Features

* **review:** end a review series with a round limit and stop_at ([#213](https://github.com/nitpick-oss/nitpick/issues/213)) ([73736e7](https://github.com/nitpick-oss/nitpick/commit/73736e7cae86a8fddb0ac173c4ec3bf021c50ce3))


### Fixes

* **llm:** cap OpenRouter reasoning calls so a runaway ends ([#215](https://github.com/nitpick-oss/nitpick/issues/215)) ([8a0dfdb](https://github.com/nitpick-oss/nitpick/commit/8a0dfdb1f6c1272fa8974412d97136b04fec32b0))


### Documentation

* apply the copy rules to every documentation page ([#210](https://github.com/nitpick-oss/nitpick/issues/210)) ([b2d8244](https://github.com/nitpick-oss/nitpick/commit/b2d82441eb3df7f93ea5b825b56c32b47edba7b1))

## [2.6.1](https://github.com/nitpick-oss/nitpick/compare/v2.6.0...v2.6.1) (2026-11-11)


### Documentation

* replace slogans, arrows and dashes with plain statements ([#208](https://github.com/nitpick-oss/nitpick/issues/208)) ([0607ee5](https://github.com/nitpick-oss/nitpick/commit/0607ee5f6d80c2720fc4656cdc10eb12770989ea))

## [2.6.0](https://github.com/nitpick-oss/nitpick/compare/v2.5.0...v2.6.0) (2026-10-21)


### Features

* **review:** draw call flow around edited Go functions ([#195](https://github.com/nitpick-oss/nitpick/issues/195)) ([bebc511](https://github.com/nitpick-oss/nitpick/commit/bebc511092fe69e4871342807c34482fea75bee4))
* **review:** draw Use middleware and route groups in the flow diagram ([#199](https://github.com/nitpick-oss/nitpick/issues/199)) ([4330856](https://github.com/nitpick-oss/nitpick/commit/43308568e9b5bcefa2977b2cc471440594cce40f))
* **review:** let a run whose only failure is triage finish ([#193](https://github.com/nitpick-oss/nitpick/issues/193)) ([1f57474](https://github.com/nitpick-oss/nitpick/commit/1f574741e104ff5ad00b3b8d53aea920905e63f7))
* **review:** link flow diagram to source, show routes and storage ([#197](https://github.com/nitpick-oss/nitpick/issues/197)) ([34caa3a](https://github.com/nitpick-oss/nitpick/commit/34caa3acb261dc94254515cf0abd7f35c785e8da))


### Fixes

* **mcp:** report progress and bound review duration ([#204](https://github.com/nitpick-oss/nitpick/issues/204)) ([7421828](https://github.com/nitpick-oss/nitpick/commit/74218281b4fb8aa2785999154711fef650a4f5ae))
* **practices:** trim interaction task context instead of skipping it ([#196](https://github.com/nitpick-oss/nitpick/issues/196)) ([47d2f05](https://github.com/nitpick-oss/nitpick/commit/47d2f05f2b246ef1c188c02dece761d825242ced))
* **review:** do not require boundaries for a dependency bump ([#191](https://github.com/nitpick-oss/nitpick/issues/191)) ([4bf2e7a](https://github.com/nitpick-oss/nitpick/commit/4bf2e7a02b9d98d3b456ce9de1bd6be3a8783865))
* **review:** keep both callers and effects in a full flow diagram ([#198](https://github.com/nitpick-oss/nitpick/issues/198)) ([b9da292](https://github.com/nitpick-oss/nitpick/commit/b9da2923e8f5a42525558b5ce977fa1de060bc03))
* **review:** leave go.sum out of what the reviewer reads ([#190](https://github.com/nitpick-oss/nitpick/issues/190)) ([8a8dbc6](https://github.com/nitpick-oss/nitpick/commit/8a8dbc61b7afaf452f0f14f015750fa18c98b91e))
* **review:** prefix group routes with the group path in flow diagrams ([#200](https://github.com/nitpick-oss/nitpick/issues/200)) ([37a9b93](https://github.com/nitpick-oss/nitpick/commit/37a9b93b7a01dd738bcff345d577411f5dafb72c))
* **review:** skip design planning for requirement-only go.mod edits ([#184](https://github.com/nitpick-oss/nitpick/issues/184)) ([b3bd39e](https://github.com/nitpick-oss/nitpick/commit/b3bd39ef8e66b43a880709e881cb906cb1e09d0a))


### Performance

* **review:** build each file anchor set once per filter pass ([#187](https://github.com/nitpick-oss/nitpick/issues/187)) ([a0f9c11](https://github.com/nitpick-oss/nitpick/commit/a0f9c118b8fffc406f320aa7afc26e3c6b0ae928))


### Documentation

* finish the comment prose pass across the Go tree ([#194](https://github.com/nitpick-oss/nitpick/issues/194)) ([288bf6b](https://github.com/nitpick-oss/nitpick/commit/288bf6b0ff1498f3b3591138ac7b3223521a8424))
* plain website cards and block YAML, add heading and blurb slop rules ([#186](https://github.com/nitpick-oss/nitpick/issues/186)) ([cf40296](https://github.com/nitpick-oss/nitpick/commit/cf402963219a7eb70de244b6da789a4354b1ca40))
* shorten the home page feature cards ([#201](https://github.com/nitpick-oss/nitpick/issues/201)) ([81ecee5](https://github.com/nitpick-oss/nitpick/commit/81ecee514522581615141ed3766fb2f1c2a49c4b))

## [2.5.0](https://github.com/nitpick-oss/nitpick/compare/v2.4.0...v2.5.0) (2026-10-17)


### Features

* **review:** invite replies to findings and resolve on a good one ([#182](https://github.com/nitpick-oss/nitpick/issues/182)) ([0103921](https://github.com/nitpick-oss/nitpick/commit/01039219d025a75dcc9e2a31ab757ed24ad61e04))

## [2.4.0](https://github.com/nitpick-oss/nitpick/compare/v2.3.0...v2.4.0) (2026-10-16)


### Features

* **cli:** add setup for every detected agent harness ([#174](https://github.com/nitpick-oss/nitpick/issues/174)) ([ec353b2](https://github.com/nitpick-oss/nitpick/commit/ec353b2cb4cfc9daf29b8d18da296f1146abd15a))
* **cli:** ask before setup writes project files ([#176](https://github.com/nitpick-oss/nitpick/issues/176)) ([3aa56be](https://github.com/nitpick-oss/nitpick/commit/3aa56be2d0710c0d99ecdfbf378f0aedb1f1a15d))
* **config:** accept xhigh and max reasoning levels ([#175](https://github.com/nitpick-oss/nitpick/issues/175)) ([0eb4052](https://github.com/nitpick-oss/nitpick/commit/0eb40522b553e75783d5e459f748d9e0d352631c))
* **review:** make fast-review cover every changed diff ([#154](https://github.com/nitpick-oss/nitpick/issues/154)) ([941832c](https://github.com/nitpick-oss/nitpick/commit/941832c54ba10e790e410f110d3df31296111df5))
* **vcs:** let the GitHub client refresh its own App tokens ([#153](https://github.com/nitpick-oss/nitpick/issues/153)) ([0af0be5](https://github.com/nitpick-oss/nitpick/commit/0af0be5ac754d8afaf83d4e8347f22665b8fcf16))


### Fixes

* **llm:** bound failing-batch retries and escalate them ([#162](https://github.com/nitpick-oss/nitpick/issues/162)) ([ea3f2fc](https://github.com/nitpick-oss/nitpick/commit/ea3f2fcb7e82bc467a7cba7d4cbfd20e3194182a)), closes [#161](https://github.com/nitpick-oss/nitpick/issues/161)
* **mcp:** preserve custom settings during installation ([#181](https://github.com/nitpick-oss/nitpick/issues/181)) ([fb094bb](https://github.com/nitpick-oss/nitpick/commit/fb094bb14569f6da2375e7dfb4447625fbedc7b6))
* **review:** close threads a standing recheck kept alive ([e779ec6](https://github.com/nitpick-oss/nitpick/commit/e779ec6ce40de9bc886d1896f75c5b8069e6c733))
* **review:** halve a single-file batch along its hunks ([#180](https://github.com/nitpick-oss/nitpick/issues/180)) ([bb6dfb5](https://github.com/nitpick-oss/nitpick/commit/bb6dfb5fc76ee9c476de5188aee5ef8cd7845c56))
* **review:** keep a standing recheck off the progress cache ([f884e0b](https://github.com/nitpick-oss/nitpick/commit/f884e0b9f27b9ba546c31bb9f6210e56a11e2946))
* **review:** keep standing-only to files this run read ([08420a2](https://github.com/nitpick-oss/nitpick/commit/08420a2d153ba5c70f8ec99102d0c54a8d2943be))
* **review:** let design-pass batches merge past the per-diff file cap ([#160](https://github.com/nitpick-oss/nitpick/issues/160)) ([6b4d87e](https://github.com/nitpick-oss/nitpick/commit/6b4d87e96b5a531a8af9a2d1c708e86663928188))
* **review:** stop design-task skips from blocking thread resolution ([2f37a4e](https://github.com/nitpick-oss/nitpick/commit/2f37a4e57851a01cbaf79836da837e02113d873b))
* **vcs:** verify a thread closed before reporting it resolved ([#173](https://github.com/nitpick-oss/nitpick/issues/173)) ([2191591](https://github.com/nitpick-oss/nitpick/commit/219159137cf257379ba97ba049bc7e775978f60d))


### Performance

* **bundle:** read design sources concurrently ([#169](https://github.com/nitpick-oss/nitpick/issues/169)) ([be8c8c2](https://github.com/nitpick-oss/nitpick/commit/be8c8c23fb9009aa5c4d0444782b68f355b18c37))
* **config:** review with glm-5.3-flash at low reasoning ([#163](https://github.com/nitpick-oss/nitpick/issues/163)) ([aeedd8b](https://github.com/nitpick-oss/nitpick/commit/aeedd8bc4b53c1f378efff778bb61106a88ce6d8)), closes [#161](https://github.com/nitpick-oss/nitpick/issues/161)
* **vcs:** read the reviewed commit from the checkout ([#171](https://github.com/nitpick-oss/nitpick/issues/171)) ([9c3d98c](https://github.com/nitpick-oss/nitpick/commit/9c3d98c4bddd2e22ccb8a22b079219726417ac85))


### Documentation

* **findings:** record the CI timings under low reasoning ([#166](https://github.com/nitpick-oss/nitpick/issues/166)) ([3ac13d1](https://github.com/nitpick-oss/nitpick/commit/3ac13d1fa9cf4c7bae8dcbc47da47411c21359d1)), closes [#161](https://github.com/nitpick-oss/nitpick/issues/161)
* overhaul the guide and CLI documentation ([#158](https://github.com/nitpick-oss/nitpick/issues/158)) ([758fc07](https://github.com/nitpick-oss/nitpick/commit/758fc07a6e0f4dcc250e415204944643dc54d7f2))
* recommend OpenRouter and remove referrals ([#157](https://github.com/nitpick-oss/nitpick/issues/157)) ([00b6fd2](https://github.com/nitpick-oss/nitpick/commit/00b6fd2f6181ea85c07dba922fc29367b11718dd))

## [2.3.0](https://github.com/nitpick-oss/nitpick/compare/v2.2.0...v2.3.0) (2026-09-29)


### Features

* assess design interactions with explicit coverage ([e2e2492](https://github.com/nitpick-oss/nitpick/commit/e2e2492d66c0fde93aeb2dbf0fd0dd00e7f55cd5))
* **review:** approve near-clean PRs via residual judge ([#138](https://github.com/nitpick-oss/nitpick/issues/138)) ([0958057](https://github.com/nitpick-oss/nitpick/commit/095805747a28ed76f6f7bd4446cebd4af77c0482))
* **review:** resume unfinished reviews and add an explicit restart ([#141](https://github.com/nitpick-oss/nitpick/issues/141)) ([9984889](https://github.com/nitpick-oss/nitpick/commit/9984889c96c701ce75dd8ce707c8f600795d46ce))


### Fixes

* **actions:** run comment responses from current source ([#144](https://github.com/nitpick-oss/nitpick/issues/144)) ([dd4d658](https://github.com/nitpick-oss/nitpick/commit/dd4d6586436465f6aff49d2fd2b4fc8838c4ca7b))
* **linters:** let golangci-lint cover build-tagged files ([#142](https://github.com/nitpick-oss/nitpick/issues/142)) ([08a6b1f](https://github.com/nitpick-oss/nitpick/commit/08a6b1fdb27754f90add92442cc17bd47b74a84a))
* **review:** narrow standing-comment rereads to changed and standing files ([#149](https://github.com/nitpick-oss/nitpick/issues/149)) ([0518fb6](https://github.com/nitpick-oss/nitpick/commit/0518fb6312942453d091ec3a3314bedc0453ea52))
* **review:** stop design-task limits from blocking completion ([#151](https://github.com/nitpick-oss/nitpick/issues/151)) ([9548008](https://github.com/nitpick-oss/nitpick/commit/9548008b060ca9b5279b61666e061825a29857f1))
* **review:** stop unrelated packing limits from failing gates ([#143](https://github.com/nitpick-oss/nitpick/issues/143)) ([6f5f9be](https://github.com/nitpick-oss/nitpick/commit/6f5f9beaa62fdf0c95ef6b712dc0b92614f0c40c))

## [2.2.0](https://github.com/nitpick-oss/nitpick/compare/v2.1.0...v2.2.0) (2026-09-19)


### Features

* assess engineering practices with explicit coverage ([#114](https://github.com/nitpick-oss/nitpick/issues/114)) ([cd63852](https://github.com/nitpick-oss/nitpick/commit/cd638524a2194375798b2519f9d24f1cfce9dc35))
* evaluate and enforce repository standards ([4f36b0c](https://github.com/nitpick-oss/nitpick/commit/4f36b0c3a9c530cebd89a4967ac4705e8a8bf6c7))
* evaluate repository standards with linter enforcement ([2f6b861](https://github.com/nitpick-oss/nitpick/commit/2f6b8612cd2662d7a6829f12786296feb3af6f5b))
* measure Python JavaScript Java and Ruby standards ([6c14794](https://github.com/nitpick-oss/nitpick/commit/6c1479426b765927e377804faf1d20f3c402fa44))
* measure standards in Python JavaScript Java and Ruby ([b3f0420](https://github.com/nitpick-oss/nitpick/commit/b3f04206d94cbe7e2269d7727b44996eee4c6d31))
* plan and bind package design review tasks ([47b39d4](https://github.com/nitpick-oss/nitpick/commit/47b39d4b04c82a3c5ca14363bd266af06a7651cf))
* **security:** add tree scan command and hard eval corpus ([#134](https://github.com/nitpick-oss/nitpick/issues/134)) ([1590d42](https://github.com/nitpick-oss/nitpick/commit/1590d422c7ca9e40f334b147c87acf2d00240633))


### Fixes

* distinguish Ruby appends from heredoc openers ([8eaa316](https://github.com/nitpick-oss/nitpick/commit/8eaa3163c4c18b73db6e8804f399ce2b9773035f))
* empty length-cap retries, context framing, and laguna full-review notes ([#133](https://github.com/nitpick-oss/nitpick/issues/133)) ([7d01a6e](https://github.com/nitpick-oss/nitpick/commit/7d01a6ebc4237015ca09355077c44b9695390820))
* enforce pull request squash titles ([#116](https://github.com/nitpick-oss/nitpick/issues/116)) ([05aa782](https://github.com/nitpick-oss/nitpick/commit/05aa78270862f2175fdc66e1a286b56c4efdf472))
* harden engineering profile checks ([#122](https://github.com/nitpick-oss/nitpick/issues/122)) ([53f451f](https://github.com/nitpick-oss/nitpick/commit/53f451fd8904b8536e567d4c013f8e23f4d8b228))
* preserve coverage across intentional exclusions ([43eb94d](https://github.com/nitpick-oss/nitpick/commit/43eb94dcfdcc9a07f42f622351c632ae6ce55a79))
* preserve GitHub content lookup failures ([#117](https://github.com/nitpick-oss/nitpick/issues/117)) ([6cf7fda](https://github.com/nitpick-oss/nitpick/commit/6cf7fda713ab5326ae97a4009e38f8e3e0e03e22))
* preserve review integrity across retries ([333cd6e](https://github.com/nitpick-oss/nitpick/commit/333cd6ee3ce9e8512619773adea7698108709161))
* preserve review integrity across retries and publication ([ed1d676](https://github.com/nitpick-oss/nitpick/commit/ed1d676500ead9a5a92b5c2b266b1fcec8f46dea))
* **security:** address PR [#134](https://github.com/nitpick-oss/nitpick/issues/134) review findings ([#135](https://github.com/nitpick-oss/nitpick/issues/135)) ([ee87717](https://github.com/nitpick-oss/nitpick/commit/ee8771724d41bf12669fa522c5aceede1017bad2))
* stop rechecking confirmed resolved threads ([2a340a0](https://github.com/nitpick-oss/nitpick/commit/2a340a02c941b78cabc59a2ec7ceafb88e8ec08c))

## [2.1.0](https://github.com/nitpick-oss/nitpick/compare/v2.0.1...v2.1.0) (2026-09-11)


### Features

* **review:** hand the reviewer what this repository was measured to do ([#104](https://github.com/nitpick-oss/nitpick/issues/104)) ([641dc47](https://github.com/nitpick-oss/nitpick/commit/641dc4777c494cfb15da8d30c5c5b2d71edfccb0))
* **review:** NewEngine names the wiring a review cannot do without ([#107](https://github.com/nitpick-oss/nitpick/issues/107)) ([9bfa4b5](https://github.com/nitpick-oss/nitpick/commit/9bfa4b5d82ae64d8abe26aa3f97d195fd38655f7))
* **standards:** measure conformity from the analyzers ([#106](https://github.com/nitpick-oss/nitpick/issues/106)) ([ce581c3](https://github.com/nitpick-oss/nitpick/commit/ce581c3f77ac71b94f459acb5f9a1f38b4994667))
* **standards:** measure repo conventions and generate AGENTS.md ([#103](https://github.com/nitpick-oss/nitpick/issues/103)) ([64e82a1](https://github.com/nitpick-oss/nitpick/commit/64e82a1aa2f0ae2342173aaa339f55908d7772a5))


### Fixes

* **respond:** a change may not supply the policy it is answered under ([#99](https://github.com/nitpick-oss/nitpick/issues/99)) ([e9bd59f](https://github.com/nitpick-oss/nitpick/commit/e9bd59fe42b74ed123e588c327ab433be68369c6))
* **review:** catch bugs introduced by removal-only edits ([#98](https://github.com/nitpick-oss/nitpick/issues/98)) ([9aab6da](https://github.com/nitpick-oss/nitpick/commit/9aab6dad72f820ba9e4a871ba32abe2bb58b7508))

## [2.0.1](https://github.com/nitpick-oss/nitpick/compare/v1.12.0...v2.0.1) (2026-09-09)

Same tree as the 2.0.0 release commit. The v2.0.0 tag was created and removed
before its release ran, and tag immutability is on, so the name cannot be
reused. The breaking changes below are 2.0.0's and land here instead.

## [2.0.0](https://github.com/nitpick-oss/nitpick/compare/v1.12.0...v2.0.0) (2026-09-09)


### ⚠ BREAKING CHANGES

* **fence:** linters.trusted and review.knowledge_index are ignored when they come from a repository's own .nitpick.yaml. Neither names a file, which is the argument the rest of the linters block relies on: linters.trusted is the only gate on the analyzers that run the tree's own code, and knowledge_index is a path this process opens. Move either to the user-level file, which on a runner is named with NITPICK_USER_CONFIG, or set NITPICK_TRUST_CONFIG_ENDPOINTS=1. Both are named in the log, in explain-config and on the pull request.

### Features

* **config:** an opt-in for keys a newer nitpick added ([#94](https://github.com/nitpick-oss/nitpick/issues/94)) ([ffbad30](https://github.com/nitpick-oss/nitpick/commit/ffbad3083bb9ae180c80a3843e69dd51ac7d8a70))
* **review:** findings carry what the reviewer read, and version-gated entries ([#91](https://github.com/nitpick-oss/nitpick/issues/91)) ([1d1b2ba](https://github.com/nitpick-oss/nitpick/commit/1d1b2ba2172dd496f59dfab50b9dea210e28d3df))


### Fixes

* **fence:** one marker vocabulary, and a marker per request where it is written back ([#96](https://github.com/nitpick-oss/nitpick/issues/96)) ([7c643c6](https://github.com/nitpick-oss/nitpick/commit/7c643c6d475c0ae8adbf01418e70df8fa9b2ca08))
* **review:** triage answers by number, so a finding keeps its metadata ([#97](https://github.com/nitpick-oss/nitpick/issues/97)) ([74c1e9b](https://github.com/nitpick-oss/nitpick/commit/74c1e9b2e338e05d6876895bcae740844e546bea))

## [1.12.0](https://github.com/nitpick-oss/nitpick/compare/v1.11.2...v1.12.0) (2026-09-09)


### Features

* **knowledge:** retrieval across every command, selectable bundles, class routing and a pre-registered evaluation ([#85](https://github.com/nitpick-oss/nitpick/issues/85)) ([ffcc840](https://github.com/nitpick-oss/nitpick/commit/ffcc8405f767f313812659e851ef4fd9fc6cf322)), closes [#84](https://github.com/nitpick-oss/nitpick/issues/84)
* **knowledge:** retrieve what the model was not taught ([#80](https://github.com/nitpick-oss/nitpick/issues/80)) ([5709a07](https://github.com/nitpick-oss/nitpick/commit/5709a075bb1c83e11bf223e8d8fda85410867971))
* **knowledge:** ship voyage-code-4 and qwen3-embedding-8b bundles ([#89](https://github.com/nitpick-oss/nitpick/issues/89)) ([2bb8c9b](https://github.com/nitpick-oss/nitpick/commit/2bb8c9ba5e4e4dabb326a7622d3756f938371a92))


### Fixes

* **bundle,llm:** stop sending an added file twice, and say when a call is slow ([#86](https://github.com/nitpick-oss/nitpick/issues/86)) ([a5a4290](https://github.com/nitpick-oss/nitpick/commit/a5a4290cf5d789b1107e1de531e95db148bfb132))
* **knowledge:** check the embedding model at query time, not only at build ([#90](https://github.com/nitpick-oss/nitpick/issues/90)) ([7bbd023](https://github.com/nitpick-oss/nitpick/commit/7bbd023fe6f22e779b15cdcbfe58cf23da86f86b))
* **review,bundle:** reasoning budget, concurrent style pass, framing-aware budget ([#87](https://github.com/nitpick-oss/nitpick/issues/87)) ([0120e85](https://github.com/nitpick-oss/nitpick/commit/0120e85052b55f8c08e8870084ad1c8ca9880814))


### Measurement

* **knowledge:** freeze the 100-snapshot selection ([#88](https://github.com/nitpick-oss/nitpick/issues/88)) ([6dd5872](https://github.com/nitpick-oss/nitpick/commit/6dd5872ab5e2f2ea92f2af2cf29c525d1dd7cb73)), closes [#84](https://github.com/nitpick-oss/nitpick/issues/84)

## [1.11.2](https://github.com/nitpick-oss/nitpick/compare/v1.11.1...v1.11.2) (2026-09-08)


### Fixes

* **review:** a failed stage stops reporting the run as clean ([#78](https://github.com/nitpick-oss/nitpick/issues/78)) ([5d442e0](https://github.com/nitpick-oss/nitpick/commit/5d442e0751c1aa9ba7c1352c590681b0c70475a6))

## [1.11.1](https://github.com/nitpick-oss/nitpick/compare/v1.11.0...v1.11.1) (2026-09-08)


### Documentation

* generate the configuration reference, and fix what the site got wrong ([#75](https://github.com/nitpick-oss/nitpick/issues/75)) ([cf7a41f](https://github.com/nitpick-oss/nitpick/commit/cf7a41f6b4d16b74312f5c5a70fb09fecd12ec42))

## [1.11.0](https://github.com/nitpick-oss/nitpick/compare/v1.10.0...v1.11.0) (2026-09-08)


### Features

* **cli:** nitpick improve, the local half of the wider pass ([#72](https://github.com/nitpick-oss/nitpick/issues/72)) ([f23cc93](https://github.com/nitpick-oss/nitpick/commit/f23cc93f4b76f8ecbf3504eca20b725e9b064aed))
* **review:** approve a clean review, when asked to ([#71](https://github.com/nitpick-oss/nitpick/issues/71)) ([b168540](https://github.com/nitpick-oss/nitpick/commit/b168540771e2438bee96844ba7c3fb1360c94f6b))

## [1.10.0](https://github.com/nitpick-oss/nitpick/compare/v1.9.0...v1.10.0) (2026-09-07)


### Features

* **converse:** [@open-nitpick](https://github.com/open-nitpick) improve, the wider pass on request ([#68](https://github.com/nitpick-oss/nitpick/issues/68)) ([08e44bc](https://github.com/nitpick-oss/nitpick/commit/08e44bcefdfcb8cf61dfa2b392df5dfafcbe933f)), closes [#54](https://github.com/nitpick-oss/nitpick/issues/54)
* **config:** `models.fix`, the model that edits code on a fix command ([#61](https://github.com/nitpick-oss/nitpick/issues/61)) ([1ab8ce5](https://github.com/nitpick-oss/nitpick/commit/1ab8ce55cb9c254f9e2b955312883fb0441bf087))

    There is no default and there should not be: every measurement in
    docs/findings.md scores a reviewer on recall and noise, and neither says
    whether a model can produce a change that compiles. **Without
    `models.fix`, `@open-nitpick fix` refuses**, and `nitpick
    explain-config` names the model or says none is set. A fix it writes
    stays unverified until the checks on the pull request it opens have run.


### Fixes

* **cli:** explain-config names the handle that ships ([#70](https://github.com/nitpick-oss/nitpick/issues/70)) ([3ca56e1](https://github.com/nitpick-oss/nitpick/commit/3ca56e11343ef733ed8fcc35120d8674b21e011d))
* **vcs:** say so in the thread when a fix cannot be written ([#66](https://github.com/nitpick-oss/nitpick/issues/66)) ([7e9adce](https://github.com/nitpick-oss/nitpick/commit/7e9adce83d99888acc21d058fb35a0ab3fc2285f))


### Documentation

* the 44-PR regression is noise, and Status links out ([#60](https://github.com/nitpick-oss/nitpick/issues/60)) ([7d5e920](https://github.com/nitpick-oss/nitpick/commit/7d5e920abf36b5b6730213a587bbefa99d664631))

## [1.9.0](https://github.com/nitpick-oss/nitpick/compare/v1.8.0...v1.9.0) (2026-09-07)


### Features

* **converse:** apply a finding on [@open-nitpick](https://github.com/open-nitpick) fix ([#57](https://github.com/nitpick-oss/nitpick/issues/57)) ([af1a546](https://github.com/nitpick-oss/nitpick/commit/af1a54679f7b28ca646e933a66362cd027c0b33f))


### Measurement

* price one real multi-batch pull request ([#58](https://github.com/nitpick-oss/nitpick/issues/58)) ([1fb93e1](https://github.com/nitpick-oss/nitpick/commit/1fb93e13468d8027840ff2d45df122708a133f4e))

## [1.8.0](https://github.com/nitpick-oss/nitpick/compare/v1.7.0...v1.8.0) (2026-09-07)


### Features

* **config:** a fallback model a role escalates to when the primary fails ([#52](https://github.com/nitpick-oss/nitpick/issues/52)) ([a472ee8](https://github.com/nitpick-oss/nitpick/commit/a472ee816b1b1b26f43257bdbe8f6b5444736e56))
* **converse:** read a fix command, and keep the finding it names ([#55](https://github.com/nitpick-oss/nitpick/issues/55)) ([f44adaa](https://github.com/nitpick-oss/nitpick/commit/f44adaa76e42e8e275c07a1cbadc293d3f407da1))
* nitpick init, a user-level config, and a binding spend ceiling ([#35](https://github.com/nitpick-oss/nitpick/issues/35)) ([cb60a2d](https://github.com/nitpick-oss/nitpick/commit/cb60a2d16b6c4ad1de48d4149528442058c9d292))
* resolve credentials from the OS keystore, and document every provider ([#44](https://github.com/nitpick-oss/nitpick/issues/44)) ([e84dee6](https://github.com/nitpick-oss/nitpick/commit/e84dee61ad93525576625d619d379d808aaa1704))
* **review:** a fix prompt an agent can act on, under each finding ([#53](https://github.com/nitpick-oss/nitpick/issues/53)) ([b50ca6b](https://github.com/nitpick-oss/nitpick/commit/b50ca6b21e104d114fdbe60d2e69055c93d2f383))
* **vcs:** publish file edits as a branch and a draft pull request ([#56](https://github.com/nitpick-oss/nitpick/issues/56)) ([2c878e0](https://github.com/nitpick-oss/nitpick/commit/2c878e0e23f19ad0272af46cfb6d414869eb16ef))


### Fixes

* **evals:** key composite cost meters by client, not by model id ([#48](https://github.com/nitpick-oss/nitpick/issues/48)) ([110391f](https://github.com/nitpick-oss/nitpick/commit/110391f9a7380f75f316269c63c5dcf362f8efa9)), closes [#45](https://github.com/nitpick-oss/nitpick/issues/45)
* **llm:** pin providers with only, and unwrap a single-element array ([#47](https://github.com/nitpick-oss/nitpick/issues/47)) ([cae952e](https://github.com/nitpick-oss/nitpick/commit/cae952e9ac17d9ae8e24ce75bb5559a7c1204beb))
* **review:** the default mention is `@open-nitpick`, not `@nitpick` ([#34](https://github.com/nitpick-oss/nitpick/issues/34)) ([38b4a41](https://github.com/nitpick-oss/nitpick/commit/38b4a4162839c5d55ea6afa2819d2b9819af6e3e))

    `@nitpick` is a real GitHub account, and every published comment naming
    it tagged a person with no connection to this tool. **A repository that
    triggers the reviewer with `@nitpick review` or `@nitpick resolve` has to
    say `@open-nitpick` after upgrading**, or set `review.mention` back. The
    skip markers are unchanged: `[skip review]` and `[skip nitpick]` both
    still work.

## [1.7.0](https://github.com/nitpick-oss/nitpick/compare/v1.6.0...v1.7.0) (2026-09-07)


### Features

* **slop:** capitals doing a sentence's work, and comments that narrate ([#30](https://github.com/nitpick-oss/nitpick/issues/30)) ([5c9f2b7](https://github.com/nitpick-oss/nitpick/commit/5c9f2b7d5c694cedb079c2c455f99ade956e0e56))
* **slop:** the cadence rule reads source comments too ([#28](https://github.com/nitpick-oss/nitpick/issues/28)) ([ea0ee1d](https://github.com/nitpick-oss/nitpick/commit/ea0ee1da8b55a4fdac2bc52dd095e37024d8b695))

## [1.6.0](https://github.com/nitpick-oss/nitpick/compare/v1.5.1...v1.6.0) (2026-09-07)


### Features

* **review:** the receipt tells a routine skip from a hole ([#26](https://github.com/nitpick-oss/nitpick/issues/26)) ([03dd406](https://github.com/nitpick-oss/nitpick/commit/03dd4063978ef28505301e8ba67f18def733a88c))
* **review:** the walkthrough is counted, not written ([#23](https://github.com/nitpick-oss/nitpick/issues/23)) ([4c39920](https://github.com/nitpick-oss/nitpick/commit/4c3992029f9c54dff804ce3387f5825f6adef8c7))
* **triage:** the reviewer's words survive triage, behind a flag ([#21](https://github.com/nitpick-oss/nitpick/issues/21)) ([80ca927](https://github.com/nitpick-oss/nitpick/commit/80ca927dc7614bd981a38f77cfd4d1a3b727a5b3))


### Fixes

* **review:** the receipt counts files, not the style-pass marker ([#24](https://github.com/nitpick-oss/nitpick/issues/24)) ([e6a330d](https://github.com/nitpick-oss/nitpick/commit/e6a330db3bb987f57f6d871dc53adeeccbcfb526))


### Documentation

* **triage:** a second opinion on the invention options, and my errors ([#20](https://github.com/nitpick-oss/nitpick/issues/20)) ([8aa117c](https://github.com/nitpick-oss/nitpick/commit/8aa117c44d6095328212d818d528969618cae039))

## [1.5.1](https://github.com/nitpick-oss/nitpick/compare/v1.5.0...v1.5.1) (2026-09-07)


### Fixes

* **docs:** the prose tells the word rules could not see ([#17](https://github.com/nitpick-oss/nitpick/issues/17)) ([9e0aac0](https://github.com/nitpick-oss/nitpick/commit/9e0aac0196dc84ba491e377d2700878656c89762))


### Documentation

* the status section and the aphorisms the cadence rule misses ([#19](https://github.com/nitpick-oss/nitpick/issues/19)) ([8ad4eea](https://github.com/nitpick-oss/nitpick/commit/8ad4eea391e6fe453fa13e98b27ea5595c6b2a67))

## [1.5.0](https://github.com/nitpick-oss/nitpick/compare/v1.4.0...v1.5.0) (2026-09-07)


### Features

* **budget:** a spending ceiling that reviews the top files under it ([#15](https://github.com/nitpick-oss/nitpick/issues/15)) ([7d8d318](https://github.com/nitpick-oss/nitpick/commit/7d8d318831a996b2228d02738bf2269deee79265))
* **spend:** only the repository people can make the reviewer spend ([#16](https://github.com/nitpick-oss/nitpick/issues/16)) ([aefb97c](https://github.com/nitpick-oss/nitpick/commit/aefb97c2b9a48070e6cc875f07fad76530d7cae6))


### Fixes

* **launch:** pin the composite action and close the doc gaps ([#10](https://github.com/nitpick-oss/nitpick/issues/10)) ([74aaf71](https://github.com/nitpick-oss/nitpick/commit/74aaf71e9772170399f6cc9f71ac2177659cb55c))

## [1.4.0](https://github.com/nitpick-oss/nitpick/compare/v1.3.0...v1.4.0) (2026-09-06)


### ⚠ BREAKING CHANGES

* **repo:** remove the contributor corpus, ten projects' source code

### Fixes

* **repo:** remove the contributor corpus, ten projects' source code ([a8a18bd](https://github.com/nitpick-oss/nitpick/commit/a8a18bd2f3994c26e6a83ae46f93fd64c49e0190))


### Documentation

* **site:** the magnifier mark replaces the four-bar logo ([cb6db6f](https://github.com/nitpick-oss/nitpick/commit/cb6db6f0705d296412877a3c8aea180bf6b99749))
* the corpus tooling is gone, so the docs stop pointing at it ([#8](https://github.com/nitpick-oss/nitpick/issues/8)) ([22b2a14](https://github.com/nitpick-oss/nitpick/commit/22b2a144d29e164b194bf43566cd19dc876ce84a))
* the launch blockers two reviews found ([1736843](https://github.com/nitpick-oss/nitpick/commit/1736843a086b2c3610175c80d73206cf192214f2))

## 1.3.0 (2026-09-06)


### ⚠ BREAKING CHANGES

* **module:** the module path carries the v2 suffix
* **cli:** remove identify-model, whose answer does not carry to real code

### Features

* **bundle:** file batching under a token budget ([7217c7e](https://github.com/nitpick-oss/nitpick/commit/7217c7e7d74dbd06a9faabc48f010b118087d835))
* **bundle:** fit context to the budget, and stop a path forging the prompt ([d6ca00c](https://github.com/nitpick-oss/nitpick/commit/d6ca00caca97371d00a9c918f54865089af98be8))
* **cli:** full-review groups advisories, security risks and bugs ([ee77dc5](https://github.com/nitpick-oss/nitpick/commit/ee77dc5a61c32997899380a22a4f693972f4b592))
* **cli:** full-review reviews the whole tree with a remediation plan ([ac498c9](https://github.com/nitpick-oss/nitpick/commit/ac498c9ac584e96aa7057eec42b219948c7f5e47))
* **cli:** identify-model for TypeScript, from the experiment that cleared it ([c64cec4](https://github.com/nitpick-oss/nitpick/commit/c64cec440c44de133ee1d0a99ac5a129b33574fd))
* **cli:** nitpick slop scores AI slop and says how to fix it ([663eac2](https://github.com/nitpick-oss/nitpick/commit/663eac2bec19d96f0722758d3170bfc9e9442055))
* **cli:** nitpick slop scores AI slop and says how to fix it ([c52e0ae](https://github.com/nitpick-oss/nitpick/commit/c52e0aefd71581a1b5ad826f32c442f0114d2a1f))
* **cli:** progress logs during a review, and mcp install for agent clients ([7032bb5](https://github.com/nitpick-oss/nitpick/commit/7032bb50c75c14b572247827ea9ab33c6e9e8b8b))
* **cli:** progress logs during a review, and mcp install for eight agent clients ([2f65b7c](https://github.com/nitpick-oss/nitpick/commit/2f65b7cab31f07f530a1974b1f5d0dfde921331f))
* **cli:** remove identify-model, whose answer does not carry to real code ([3bc288e](https://github.com/nitpick-oss/nitpick/commit/3bc288e5c47333ab1a4d47000d86023d391349be))
* **cli:** repo-score, three numbers per language with their denominators ([586cee5](https://github.com/nitpick-oss/nitpick/commit/586cee555acc5faaba4b441734d0e0aee090fb2b))
* **cmd:** nitpick CLI ([cea2399](https://github.com/nitpick-oss/nitpick/commit/cea23995c31c611f08da4450e4f215585682630c))
* **config:** .nitpick.yaml policy, personas, and trust boundary ([df48ea0](https://github.com/nitpick-oss/nitpick/commit/df48ea06eb9ec5ca8ab93140b285d9dc4191c85c))
* **config:** split related_context into definitions (on) and callers (off) ([0063a6a](https://github.com/nitpick-oss/nitpick/commit/0063a6a6efa05ab4194bdc41d04b3365e60e27de))
* **diff:** unified diff parsing and GitHub position mapping ([6af6d90](https://github.com/nitpick-oss/nitpick/commit/6af6d9071b77e34bfcdcbf7ba00b1d2fc0f62d77))
* **evals:** balance the corpus and exercise batching for the first time ([e0b5d8f](https://github.com/nitpick-oss/nitpick/commit/e0b5d8f9902f39c4cb02e13f5d7e752a0824c009))
* **evals:** judge-swap on cached findings, and severity ground truth ([39a16cf](https://github.com/nitpick-oss/nitpick/commit/39a16cfa22452cf44e58c540b7651a930ae7858d))
* **evals:** let a run set the per-review timeout ([ce2762b](https://github.com/nitpick-oss/nitpick/commit/ce2762bd7a36a38e9b92ddcc4c3a2daa66037eb2))
* **evals:** model evaluation harness behind the eval build tag ([d9531f0](https://github.com/nitpick-oss/nitpick/commit/d9531f0868ba33ecd224d05d23b62b99b89d797e))
* **evals:** report grade spread, and run our side more than once ([bee8647](https://github.com/nitpick-oss/nitpick/commit/bee864768e9ed881e371b6e53015ca440dd5fd26))
* **evals:** retain the raw Incumbent review in the cache ([3c7f509](https://github.com/nitpick-oss/nitpick/commit/3c7f5092cf0490f42b0a28cff3f31db233e5ec6e))
* **evals:** score severity against ground truth, add held-out corpus ([8c127ee](https://github.com/nitpick-oss/nitpick/commit/8c127ee396979212dd64c018ad16876118ebad99))
* **evals:** stop scoring severity across vocabularies, and guard the description ([594bc32](https://github.com/nitpick-oss/nitpick/commit/594bc327bf52385d7b65a674f4aad3c096c0c4d2))
* **evals:** the full-review acceptance fixture and test ([fd632d8](https://github.com/nitpick-oss/nitpick/commit/fd632d8227c2de0f83c2a3c5ac70f9e0a7000373))
* full-review, the slop class, repo-score, identify-model ([8679dbf](https://github.com/nitpick-oss/nitpick/commit/8679dbff65cdeb336e652cb5972af8b07c123b3a))
* incremental review on push, and related context from files the change does not touch ([57500cd](https://github.com/nitpick-oss/nitpick/commit/57500cd2849ea999162f497d3d2177f99bc776e6))
* **linters:** analyzer runners as evidence for triage ([1dfc5e9](https://github.com/nitpick-oss/nitpick/commit/1dfc5e9cde859babe294fccb72613eb876425e84))
* **llm:** make openrouter a first-class provider and the default ([d745889](https://github.com/nitpick-oss/nitpick/commit/d7458895489acdf2c594ac338b2c222fda2a2c87))
* **llm:** provider registry and structured output extraction ([44bed33](https://github.com/nitpick-oss/nitpick/commit/44bed331995b5cb974bd30d60bc326cc005667e8))
* **mcp:** the review engine as MCP tools, with a plugin and skills ([bfce7b8](https://github.com/nitpick-oss/nitpick/commit/bfce7b80f4871d886fa84c1973460f104c0594dd))
* **mcp:** the review engine as MCP tools, with a plugin and skills ([b8cfc56](https://github.com/nitpick-oss/nitpick/commit/b8cfc5643154c3b55836e09a667289aee142e5f3))
* **modelid:** a cross-generation experiment, train on one corpus and test on the next ([e2ec2a3](https://github.com/nitpick-oss/nitpick/commit/e2ec2a3af57ce2753640de6d8016bf860385b78e))
* **modelid:** a fingerprint instrument clears every language ([5889a6c](https://github.com/nitpick-oss/nitpick/commit/5889a6cc4ba2706fca4513d3278fd5de1119aa03))
* **modelid:** fingerprints clear every language; the contributor experiment; docs without tells ([236d033](https://github.com/nitpick-oss/nitpick/commit/236d033c23044a400cd4320b8ecd307086351a4a))
* **modelid:** the model-identification experiment and its corpus generator ([5e58668](https://github.com/nitpick-oss/nitpick/commit/5e5866878988b48a1658245e1bc70a99ac25e3d8))
* **prompt:** layered templates with persona and nitpick scope ([170393f](https://github.com/nitpick-oss/nitpick/commit/170393fca34578b09a0f6522f9d40dc19f9c4cea))
* **review:** [skip review] in a title, body or head commit skips the run ([333e28f](https://github.com/nitpick-oss/nitpick/commit/333e28fd855dc053151eeb847ccafe30fd866f01))
* **review:** [skip review] in a title, body or head commit skips the run ([9fafb63](https://github.com/nitpick-oss/nitpick/commit/9fafb63543ed13daeac758ac73d1676229ef788e))
* **review:** an incremental run resolves the comments it has outgrown ([0877295](https://github.com/nitpick-oss/nitpick/commit/0877295a130bcfd3ba6aa7cb106bc9647de2ad12))
* **review:** an incremental run resolves the comments it has outgrown ([f8d5b74](https://github.com/nitpick-oss/nitpick/commit/f8d5b74ceff8fec9868bc246cdbc116a197f7c8b))
* **review:** engine, hand-authored schema, and rendering ([14627bb](https://github.com/nitpick-oss/nitpick/commit/14627bb422d894a8d3c73b5665adec1c2f30ada2))
* **review:** route each finding to a domain expert before publishing it ([b7d80c4](https://github.com/nitpick-oss/nitpick/commit/b7d80c4594fb59596a736da568966303cc370dab))
* **review:** the [@nitpick](https://github.com/nitpick) conversation on a pull request ([22347dd](https://github.com/nitpick-oss/nitpick/commit/22347dd4f2743cdda0a2c5f9c8b8f2627c6a6980))
* **review:** the [@nitpick](https://github.com/nitpick) conversation on a pull request ([9eaf42c](https://github.com/nitpick-oss/nitpick/commit/9eaf42ca954f6e421287ca5b63fd33c5f7b27c87))
* **review:** the slop class, its prompt layer, its expert and its corpus ([5c47d26](https://github.com/nitpick-oss/nitpick/commit/5c47d260b2c4848a5ae50fb33623fedd3dfb2751))
* **vcs:** github and local providers ([e7f4149](https://github.com/nitpick-oss/nitpick/commit/e7f41495e91f7b82e506f28af7bc524cc300230f))


### Fixes

* **bundle:** an unbalanced Rust use tree no longer overflows the stack ([2f381b8](https://github.com/nitpick-oss/nitpick/commit/2f381b8ae78e0024a715cce19cbfdf0ace2b9e1a))
* **bundle:** stop reporting diff-only reviews as unreviewed files ([7a70a27](https://github.com/nitpick-oss/nitpick/commit/7a70a27f5182c583694226b0b3abb1c0b881ce35))
* **cli:** explain-config prints through checked closures, as both linters ask ([8a8e0b0](https://github.com/nitpick-oss/nitpick/commit/8a8e0b0f94e2e22ad9d230bceb7567ffd033e29c))
* **cli:** the slop pass over cmd, its tells and its hidden findings ([d361e85](https://github.com/nitpick-oss/nitpick/commit/d361e85d4b308fddcc211a93d7d91295a8cc13a6))
* **cli:** the slop pass over cmd, its tells and its hidden findings ([9294d03](https://github.com/nitpick-oss/nitpick/commit/9294d034103d8912483adb12ab17f968f87b46db))
* **config:** a change may not supply the policy it is reviewed under ([90dbc9e](https://github.com/nitpick-oss/nitpick/commit/90dbc9e2d746f576b922c5eb1ed357b8652aca75))
* **config:** pin kimi-k3 on OpenRouter to Moonshot's endpoint, with fallbacks ([fa97821](https://github.com/nitpick-oss/nitpick/commit/fa9782101bde57161ca13413795ca04a20561fdf))
* **config:** pin kimi-k3 on OpenRouter to Moonshot's endpoint, with fallbacks ([759af03](https://github.com/nitpick-oss/nitpick/commit/759af033779acd87f12eae63d914520bb796addf))
* **contrib-corpus:** acknowledge the clone's removal error, as errcheck asks ([d8040f4](https://github.com/nitpick-oss/nitpick/commit/d8040f4397b17836e56a1f60c19c1d8a2371a33c))
* **evals:** close four cross-fixture keyword leaks, and revisit the major mapping ([0be72f0](https://github.com/nitpick-oss/nitpick/commit/0be72f0c6ab1781f01c016d6267d9e667760862e))
* **evals:** compare rates, and key comparability on fixture coverage ([7a2a75f](https://github.com/nitpick-oss/nitpick/commit/7a2a75fb1bbd18eaa8f2778a64ea9e1e8cb2a4c7))
* **evals:** make benchmark honour RUNS, and say what SPREAD measures ([ce41ef3](https://github.com/nitpick-oss/nitpick/commit/ce41ef3850fb9ffdc4fe8f4f882bf4893a63b495))
* **evals:** read Incumbent's secondary locations, and re-derive from raw ([21adad7](https://github.com/nitpick-oss/nitpick/commit/21adad7883cb3fa7bcbada6eb7586bb3ef5684db))
* **evals:** rebuild the Incumbent benchmark on plain-text mode ([3712dcc](https://github.com/nitpick-oss/nitpick/commit/3712dcc04e35373809fb8fc8092c3ecbf936d1a5))
* **evals:** repair keyword recall, and put the adversary inside the round ([a4fdf59](https://github.com/nitpick-oss/nitpick/commit/a4fdf59f65c14143d6e69a09357c01cac5ce903b))
* **evals:** report understated severities alongside inflated ones ([800b642](https://github.com/nitpick-oss/nitpick/commit/800b642672729a44b817c330c71405c18b4cb5b0))
* **evals:** run the degeneracy guards through the real scorer ([d38c0cb](https://github.com/nitpick-oss/nitpick/commit/d38c0cbf14a8dc8200b9d3a42d31b7c00d3b6623))
* **evals:** score a multi-line anchor from its nearest edge ([33e8858](https://github.com/nitpick-oss/nitpick/commit/33e8858de0f45bf55d6b94db78717988973f2e10))
* **evals:** withdraw the cross-tool severity score, and guard degeneracy ([dd4c9d2](https://github.com/nitpick-oss/nitpick/commit/dd4c9d2c0f953bb118de7ea97e4eb41fb49ed765))
* **fullreview:** coverage that cannot lie ([3b3493f](https://github.com/nitpick-oss/nitpick/commit/3b3493fb3c3afa17950d02b79f54e8e638c2bda4))
* **fullreview:** coverage that cannot lie, and the analyzers full review ([0506f4f](https://github.com/nitpick-oss/nitpick/commit/0506f4f213f980c37b35765a919eec4dec22a807))
* **github:** a pull request the API will not diff is diffed from the checkout ([8744279](https://github.com/nitpick-oss/nitpick/commit/8744279e02db58715a524bfb460c382b5175fe59))
* **linters:** a change may not supply the analyzer configuration it is reviewed under ([71d413b](https://github.com/nitpick-oss/nitpick/commit/71d413be12211841ad888870e37eed7dc257deb1))
* **linters:** close the source-level channels that silenced or moved a finding ([2a93c3e](https://github.com/nitpick-oss/nitpick/commit/2a93c3eac16638fe86a0e6131825303cf0343dd4))
* **linters:** let an analyzer's CRITICAL reach the gate, under an operator ceiling ([c343982](https://github.com/nitpick-oss/nitpick/commit/c3439823a035899998700e4bdafa4b31657d9fcb))
* **linters:** osv-scanner advisories reach the report ([f6ee183](https://github.com/nitpick-oss/nitpick/commit/f6ee1830cbf72e9d797da6ed95a41c21e131f727))
* **linters:** the full review's findings over the analyzers package ([98e686d](https://github.com/nitpick-oss/nitpick/commit/98e686d05e29899699a9aefa79e564648325e968))
* **make:** cover DUMP in the pass-through fix, by pattern not by list ([e95fc71](https://github.com/nitpick-oss/nitpick/commit/e95fc7170c4244f26202658d89fea7263c981778))
* **make:** stop empty variables clobbering an exported eval setting ([0ce18b3](https://github.com/nitpick-oss/nitpick/commit/0ce18b31e4a50b2527fff13e208a4acc8f263629))
* **modelid:** the third review's four findings ([84fae30](https://github.com/nitpick-oss/nitpick/commit/84fae30d3879f3013699de88b0b587e8e04ea873))
* **module:** the module path carries the v2 suffix ([3c35fc4](https://github.com/nitpick-oss/nitpick/commit/3c35fc4a0f92bdfdf1ad6a486b74993c1a2af061))
* **respond:** a comment event names its pull request itself ([243c185](https://github.com/nitpick-oss/nitpick/commit/243c185bf0bd40208b57a874389af93e8858e620))
* **respond:** a comment event names its pull request itself ([728d71b](https://github.com/nitpick-oss/nitpick/commit/728d71b55818485006b7d1ad352c45717f1994af))
* **review:** a code-smell and ai-slop pass over the tree with nitpick's own tools ([8d70682](https://github.com/nitpick-oss/nitpick/commit/8d70682109ccbf88b2721b2b77617e996d60ed34))
* **review:** the branch review's confirmed findings ([b5a24b9](https://github.com/nitpick-oss/nitpick/commit/b5a24b9dc7a4ed500fde6c461c31db0e838c2580))
* **review:** the eighth review's two findings ([bf9980d](https://github.com/nitpick-oss/nitpick/commit/bf9980dfa14657d75e073c22846464451029622e))
* **review:** the fifth review's findings ([1802cec](https://github.com/nitpick-oss/nitpick/commit/1802cece5866dd7d462a6a75a4016b052da58fc0))
* **review:** the first code-smell and ai-slop pass over the tree ([5b79413](https://github.com/nitpick-oss/nitpick/commit/5b794135aa1f6da5d45fd63e4d8a63840ab7e127))
* **review:** the five findings of the branch's own review ([c83b652](https://github.com/nitpick-oss/nitpick/commit/c83b652e694b57c8f07c7d7fbc0b2dca10440b28))
* **review:** the fourth review's findings ([d8c37f0](https://github.com/nitpick-oss/nitpick/commit/d8c37f044681b68fbfa1360e280d507949c36558))
* **review:** the second review's three findings ([7a3bef3](https://github.com/nitpick-oss/nitpick/commit/7a3bef3e55263053b8c34c1e538834b87dba0590))
* **review:** the sixth review's findings ([d7ea0eb](https://github.com/nitpick-oss/nitpick/commit/d7ea0eb36f31e8316deb39fa308dfb88d12b8799))
* **test:** the shipped default is synthetic ([6102968](https://github.com/nitpick-oss/nitpick/commit/610296800a58b8d36c391d0f721bb629bf91fef9))
* **vcs:** the unborn-HEAD check through the promoted method, as staticcheck asks ([473c2fb](https://github.com/nitpick-oss/nitpick/commit/473c2fbd2cab027bf1891016c8e53d48a3ade5ce))
* **voice:** the four findings its own review made ([40e8127](https://github.com/nitpick-oss/nitpick/commit/40e81271a4644838046796ec84ae9760efaa349f))


### Measurement

* a capability comparison, a per-language report from retained runs, and iteration 1 on noise ([a870685](https://github.com/nitpick-oss/nitpick/commit/a870685b41514f11fa884e11767368f1b8c22e53))
* a multi-file corpus, a Contender adapter, and the first spend of both ([9683a39](https://github.com/nitpick-oss/nitpick/commit/9683a3997756ff8aaf42f251712715b7c38d08db))
* an info corpus — ten info plants and two clean controls, the band no reviewer had located (workstream 6) ([a3b4bd4](https://github.com/nitpick-oss/nitpick/commit/a3b4bd47acc6fded12ff62e7c20c933a386742d2))
* callers corpus ([da7bebd](https://github.com/nitpick-oss/nitpick/commit/da7bebd0baf90aa4c5438aa6724a1a4e3fd181dd))
* denoise variants of the routed and ensemble configs; opus-5 priced ([19665eb](https://github.com/nitpick-oss/nitpick/commit/19665eb6853bede1815560d8603bd9c13a642e2d))
* denoise variants written properly ([447a908](https://github.com/nitpick-oss/nitpick/commit/447a9089a58a10a9a2eb855bec9e01a0fba389ed))
* glm-5.3-flash as the iteration model, priced, measured, and made the triage default ([f6eaed9](https://github.com/nitpick-oss/nitpick/commit/f6eaed9df320968197e0e8b682b8f083e45b5e70))
* incumbent caches for the callers corpus ([13eafd5](https://github.com/nitpick-oss/nitpick/commit/13eafd5d2ab5c78bce32ed11bba6f50233807823))
* make the head-to-head answer its own ship rule, and amend the rule ([8bb54c9](https://github.com/nitpick-oss/nitpick/commit/8bb54c914879e7b97da5f6f2fda259d5cadd8b1d))
* **modelid:** the contributor experiment on ten repositories, a mixed result ([f213e91](https://github.com/nitpick-oss/nitpick/commit/f213e9139c48a71a84b5a3b4b1f50544f12e30c8))
* **modelid:** the second corpus and the cross-generation result ([7ac0771](https://github.com/nitpick-oss/nitpick/commit/7ac077181a4635f3448a5bf7cad8c94d84c475e3))
* NITPICK_EVAL_ENGINE_LOG keeps the engine's warnings from a battery ([77524dd](https://github.com/nitpick-oss/nitpick/commit/77524ddd6b47efc1d6cd34ae1eca58062717173d))
* price five more models into the battery ([c5bd43b](https://github.com/nitpick-oss/nitpick/commit/c5bd43b68575a98a37bab5961672d90a6c0d2235))
* price qwen3.8-flash and glm-5.3 into the battery ([7f5ac62](https://github.com/nitpick-oss/nitpick/commit/7f5ac62a4daf785e56c972d1a928014210ea250b))
* prices for two Gemma 4 variants ([639d5bc](https://github.com/nitpick-oss/nitpick/commit/639d5bc6e281aeca9f697c1d95cca672d0b52494))
* re-collected Incumbent reviews for the two corrected fixtures ([ed32a92](https://github.com/nitpick-oss/nitpick/commit/ed32a9271986dce203adcecb13bc63fa11fabd60))
* remove two unplanted defects the corpus shipped, credit two phrasings the scorer missed ([f15586d](https://github.com/nitpick-oss/nitpick/commit/f15586df34b6438be4804503f4147e6907d10351))
* **slop:** keywords name only what the planted file holds ([46af023](https://github.com/nitpick-oss/nitpick/commit/46af0233e357da4b4505ee1be6284e7d4e9fee98))
* strong model moves from triage to validate; glm + kimi expert route ([c239c39](https://github.com/nitpick-oss/nitpick/commit/c239c39fbedcc06aa784af17c3cd6637e87cd1d8))
* Synthetic usage-based rates for its seven always-on models, operator-captured ([e294198](https://github.com/nitpick-oss/nitpick/commit/e294198edb315857285cae38b239062aedc69853))


### Prompts

* keep the Qwen note, drop the GLM and DeepSeek ones after ablation; docs: the tuning pass and Synthetic results ([54cd1a4](https://github.com/nitpick-oss/nitpick/commit/54cd1a42869597094c1f34885df9a2c204a46f72))
* model-family guidance layer, two base rules on reachability and untouched helpers; llm: synthetic provider; evals: provider-prefixed model ids ([4399fff](https://github.com/nitpick-oss/nitpick/commit/4399fff74d59d5a15efc686664ea46bd05c1d639))
* **respond:** the answer is written without em dashes ([60d217f](https://github.com/nitpick-oss/nitpick/commit/60d217fe5356e975320623e70c4b1b1fb41c5404))
* **slop:** rules 5 and 8 as positive tests the model applies before filing ([c24c46f](https://github.com/nitpick-oss/nitpick/commit/c24c46f82d150d817bf0e24363eca07c1d900188))
* stop the severity ladder naming what the corpus plants, and guard it ([aec7876](https://github.com/nitpick-oss/nitpick/commit/aec78763708b280736be2821fa3e226ee876591a))
* the maintainability example was a correctness bug — and fixing it changed nothing ([3fae93a](https://github.com/nitpick-oss/nitpick/commit/3fae93a3904975ae15c8a30bf0d1f08f9ce83d10))
* **voice:** every role writes short, and the tells are scrubbed ([e016188](https://github.com/nitpick-oss/nitpick/commit/e01618889fdab0ce47877894d37deba0d03c6916))


### Documentation

* **config:** the OpenRouter config link survives the site build ([54b4d73](https://github.com/nitpick-oss/nitpick/commit/54b4d73092ff1eeed23636dbeeb3c88716ad4c31))
* **config:** the repository's policy on OpenRouter ([2e3f4a6](https://github.com/nitpick-oss/nitpick/commit/2e3f4a6bedd26d5e0e04e511e799044e0363c471))
* **config:** the repository's policy on OpenRouter, as .nitpick.openrouter.yaml ([e4f6035](https://github.com/nitpick-oss/nitpick/commit/e4f6035ff13d455fc116e1c46c8da7578e962069))
* cost/performance sweep across twelve models on three corpora ([c7a2086](https://github.com/nitpick-oss/nitpick/commit/c7a2086ea538ead935887129d6341a68cc18e188))
* **evals:** re-collect the incumbent on the full corpus, and correct the baseline ([f53e082](https://github.com/nitpick-oss/nitpick/commit/f53e08224635b07f3da8897c6b35f383e058cafe))
* **evals:** record the v1 head-to-head ([d501b03](https://github.com/nitpick-oss/nitpick/commit/d501b033f9cfda2d42b027ed7c470f3bf23faf8d))
* **findings:** the slop class, first run ([6403137](https://github.com/nitpick-oss/nitpick/commit/64031378b9feefa21a0607b51cfbe543a8ebd7a2))
* **findings:** the slop class, second run: the controls are not silent ([e353a6d](https://github.com/nitpick-oss/nitpick/commit/e353a6d76b17252944f0228777edb0d0758eaecd))
* gemma-4-31b pinned to deepinfra/turbo; providers in the README ([3c371bd](https://github.com/nitpick-oss/nitpick/commit/3c371bdfb6dc71a1ed2fc008bc5da0bb481c65e6))
* gpt-5.6-luna re-measured on the current prompt ([3541af3](https://github.com/nitpick-oss/nitpick/commit/3541af316fc34e344f97ef70f2b2ac7528acd481))
* Incumbent's first full run is the comparison figure ([9fd187b](https://github.com/nitpick-oss/nitpick/commit/9fd187b95bcf60406134b4d4ee778ed4f6929dc7))
* kimi-k3 priced and measured beside sonnet and glm; the second hop of related context on the fourteen-fixture corpus ([e57cf4a](https://github.com/nitpick-oss/nitpick/commit/e57cf4ade156feec17eee9b1f583c2a601761192))
* measured Synthetic cost per review at its usage-based rates ([099a134](https://github.com/nitpick-oss/nitpick/commit/099a134b3ebdc1359fc9e47cb6929c620f4e71a8))
* **plan:** full-review, the slop class, repo-score, model identification ([cc933e7](https://github.com/nitpick-oss/nitpick/commit/cc933e712de86534ccdb3b913e39c5f57dd246a1))
* **plan:** record the five decisions for full-review ([22f7fca](https://github.com/nitpick-oss/nitpick/commit/22f7fca6d262135823bc13adb7913253fb20b327))
* **plan:** repo-score acceptance, first run ([a97f887](https://github.com/nitpick-oss/nitpick/commit/a97f887810a8d9056ffd8d5df77dd16c279ba10d))
* **plan:** section 1 status; lint nits ([cb16f79](https://github.com/nitpick-oss/nitpick/commit/cb16f79ef6db8fae5d16ce589da89072e588b379))
* **plan:** sections 2 to 4 status; generator runs models in parallel ([6d16284](https://github.com/nitpick-oss/nitpick/commit/6d16284508e4bd8074d42b85f540aab93e86998b))
* pre-register the v1 ship decision before reading the battery ([1e55e6e](https://github.com/nitpick-oss/nitpick/commit/1e55e6e91b44dc1efbb9981860ff0555fd0049d7))
* price per review beside Incumbent's on-demand rate ([4a9fa58](https://github.com/nitpick-oss/nitpick/commit/4a9fa5800657fc66335a0cea2dd027d51c01a186))
* **readme:** the mark above the badges ([3161c60](https://github.com/nitpick-oss/nitpick/commit/3161c6012e1adc4df375ca5143abeaadb58fb1b6))
* **readme:** the mark above the badges ([934bb43](https://github.com/nitpick-oss/nitpick/commit/934bb431f2549ea32c7684d33c04154d506f76fc))
* **readme:** the mark resolves from the site's guide page ([af7591b](https://github.com/nitpick-oss/nitpick/commit/af7591b6d73dee1314e127e0bcffd6f3b28357ed))
* **readme:** the status names what is still not done ([bc5cb70](https://github.com/nitpick-oss/nitpick/commit/bc5cb709b256127ba299a15b62b742e3e5a7dafe))
* record what the harness can support, and what it got wrong ([e481e7c](https://github.com/nitpick-oss/nitpick/commit/e481e7c047e945d8276e5cd8004424f5b9643947))
* remediation plan for the benchmark misses, each traced to its cause on the pull request ([23983a7](https://github.com/nitpick-oss/nitpick/commit/23983a78bf4c8ee108c363da6b160859b37684fe))
* remediation status after every workstream, with what each measured and what it cost ([0d2b485](https://github.com/nitpick-oss/nitpick/commit/0d2b485a4d861c98900a79d976c72d7f618a09dc))
* remove the writing tells from the README and the docs ([d97288d](https://github.com/nitpick-oss/nitpick/commit/d97288daf5901e3240e8c63a593de666c0e6ba97))
* routing and ensemble results ([ddef062](https://github.com/nitpick-oss/nitpick/commit/ddef062634b49f4febe7541a205c315edbf61d7f))
* site, and the README recommends Synthetic ([6cf999c](https://github.com/nitpick-oss/nitpick/commit/6cf999c0055f31c1d697db224f1b20b4beec57f3))
* **site:** the four-bar mark as the site's logo, favicon and social card ([ba2c2d0](https://github.com/nitpick-oss/nitpick/commit/ba2c2d022d4ab288ef9860a037463ba3c8af4393))
* **site:** the four-bar mark as the site's logo, favicon and social card ([201f83b](https://github.com/nitpick-oss/nitpick/commit/201f83ba4e52b86cf761a95a63c64045c21e62ef))
* the benchmark re-run under the remediated code — four of eight misses recovered, and what the extra noise is ([6b2d3da](https://github.com/nitpick-oss/nitpick/commit/6b2d3da3f60ddbc19f711cf83275ff307953774e))
* the callers measurement, and the review-round corrections ([6b160c9](https://github.com/nitpick-oss/nitpick/commit/6b160c9aa38bb2afd5caf56e45d1c4430f6a8624))
* the expert pass measured (one plant for one noise finding, half again the cost) and left off; where the comparison stops ([e42c450](https://github.com/nitpick-oss/nitpick/commit/e42c45061e906b79388dec3b485ef6646a890116))
* the README as a home page, the guide as docs pages ([d9f9dab](https://github.com/nitpick-oss/nitpick/commit/d9f9dabc74569e8199b8558a20aa0e425aaec5d9))
* the README as a home page, the guide as docs pages ([15452ba](https://github.com/nitpick-oss/nitpick/commit/15452ba8d1c0e5a6c61b35a23c377fdab1bac79c))
* the v1 gate fails condition 3 of its own pre-registered rule ([ae4fb01](https://github.com/nitpick-oss/nitpick/commit/ae4fb01172bacabe4a394b1ab8eade1f65f64ac8))
* two Gemma 4 variants, and what the stall retry did for them ([0090a4d](https://github.com/nitpick-oss/nitpick/commit/0090a4d05e4587e84ca33fa6a149cf6411d91635))
* v1 passes all four conditions of Rule 14, on the second held-out spend ([c9e46bb](https://github.com/nitpick-oss/nitpick/commit/c9e46bbabcede44aae5067fe243f148d63313c82))

## Changelog
