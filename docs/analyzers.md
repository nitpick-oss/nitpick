# Static analyzers

nitpick integrates 33 deterministic linters and security scanners alongside LLM review. Two (`golangci-lint`, `ruff`) are enabled by default, 24 run automatically when installed and matching files change, and 7 are opt-in. Run `nitpick linters` to inspect the exact table built into your binary.

## Supported analyzers

| Analyzer | Scope | Mode | Configuration |
|---|---|---|---|
| `golangci-lint` | Go | Enabled | Shipped isolated config (`golangci_config` overrides) |
| `ruff` | Python | Enabled | `--isolated` (`ruff_config` overrides) |
| `pylint` | Python (errors & warnings) | Auto | Shipped rcfile |
| `brakeman` | Ruby on Rails (security) | Auto | Shipped config, empty ignore file |
| `shellcheck` | Shell | Auto | `--norc` |
| `hadolint` | Dockerfile | Auto | Shipped config |
| `yamllint` | YAML | Auto | Shipped config |
| `actionlint` | GitHub Actions | Auto | Shipped config |
| `zizmor` | GitHub Actions (security) | Auto | Shipped config |
| `gitleaks` | Secrets (any file) | Auto | Shipped config; secrets redacted |
| `cppcheck` | C, C++ | Auto | Default; inline suppressions ignored |
| `luacheck` | Lua | Auto | `--no-config` |
| `dotenv-linter` | `.env` files | Auto | Default |
| `checkmake` | Makefile | Auto | Shipped config |
| `sqlfluff` | SQL | Auto | Shipped ANSI config (override dialect via `configs`) |
| `biome` | JS, TS, JSON, CSS | Auto | Shipped config |
| `oxlint` | JS, TS | Auto | Shipped config |
| `htmlhint` | HTML | Auto | Shipped config |
| `rubocop` | Ruby | Auto | Shipped config |
| `detekt` | Kotlin | Auto | Shipped config |
| `swiftlint` | Swift | Auto | Shipped config |
| `pmd` | Java | Auto | Bundled quickstart ruleset |
| `checkov` | Terraform, K8s, Helm, Compose, Dockerfile, ARM, Bicep | Auto | Shipped config (offline) |
| `tflint` | Terraform | Auto | Shipped config, bundled ruleset |
| `buf` | Protocol Buffers | Auto | Shipped config |
| `psscriptanalyzer` | PowerShell | Auto | Default |
| `eslint` | JS, TS | Opt-in | Requires external `eslint_config` |
| `semgrep` | Multi-language | Opt-in | Requires `semgrep_config` (external path or `p/...` / `r/...`) |
| `stylelint` | CSS, SCSS, Less | Opt-in | Requires external `configs.stylelint` |
| `markdownlint` | Markdown | Opt-in | Shipped config |
| `osv-scanner` | Lockfiles | Opt-in | Queries `osv.dev`; enabled automatically in `full-review` and `repo-score` |
| `phpstan` | PHP | Opt-in | Requires `configs.phpstan` and `trusted` (loads project autoloader) |
| `clippy` | Rust | Opt-in | Requires `trusted` (executes build scripts and proc macros) |

## Isolation and security rules

Analyzer configuration is treated as review policy, never read from the branch under review:

- **PATH-only binaries**: executables are resolved from `PATH` and refused if located inside the checked-out repository.
- **No in-repo linter configs**: `golangci-lint` runs with a shipped config written outside the repo (`exclusions.generated: disable`, `--max-same-issues 0`, `--max-issues-per-linter 0`, `--uniq-by-line=false`, `--path-mode abs`). `ruff` runs with `--isolated`. Your repo's `.golangci.yml` or `[tool.ruff]` is ignored unless you supply an external path via `golangci_config` or `ruff_config`.
- **Code-executing tools**: `eslint` and `stylelint` execute JS configs, so they require an external config directory with its own `node_modules` (avoid relative imports back into the repo). `phpstan` and `clippy` execute project code and must be listed explicitly in `linters.trusted`.
- **Inline suppressions**: source-level pragmas (`# noqa`, `// NOLINT`, `# rubocop:disable`) remain honored by their respective tools, though new Go `//nolint` directives are disclosed in the coverage notice.

## Roster and coverage disclosure

Every review publishes three collapsed blocks beside the summary so partial coverage never masquerades as a clean pass:

1. **Analyzer roster**: reports each enabled or triggered tool as `ran` (with config source), `did not run: <reason>` (including Go package load errors), or `skipped` (no matching files). Uninstalled auto-detected tools stay quiet unless named in `linters.enabled`.
2. **Discarded analyzer findings**: counts findings dropped by diff scoping (untouched file, untouched line under `only_changed_lines`, or unanchorable diff line) and explicitly names any finding pointing outside the checkout.
3. **Analyzed less than it ran over**: lists files with zero or reduced analyzer coverage (up to 20 per reason), covering build-excluded Go files, newly added `//nolint` directives, `.go` files without a `go.mod`, cgo files when cgo is disabled, ignored `.go` files, and modules whose `go` directive in `go.mod` is older than the analyzing toolchain.

If ignore rules exclude every changed file, the review opens with **Nothing in this change was reviewed** instead of a clean pass message.

## Pre-packed CI analyzer image

To avoid installing analyzers at job startup, run the multi-arch container image `ghcr.io/nitpick-oss/nitpick-ci:<version>` (built from `deploy/docker/Dockerfile.ci`). It bundles `nitpick` as non-root UID `65532` alongside `go`, `golangci-lint`, `ruff`, `yamllint`, `pylint`, `actionlint`, `gitleaks`, `osv-scanner`, `checkmake`, `hadolint`, `shellcheck`, and `cppcheck`:

```bash
docker run --rm \
  -v "$PWD:/workspace" \
  -e ANTHROPIC_API_KEY \
  ghcr.io/nitpick-oss/nitpick-ci:<version> \
  review -repo /workspace -base origin/main
```

## Strict mode and severity caps

- **`linters.mode: strict`**: turns a missing or failed enabled analyzer into a reported analyzer error in the roster and logs. Exit status still follows `review.fail_on` on published findings.
- **Severity mapping**: `CRITICAL` maps to `critical`, `HIGH` and `ERROR` map to `error`, `MEDIUM` maps to `warning`, and unrecognized or unset values map to `warning`.
- **`linters.max_severity`**: caps findings attributed to an analyzer (for example `warning`) so deterministic lint rules cannot trigger `fail_on: error` or `critical`, without capping model findings. Note: if triage rewrites a multi-line analyzer message beyond attribution matching, the rewritten finding is treated as a model finding and escapes the cap; if a custom `golangci_config` sets `severity.default: nit`, findings drop below default `review.min_severity: info`.

Unknown YAML keys under `linters` fail at load time. See [Configuration](configuration.md#keys-this-version-does-not-recognise) to opt out on pinned older binaries.
